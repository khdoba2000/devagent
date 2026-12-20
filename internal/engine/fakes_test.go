package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.com/barbertop/devagent/internal/apk"
	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/release"
	"gitlab.com/barbertop/devagent/internal/store"
	"gitlab.com/barbertop/devagent/internal/task"
)

const fence = "```"

func mark(json string) string { return "\n" + fence + "devagent\n" + json + "\n" + fence + "\n" }

// step is one scripted agent run.
type step struct {
	text  string
	write map[string]string // files to create in the task dir
	block chan struct{}     // wait for this (or ctx cancel) before returning
	err   bool
}

type fakeClaude struct {
	mu      sync.Mutex
	script  []step
	specs   []claude.RunSpec
	started chan claude.RunSpec
}

func (f *fakeClaude) Run(ctx context.Context, spec claude.RunSpec, p claude.Progress) (claude.Result, error) {
	f.mu.Lock()
	i := len(f.specs)
	f.specs = append(f.specs, spec)
	s := step{text: "ok"}
	if i < len(f.script) {
		s = f.script[i]
	}
	f.mu.Unlock()
	if spec.OnStart != nil {
		spec.OnStart(9000 + i)
	}
	if f.started != nil {
		f.started <- spec
	}
	if p != nil {
		p("Read something")
	}
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return claude.Result{SessionID: spec.SessionID, IsError: true, Reason: "cancelled"}, nil
		}
	}
	for name, body := range s.write {
		os.WriteFile(filepath.Join(spec.Dir, name), []byte(body), 0o644)
	}
	return claude.Result{SessionID: spec.SessionID, Text: s.text, IsError: s.err}, nil
}

func (f *fakeClaude) all() []claude.RunSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]claude.RunSpec(nil), f.specs...)
}

type sent struct {
	thread int
	text   string
}

type fakeNotify struct {
	mu       sync.Mutex
	topics   []string
	sends    []sent
	files    []string
	captions []string
	buttons  []sent // text|label|data
}

func (n *fakeNotify) SendButton(_ context.Context, thread int, text, label, data string) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.buttons = append(n.buttons, sent{thread, text + "|" + label + "|" + data})
	return 1000 + len(n.buttons), nil
}

func (n *fakeNotify) nButtons() int { n.mu.Lock(); defer n.mu.Unlock(); return len(n.buttons) }

func (n *fakeNotify) CreateTopic(_ context.Context, name string) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.topics = append(n.topics, name)
	return 100 + len(n.topics), nil
}

func (n *fakeNotify) Send(_ context.Context, thread int, text string) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sends = append(n.sends, sent{thread, text})
	return len(n.sends), nil
}

func (n *fakeNotify) Edit(context.Context, int, int, string) error { return nil }

func (n *fakeNotify) SendFile(_ context.Context, thread int, path, caption string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.files = append(n.files, filepath.Base(path))
	n.captions = append(n.captions, caption)
	return nil
}

// fakeAPK is a scripted APKBuilder. Download writes an APK of size bytes named name.
type fakeAPK struct {
	mu       sync.Mutex
	starts   []string // branches
	startErr error
	waitErr  error
	block    chan struct{} // Wait blocks on this (or ctx) when set
	name     string
	size     int64
}

func (f *fakeAPK) Start(_ context.Context, repo config.Repo, branch string) (apk.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, repo.Key+" "+branch)
	if f.startErr != nil {
		return apk.Run{}, f.startErr
	}
	return apk.Run{ID: 7, URL: "https://gh/run/7"}, nil
}

func (f *fakeAPK) Wait(ctx context.Context, _ config.Repo, _ apk.Run) error {
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return f.waitErr
}

func (f *fakeAPK) Download(_ context.Context, _ config.Repo, _ apk.Run, dir string) (string, error) {
	p := filepath.Join(dir, f.name)
	fh, err := os.Create(p)
	if err != nil {
		return "", err
	}
	defer fh.Close()
	return p, fh.Truncate(f.size)
}

