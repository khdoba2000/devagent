package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/execx"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// setup returns a "main checkout" cloned from a bare origin that has a staging branch.
// The checkout sits on branch "mine" with an uncommitted change and an untracked .env.
func setup(t *testing.T) (checkout string) {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	os.MkdirAll(seed, 0o755)
	git(t, seed, "init", "-q", "-b", "staging")
	os.WriteFile(filepath.Join(seed, "app.go"), []byte("package app\n"), 0o644)
	os.WriteFile(filepath.Join(seed, ".gitignore"), []byte(".env\n"), 0o644)
	git(t, seed, "add", "-A")
	git(t, seed, "commit", "-qm", "init")
	origin := filepath.Join(root, "origin.git")
	git(t, root, "clone", "-q", "--bare", seed, origin)
	checkout = filepath.Join(root, "checkout")
	git(t, root, "clone", "-q", origin, checkout)
	git(t, checkout, "checkout", "-q", "-b", "mine")
	os.WriteFile(filepath.Join(checkout, "app.go"), []byte("package app // dirty\n"), 0o644)
	os.WriteFile(filepath.Join(checkout, ".env"), []byte("SECRET=1\n"), 0o644)
	return checkout
}

func TestPrepareLeavesMainCheckoutAlone(t *testing.T) {
	co := setup(t)
	data := t.TempDir()
	w := New(data, []config.Repo{{Key: "backend", Path: co, Base: "staging", CopyFiles: []string{".env", ".missing"}}}, execx.OS{})
	ctx := context.Background()
	if err := w.Prepare(ctx, 1, "agent/T1-x", []string{"backend"}); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(w.TaskDir(1), "backend")
	if got := git(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "agent/T1-x" {
		t.Fatalf("worktree branch %s", got)
	}
	if git(t, wt, "rev-parse", "HEAD") != git(t, co, "rev-parse", "origin/staging") {
		t.Fatal("worktree not at origin/staging")
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "app.go")); string(b) != "package app\n" {
		t.Fatalf("worktree content %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, ".env")); string(b) != "SECRET=1\n" {
		t.Fatal(".env not copied")
	}
	if got := git(t, co, "rev-parse", "--abbrev-ref", "HEAD"); got != "mine" {
		t.Fatalf("main checkout moved to %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(co, "app.go")); string(b) != "package app // dirty\n" {
		t.Fatal("main checkout's uncommitted change lost")
	}
	if err := w.Prepare(ctx, 1, "agent/T1-x", []string{"backend"}); err != nil {
		t.Fatalf("second prepare: %v", err)
	}
}

func TestCommitAllAndRemoveKeepsBranchAndDocs(t *testing.T) {
	co := setup(t)
	w := New(t.TempDir(), []config.Repo{{Key: "backend", Path: co, Base: "staging"}}, execx.OS{})
	ctx := context.Background()
	if err := w.Prepare(ctx, 2, "agent/T2-y", []string{"backend"}); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(w.TaskDir(2), "backend")
	if err := w.CommitAll(ctx, 2, "backend", "msg"); err != nil {
		t.Fatalf("clean commit: %v", err)
	}
	if n, err := w.Ahead(ctx, 2, "backend"); err != nil || n != 0 {
		t.Fatalf("ahead before commit: %d %v", n, err)
	}
	os.WriteFile(filepath.Join(wt, "new.go"), []byte("package app\n"), 0o644)
	if err := w.CommitAll(ctx, 2, "backend", "T2: add new"); err != nil {
		t.Fatal(err)
	}
	if got := git(t, wt, "log", "-1", "--format=%s"); got != "T2: add new" {
		t.Fatalf("log %s", got)
	}
	if n, err := w.Ahead(ctx, 2, "backend"); err != nil || n != 1 {
		t.Fatalf("ahead after commit: %d %v", n, err)
	}
	os.WriteFile(filepath.Join(w.TaskDir(2), "prd.md"), []byte("prd"), 0o644)
	if err := w.Remove(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("worktree still there")
	}
	if _, err := os.Stat(filepath.Join(w.TaskDir(2), "prd.md")); err != nil {
		t.Fatal("docs removed")
	}
	git(t, co, "rev-parse", "--verify", "refs/heads/agent/T2-y")
	// Preparing again after removal reuses the existing branch.
	if err := w.Prepare(ctx, 2, "agent/T2-y", []string{"backend"}); err != nil {
		t.Fatalf("re-prepare: %v", err)
	}
}

type fakeEx struct {
	calls []string
	fail  string // command line that fails
}

func (f *fakeEx) Run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, dir+": "+line)
	if line == f.fail {
		return []byte(strings.Repeat("noise\n", 100) + "FAIL: TestX"), errors.New("exit 1")
	}
	return []byte("ok"), nil
}

