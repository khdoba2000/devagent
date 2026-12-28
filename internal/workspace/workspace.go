// Package workspace manages per-task git worktrees, their setup and their checks.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/execx"
)

// Workspace owns <dataDir>/tasks. It never changes the owner's main checkouts' branches or files:
// in them it only runs fetch, worktree add/remove/prune and rev-parse.
type Workspace struct {
	dataDir string
	repos   map[string]config.Repo
	ex      execx.Runner
}

// New returns a Workspace.
func New(dataDir string, repos []config.Repo, ex execx.Runner) *Workspace {
	m := map[string]config.Repo{}
	for _, r := range repos {
		m[r.Key] = r
	}
	return &Workspace{dataDir: dataDir, repos: m, ex: ex}
}

// TaskDir is the task's directory: docs at the top, one worktree per repo key.
func (w *Workspace) TaskDir(id int64) string {
	return filepath.Join(w.dataDir, "tasks", fmt.Sprintf("T%d", id))
}

func (w *Workspace) repo(key string) (config.Repo, error) {
	r, ok := w.repos[key]
	if !ok {
		return r, fmt.Errorf("unknown repo %q", key)
	}
	return r, nil
}

func (w *Workspace) run(ctx context.Context, dir string, argv ...string) (string, error) {
	out, err := w.ex.Run(ctx, dir, argv[0], argv[1:]...)
	if err != nil {
		return string(out), fmt.Errorf("%s: %w\n%s", strings.Join(argv, " "), err, tail(string(out), 20))
	}
	return string(out), nil
}

// Prepare makes sure the task dir exists and each repo in keys has a worktree on branch,
// created from the freshly fetched origin/<base>. Existing worktrees are kept.
func (w *Workspace) Prepare(ctx context.Context, id int64, branch string, keys []string) error {
	dir := w.TaskDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, k := range keys {
		r, err := w.repo(k)
		if err != nil {
			return err
		}
		wt := filepath.Join(dir, k)
		if _, err := os.Stat(wt); err == nil {
			continue
		}
		if _, err := w.run(ctx, r.Path, "git", "fetch", "-q", "origin", r.Base); err != nil {
			return err
		}
		if _, err := w.run(ctx, r.Path, "git", "worktree", "prune"); err != nil {
			return err
		}
		if _, err := w.run(ctx, r.Path, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
			_, err = w.run(ctx, r.Path, "git", "worktree", "add", "-q", wt, branch)
			if err != nil {
				return err
			}
		} else if _, err := w.run(ctx, r.Path, "git", "worktree", "add", "-q", "-b", branch, wt, "origin/"+r.Base); err != nil {
			return err
		}
		for _, f := range r.CopyFiles {
			if err := copyFile(filepath.Join(r.Path, f), filepath.Join(wt, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// Setup runs the repo's setup commands (dependency install) in its worktree.
func (w *Workspace) Setup(ctx context.Context, id int64, key string) error {
	r, err := w.repo(key)
	if err != nil {
		return err
	}
	for _, c := range r.Setup {
		if _, err := w.run(ctx, filepath.Join(w.TaskDir(id), key), c...); err != nil {
			return err
		}
	}
	return nil
}

// Check runs every check of each repo in keys, stopping a repo at its first failure.
// The report shows the last 60 lines of each failing command's output, minus go test noise.
func (w *Workspace) Check(ctx context.Context, id int64, keys []string) (bool, string) {
	ok := true
	var b strings.Builder
	for _, k := range keys {
		r, err := w.repo(k)
		if err != nil {
			ok = false
			fmt.Fprintf(&b, "## %s: %v\n", k, err)
			continue
		}
		for _, c := range r.Checks {
			out, err := w.ex.Run(ctx, filepath.Join(w.TaskDir(id), k), c[0], c[1:]...)
			if err != nil {
				ok = false
				fmt.Fprintf(&b, "## %s: `%s` failed (%v)\n```\n%s\n```\n", k, strings.Join(c, " "), err, failureOutput(string(out), 60))
				break
			}
		}
	}
	return ok, b.String()
}

// CommitAll commits every change in the repo's worktree, if there are any.
func (w *Workspace) CommitAll(ctx context.Context, id int64, key, msg string) error {
	wt := filepath.Join(w.TaskDir(id), key)
	st, err := w.run(ctx, wt, "git", "status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(st) == "" {
		return nil
	}
	if _, err := w.run(ctx, wt, "git", "add", "-A"); err != nil {
		return err
	}
	_, err = w.run(ctx, wt, "git", "commit", "-q", "-m", msg)
	return err
}

// Ahead counts the commits the repo's worktree branch has over origin/<base>.
// 0 means the branch has nothing to publish.
func (w *Workspace) Ahead(ctx context.Context, id int64, key string) (int, error) {
	r, err := w.repo(key)
	if err != nil {
		return 0, err
	}
	out, err := w.run(ctx, filepath.Join(w.TaskDir(id), key), "git", "rev-list", "--count", "origin/"+r.Base+"..HEAD")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// Remove deletes the task's worktrees. Branches and the task's documents stay.
func (w *Workspace) Remove(ctx context.Context, id int64) error {
	dir := w.TaskDir(id)
	for k, r := range w.repos {
		wt := filepath.Join(dir, k)
		if _, err := os.Stat(wt); err != nil {
			continue
		}
		if _, err := w.run(ctx, r.Path, "git", "worktree", "remove", "--force", wt); err != nil {
			return err
		}
	}
	return nil
}

var (
	goTestStart = regexp.MustCompile(`^=== (RUN|CONT)\s+[^/\s]+$`) // a top-level test starts or resumes
	goTestOK    = regexp.MustCompile(`^--- (PASS|SKIP): `)
	goTestFail  = regexp.MustCompile(`^--- FAIL: `)
	goNoise     = regexp.MustCompile(`^(=== |\s*--- (PASS|SKIP): |PASS$|ok\s|coverage: |\s+\S+\s+coverage: |\?\s+\S+\s+\[no test files\])`)
)

// failureOutput returns the last n lines of a failed command's output. go test -v
// output is first stripped of the tests that passed or were skipped, with all they
// logged, and of the packages that passed, so they don't push the failure out of
// the window. Other output is only tailed.
func failureOutput(s string, n int) string {
	var kept, block []string // block: the lines of the top-level test being run
	inTest := false
	keep := func(ls []string) {
		for _, l := range ls {
			if !goNoise.MatchString(l) {
				kept = append(kept, l)
			}
		}
	}
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		switch {
		case goTestStart.MatchString(l):
			keep(block) // a test that ended without a result (paused, or no -v)
			block, inTest = nil, true
		case goTestOK.MatchString(l):
			block, inTest = nil, false
		case goTestFail.MatchString(l):
			keep(append(block, l))
			block, inTest = nil, false
		case inTest:
			block = append(block, l)
		default:
			keep([]string{l})
		}
	}
	keep(block) // the run stopped inside a test: a panic or a timeout
	return tail(strings.Join(kept, "\n"), n)
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