func (f *fakeAPK) nStarts() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.starts) }

// fakeShare is a scripted APKSharer.
type fakeShare struct {
	mu      sync.Mutex
	uploads []string // "T<id> <file name>"
	err     error
	ttl     time.Duration
}

func (s *fakeShare) Upload(_ context.Context, taskID int64, path string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uploads = append(s.uploads, fmt.Sprintf("T%d %s", taskID, filepath.Base(path)))
	if s.err != nil {
		return "", s.err
	}
	return "https://s3.example/apk?sig=1", nil
}

func (s *fakeShare) TTL() time.Duration { return s.ttl }

// said reports whether any message in thread contains s.
func (n *fakeNotify) said(thread int, s string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range n.sends {
		if m.thread == thread && strings.Contains(m.text, s) {
			return true
		}
	}
	return false
}

type fakeWS struct {
	mu          sync.Mutex
	root        string
	calls       []string
	checks      []bool          // scripted Check results, in order; default pass
	blockChecks bool            // Check waits for ctx cancellation
	unchanged   map[string]bool // repo key → its branch has no commits over base
	nChecked    int
}

func (w *fakeWS) log(s string) { w.mu.Lock(); w.calls = append(w.calls, s); w.mu.Unlock() }

func (w *fakeWS) TaskDir(id int64) string { return filepath.Join(w.root, fmt.Sprintf("T%d", id)) }
func (w *fakeWS) Prepare(_ context.Context, id int64, branch string, keys []string) error {
	w.log(fmt.Sprintf("prepare %s %s", branch, strings.Join(keys, ",")))
	return os.MkdirAll(w.TaskDir(id), 0o755)
}
func (w *fakeWS) Setup(_ context.Context, id int64, key string) error {
	w.log("setup " + key)
	return nil
}
func (w *fakeWS) Check(ctx context.Context, id int64, keys []string) (bool, string) {
	if w.blockChecks {
		<-ctx.Done()
		w.log("check cancelled")
		return false, "cancelled"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ok := true
	if w.nChecked < len(w.checks) {
		ok = w.checks[w.nChecked]
	}
	w.nChecked++
	w.calls = append(w.calls, "check "+strings.Join(keys, ","))
	if ok {
		return true, ""
	}
	return false, "## web: `npm run lint` failed\nLINT-ERROR-42"
}
func (w *fakeWS) CommitAll(_ context.Context, id int64, key, msg string) error {
	w.log("commit " + key)
	return nil
}
func (w *fakeWS) Ahead(_ context.Context, id int64, key string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unchanged[key] {
		return 0, nil
	}
	return 1, nil
}
func (w *fakeWS) Remove(_ context.Context, id int64) error {
	w.log(fmt.Sprintf("remove T%d", id))
	return nil
}
func (w *fakeWS) has(prefix string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

type fakePub struct {
	mu     sync.Mutex
	pushed []string
	opened []string
	closed map[string]bool // url → closed
}

func (p *fakePub) Push(_ context.Context, wt, branch string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pushed = append(p.pushed, filepath.Base(wt))
	return nil
}
func (p *fakePub) Open(_ context.Context, repo config.Repo, wt, branch, title, body string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened = append(p.opened, repo.Key)
	return "https://example/" + repo.Key + "/1", nil
}
func (p *fakePub) Closed(_ context.Context, repo config.Repo, url string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed[url], nil
}

// fakeRelease is a scripted Releaser.
type fakeRelease struct {
	mu         sync.Mutex
	calls      []string
	prepareErr error
	pr         map[string]string // PR url → state
	mergeSHA   string
	version    string // VersionAt result
	tagErr     error
	runs       map[string]release.Run // workflow → run FindRun returns; missing: not started
	status     map[int64]release.Run  // run id → RunStatus result
	notes      release.Notes
}

func (f *fakeRelease) log(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }

func (f *fakeRelease) has(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeRelease) Prepare(_ context.Context, repo config.Repo, dir string) (release.Draft, error) {
	f.log("prepare " + dir)
	if f.prepareErr != nil {
		return release.Draft{}, f.prepareErr
	}
	wt := filepath.Join(dir, repo.Key)
	if err := os.MkdirAll(wt, 0o755); err != nil {
		return release.Draft{}, err
	}
	return release.Draft{Current: "1.7.8+72", Next: "1.7.9+73", LastTag: "v1.7.8+72", Changes: "- Add bonus screen",
		Branch: "release/v1.7.9+73", Worktree: wt}, nil
}

func (f *fakeRelease) WriteBump(_ context.Context, wt, next string, n release.Notes) error {
	f.mu.Lock()
	f.notes = n
	f.mu.Unlock()
	f.log("bump " + next)
	return nil
}

func (f *fakeRelease) Remove(_ context.Context, _ config.Repo, dir, branch string) error {
	f.log("remove " + filepath.Base(dir) + " " + branch)
	return nil
}

func (f *fakeRelease) PR(_ context.Context, _ config.Repo, url string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.pr[url]
	if st == "" {
		st = "OPEN"
	}
	if st == "MERGED" {
		return st, f.mergeSHA, nil
	}
	return st, "", nil
}

func (f *fakeRelease) VersionAt(_ context.Context, _ config.Repo, sha string) (string, error) {
	f.log("version-at " + sha)
	return f.version, nil
}

func (f *fakeRelease) Tag(_ context.Context, _ config.Repo, tag, sha string) error {
	f.log("tag " + tag + " " + sha)
	return f.tagErr
}

func (f *fakeRelease) FindRun(_ context.Context, _ config.Repo, wf, tag string) (release.Run, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "find "+wf+" "+tag)
	r, ok := f.runs[wf]
	return r, ok, nil
}

func (f *fakeRelease) RunStatus(_ context.Context, _ config.Repo, id int64) (release.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("status %d", id))
	return f.status[id], nil
}