func TestCheckReportsFailingCommand(t *testing.T) {
	ex := &fakeEx{fail: "npm run test -- --run"}
	repos := []config.Repo{
		{Key: "backend", Checks: [][]string{{"make", "unit-tests"}}},
		{Key: "web", Checks: [][]string{{"npm", "run", "lint"}, {"npm", "run", "test", "--", "--run"}, {"npm", "run", "build"}}},
	}
	w := New("/data", repos, ex)
	ok, report := w.Check(context.Background(), 3, []string{"backend", "web"})
	if ok {
		t.Fatal("want failure")
	}
	if !strings.Contains(report, "web") || !strings.Contains(report, "npm run test -- --run") || !strings.Contains(report, "FAIL: TestX") {
		t.Fatalf("report %s", report)
	}
	if strings.Count(report, "noise") > 60 {
		t.Fatal("report not trimmed to 60 lines")
	}
	for _, c := range ex.calls {
		if strings.Contains(c, "npm run build") {
			t.Fatal("ran build after test failed")
		}
	}
	if !strings.HasPrefix(ex.calls[0], "/data/tasks/T3/backend: make unit-tests") {
		t.Fatalf("calls %v", ex.calls)
	}
	ok, _ = New("/data", repos, &fakeEx{}).Check(context.Background(), 3, []string{"backend"})
	if !ok {
		t.Fatal("want pass")
	}
}

func TestWriteClaudeMD(t *testing.T) {
	dir := t.TempDir()
	repos := []config.Repo{{Key: "backend", Base: "staging"}, {Key: "web", Base: "main"}, {Key: "mobile", Base: "main"}, {Key: "devagent", Base: "main"}}
	if err := WriteClaudeMD(dir, repos); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	for _, s := range []string{"backend/", "web/", "mobile/", "api/docs/", "CLAUDE.md", "backend/docs/features/INDEX.md", "`devagent/`", "internal/perms"} {
		if !strings.Contains(string(b), s) {
			t.Errorf("missing %q", s)
		}
	}
}

func TestFailureOutputKeepsGoTestFailuresOverNoise(t *testing.T) {
	var b strings.Builder
	b.WriteString("=== RUN   TestBroken\n    broken_test.go:12: want 2, got 3\n--- FAIL: TestBroken (0.00s)\nFAIL\ncoverage: 10.0% of statements\nFAIL\tgitlab.com/x/broken\t0.1s\n")
	for i := 0; i < 80; i++ {
		b.WriteString("=== RUN   TestSkipped\n    db_test.go:48: needs Postgres; skipped under -short\n--- SKIP: TestSkipped (0.00s)\n")
		b.WriteString("=== RUN   TestOK\n    ok_test.go:5: log line\n--- PASS: TestOK (0.00s)\n")
	}
	b.WriteString("PASS\ncoverage: 0.0% of statements\nok  \tgitlab.com/x/fine (cached)\tcoverage: 0.0% of statements\n\tgitlab.com/x/notests\t\tcoverage: 0.0% of statements\nFAIL\nmake: *** [unit-tests] Error 1\n")
	got := failureOutput(b.String(), 60)
	for _, want := range []string{"--- FAIL: TestBroken", "want 2, got 3", "FAIL\tgitlab.com/x/broken", "make: *** [unit-tests] Error 1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	for _, noise := range []string{"SKIP", "skipped under", "PASS", "log line", "x/fine", "x/notests"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise %q kept in:\n%s", noise, got)
		}
	}
}

func TestFailureOutputLeavesOtherOutputAlone(t *testing.T) {
	in := strings.Repeat("noise\n", 100) + "FAIL: TestX"
	if got, want := failureOutput(in, 60), tail(in, 60); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
