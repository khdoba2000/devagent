package release

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/execx"
)

var ctx = context.Background()

var mobile = config.Repo{Key: "mobile", Path: "/src/mobile", Base: "main"}

const sha = "0123456789abcdef0123456789abcdef01234567"

// fakeEx answers commands with a scripted function and records them.
type fakeEx struct {
	mu    sync.Mutex
	calls []string
	reply func(name string, args []string) (string, error)
}

func (f *fakeEx) Run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, dir+": "+name+" "+strings.Join(args, " "))
	f.mu.Unlock()
	out, err := f.reply(name, args)
	return []byte(out), err
}

func (f *fakeEx) has(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, s) {
			return true
		}
	}
	return false
}

func TestBump(t *testing.T) {
	for in, want := range map[string]string{"1.7.8+72": "1.7.9+73", "1.9.9+99": "1.9.10+100", " 2.0.0+1\n": "2.0.1+2"} {
		if got, err := Bump(in); err != nil || got != want {
			t.Errorf("Bump(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"1.7.8", "1.7+3", "v1.7.8+72", ""} {
		if _, err := Bump(in); err == nil {
			t.Errorf("Bump(%q) accepted", in)
		}
	}
}

func TestVersionOf(t *testing.T) {
	if v, err := VersionOf("name: ubarber\nversion: 1.7.8+72\nenvironment:\n"); err != nil || v != "1.7.8+72" {
		t.Fatalf("%q %v", v, err)
	}
	for _, in := range []string{"name: x\n", "version: 1.0.0+1\nversion: 1.0.0+2\n", "version: latest\n"} {
		if _, err := VersionOf(in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func block(json string) string { return "```release-notes\n" + json + "\n```" }

func TestParseNotes(t *testing.T) {
	// An extra "en" field (from an older prompt) is ignored.
	n, err := ParseNotes("Here:\n" + block(`{"uz":"x","ru":"y"}`) + "\nthen\n" + block(`{"uz":" Xatolar tuzatildi ","ru":"Исправления","en":"Fixes"}`))
	if err != nil || n != (Notes{UZ: "Xatolar tuzatildi", RU: "Исправления"}) {
		t.Fatalf("%+v %v", n, err)
	}
	long := strings.Repeat("ж", MaxPlayNotes+1)
	for name, in := range map[string]string{
		"no block":    "just text",
		"bad json":    block(`{"uz":`),
		"missing ru":  block(`{"uz":"a","en":"c"}`),
		"uz too long": block(`{"uz":"` + long + `","ru":"b"}`),
	} {
		if _, err := ParseNotes(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// 500 Cyrillic characters are within the limit (characters, not bytes).
	if _, err := ParseNotes(block(`{"uz":"` + long[:len(long)-2] + `","ru":"b"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestPrepare(t *testing.T) {
	f := &fakeEx{reply: func(name string, a []string) (string, error) {
		switch {
		case a[0] == "show":
			return "name: ubarber\nversion: 1.7.8+72\n", nil
		case a[0] == "describe":
			return "v1.7.8+72\n", nil
		case a[0] == "log":
			return "- Add bonus screen\n\n- Fix login\n", nil
		}
		return "", nil
	}}
	dir := t.TempDir()
	d, err := New(f).Prepare(ctx, mobile, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := Draft{Current: "1.7.8+72", Next: "1.7.9+73", LastTag: "v1.7.8+72", Changes: "- Add bonus screen\n\n- Fix login",
		Branch: "release/v1.7.9+73", Worktree: filepath.Join(dir, "mobile")}
	if d != want {
		t.Fatalf("%+v", d)
	}
	for _, c := range []string{
		"/src/mobile: git fetch -q --tags origin main",
		"/src/mobile: git show origin/main:pubspec.yaml",
		"/src/mobile: git log --no-merges --format=- %s%n%b v1.7.8+72..origin/main",
		"/src/mobile: git worktree add -q -b release/v1.7.9+73 " + filepath.Join(dir, "mobile") + " origin/main",
	} {
		if !f.has(c) {
			t.Errorf("missing %q in %v", c, f.calls)
		}
	}
}

func TestPrepareWithoutTagUsesWholeHistory(t *testing.T) {
	f := &fakeEx{reply: func(name string, a []string) (string, error) {
		switch a[0] {
		case "show":
			return "version: 1.0.0+1\n", nil
		case "describe":
			return "fatal: No names found", errors.New("exit 128")
		}
		return "", nil
	}}
	d, err := New(f).Prepare(ctx, mobile, t.TempDir())
	if err != nil || d.LastTag != "" || !f.has("git log --no-merges --format=- %s%n%b origin/main") {
		t.Fatalf("%+v %v %v", d, err, f.calls)
	}
}

func TestWriteBumpOnRealRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	wt := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = wt
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	pub := "name: ubarber\n# version: in a comment stays\nversion: 1.7.8+72\nenvironment:\n  sdk: '>=3.0.0'\n"
	os.WriteFile(filepath.Join(wt, "pubspec.yaml"), []byte(pub), 0o644)
	os.MkdirAll(filepath.Join(wt, "ios/fastlane/metadata/ru"), 0o755)
	os.WriteFile(filepath.Join(wt, NotesRU), []byte("old\n"), 0o644)
	// A stray en-US folder breaks the App Store upload: WriteBump removes it.
	os.MkdirAll(filepath.Join(wt, NotesENForbidden), 0o755)
	os.WriteFile(filepath.Join(wt, NotesENForbidden, "release_notes.txt"), []byte("old\n"), 0o644)
	git("add", "-A")
	git("commit", "-q", "-m", "init")

	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	n := Notes{UZ: "Yangi bonuslar", RU: "Новые бонусы"}
	if err := New(execx.OS{}).WriteBump(ctx, wt, "1.7.9+73", n); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(wt, "pubspec.yaml"))
	if string(got) != strings.Replace(pub, "version: 1.7.8+72", "version: 1.7.9+73", 1) {
		t.Fatalf("pubspec:\n%s", got)
	}
	for p, want := range map[string]string{NotesUZ: n.UZ, NotesRU: n.RU} {
		if b, _ := os.ReadFile(filepath.Join(wt, p)); string(b) != want+"\n" {
			t.Errorf("%s = %q", p, b)
		}
	}
	if _, err := os.Stat(filepath.Join(wt, NotesENForbidden)); !os.IsNotExist(err) {
		t.Errorf("en-US notes still there: %v", err)
	}
	cmd := exec.Command("git", "log", "--format=%s")
	cmd.Dir = wt
	out, _ := cmd.Output()
	if strings.TrimSpace(string(out)) != "Release v1.7.9+73\ninit" {
		t.Fatalf("log %q", out)
	}
	cmd = exec.Command("git", "status", "--porcelain")
	cmd.Dir = wt
	if out, _ := cmd.Output(); len(out) != 0 {
		t.Fatalf("uncommitted: %s", out)
	}
}

func TestPR(t *testing.T) {
	for _, c := range []struct {
		out, state, sha string
		err             bool
	}{
		{`{"state":"OPEN","mergeCommit":null}`, "OPEN", "", false},
		{`{"state":"CLOSED","mergeCommit":null}`, "CLOSED", "", false},
		{`{"state":"MERGED","mergeCommit":{"oid":"` + sha + `"}}`, "MERGED", sha, false},
		{`{"state":"MERGED","mergeCommit":null}`, "", "", true},
		{`nope`, "", "", true},
	} {
		f := &fakeEx{reply: func(string, []string) (string, error) { return c.out, nil }}
		st, s, err := New(f).PR(ctx, mobile, "https://gh/pr/9")
		if st != c.state || s != c.sha || (err != nil) != c.err {
			t.Errorf("%s: %q %q %v", c.out, st, s, err)
		}
		if !f.has("/src/mobile: gh pr view https://gh/pr/9 --json state,mergeCommit") {
			t.Errorf("calls %v", f.calls)
		}
	}
}

func TestVersionAt(t *testing.T) {
	f := &fakeEx{reply: func(_ string, a []string) (string, error) {
		if a[0] == "show" {
			return "version: 1.8.0+74\n", nil
		}
		return "", nil
	}}
	v, err := New(f).VersionAt(ctx, mobile, sha)
	if err != nil || v != "1.8.0+74" || !f.has("git show "+sha+":pubspec.yaml") {
		t.Fatalf("%q %v %v", v, err, f.calls)
	}
	if _, err := New(f).VersionAt(ctx, mobile, "HEAD; rm -rf"); err == nil {
		t.Fatal("bad sha accepted")
	}
}

func TestTagCreatesWhenMissing(t *testing.T) {
	f := &fakeEx{reply: func(_ string, a []string) (string, error) {
		if len(a) == 2 && a[0] == "api" {
			return "gh: Not Found (HTTP 404)", errors.New("exit 1")
		}
		return "{}", nil
	}}
	if err := New(f).Tag(ctx, mobile, "v1.7.9+73", sha); err != nil {
		t.Fatal(err)
	}
	if !f.has("gh api repos/{owner}/{repo}/git/ref/tags/v1.7.9%2B73") ||
		!f.has("gh api -X POST repos/{owner}/{repo}/git/refs -f ref=refs/tags/v1.7.9+73 -f sha="+sha) {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestTagNeverMovesExisting(t *testing.T) {
	f := &fakeEx{reply: func(string, []string) (string, error) { return `{"ref":"refs/tags/v1.7.9+73"}`, nil }}
	err := New(f).Tag(ctx, mobile, "v1.7.9+73", sha)
	if !errors.Is(err, ErrTagExists) || f.has("POST") {
		t.Fatalf("%v %v", err, f.calls)
	}
}

func TestTagLookupErrorStops(t *testing.T) {
	f := &fakeEx{reply: func(string, []string) (string, error) { return "connection refused", errors.New("exit 1") }}
	if err := New(f).Tag(ctx, mobile, "v1.7.9+73", sha); err == nil || f.has("POST") {
		t.Fatalf("%v %v", err, f.calls)
	}
}

func TestTagRejectsBadInput(t *testing.T) {
	f := &fakeEx{reply: func(string, []string) (string, error) { return "", nil }}
	for _, c := range [][2]string{{"main", sha}, {"v1.7.9+73", "abc"}} {
		if err := New(f).Tag(ctx, mobile, c[0], c[1]); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("ran %v", f.calls)
	}
}

func TestFindRunAndStatus(t *testing.T) {
	f := &fakeEx{reply: func(_ string, a []string) (string, error) {
		if a[1] == "list" {
			if a[3] == "ios-release.yml" {
				return `[{"databaseId":5,"url":"https://gh/run/5","status":"in_progress","conclusion":""}]`, nil
			}
			return `[]`, nil
		}
		return `{"databaseId":5,"url":"https://gh/run/5","status":"completed","conclusion":"success"}`, nil
	}}
	tl := New(f)
	r, ok, err := tl.FindRun(ctx, mobile, "ios-release.yml", "v1.7.9+73")
	if err != nil || !ok || r != (Run{ID: 5, URL: "https://gh/run/5", Status: "in_progress"}) {
		t.Fatalf("%+v %v %v", r, ok, err)
	}
	if !f.has("gh run list --workflow ios-release.yml --branch v1.7.9+73 --event push") {
		t.Fatalf("calls %v", f.calls)
	}
	if _, ok, _ := tl.FindRun(ctx, mobile, "android-release.yml", "v1.7.9+73"); ok {
		t.Fatal("found a run in an empty list")
	}
	r, err = tl.RunStatus(ctx, mobile, 5)
	if err != nil || !r.Completed() || r.Conclusion != "success" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestActive(t *testing.T) {
	for s, want := range map[string]bool{Drafting: true, PROpen: true, Building: true, Done: false, Failed: false, Cancelled: false} {
		if Active(s) != want {
			t.Errorf("Active(%s)", s)
		}
	}
}