type harness struct {
	killed []int
	e      *Engine
	c      *fakeClaude
	n      *fakeNotify
	ws     *fakeWS
	p      *fakePub
	apk    *fakeAPK
	rel    *fakeRelease
	st     *store.Store
}

func newHarness(t *testing.T, script ...step) *harness {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := &harness{c: &fakeClaude{script: script}, n: &fakeNotify{}, ws: &fakeWS{root: t.TempDir()}, p: &fakePub{closed: map[string]bool{}},
		apk: &fakeAPK{name: "topmaster-1.7.8+72-arm64.apk", size: 1 << 20}, st: st,
		rel: &fakeRelease{pr: map[string]string{}, runs: map[string]release.Run{}, status: map[int64]release.Run{}}}
	cfg := config.Config{
		DataDir: t.TempDir(),
		Repos: []config.Repo{{Key: "backend", Base: "staging", Host: "gitlab"}, {Key: "web", Base: "main", Host: "github"},
			{Key: "mobile", Base: "main", Host: "github", APKWorkflow: "android-apk.yml",
				ReleaseWorkflows: []string{"ios-release.yml", "android-release.yml"}}},
		Limits: config.Limits{MaxConcurrent: 2, DocTimeout: time.Minute, ImplTimeout: time.Minute, DocTurns: 10, ImplTurns: 10, FixAttempts: 3,
			ReleaseWatch: time.Hour},
	}
	n := 0
	h.e = New(Deps{Store: st, Claude: h.c, WS: h.ws, Pub: h.p, Notify: h.n, APK: h.apk, Release: h.rel, Cfg: cfg,
		NewID:     func() string { n++; return fmt.Sprintf("sess-%d", n) },
		KillGroup: func(pid int) { h.killed = append(h.killed, pid) }})
	return h
}

func (h *harness) task(t *testing.T, thread int) task.Task {
	t.Helper()
	x, err := h.st.ByThread(thread)
	if err != nil {
		t.Fatal(err)
	}
	return x
}
