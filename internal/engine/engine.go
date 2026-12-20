// Package engine drives tasks through their phases: it runs the agent, posts documents,
// enforces the approval gates, runs checks and publishes branches.
package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitlab.com/barbertop/devagent/internal/apk"
	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/marker"
	"gitlab.com/barbertop/devagent/internal/perms"
	"gitlab.com/barbertop/devagent/internal/prompts"
	"gitlab.com/barbertop/devagent/internal/store"
	"gitlab.com/barbertop/devagent/internal/task"
	"gitlab.com/barbertop/devagent/internal/workspace"
)

// Notifier is the chat side (Telegram).
type Notifier interface {
	CreateTopic(ctx context.Context, name string) (threadID int, err error)
	Send(ctx context.Context, threadID int, text string) (msgID int, err error)
	Edit(ctx context.Context, threadID, msgID int, text string) error
	SendFile(ctx context.Context, threadID int, path, caption string) error
	// SendButton sends text with one inline button; tapping it sends data back (see BuildAPK).
	SendButton(ctx context.Context, threadID int, text, label, data string) (msgID int, err error)
}

// APKBuilder builds test APKs of a branch in CI (see package apk).
type APKBuilder interface {
	Start(ctx context.Context, repo config.Repo, branch string) (apk.Run, error)
	Wait(ctx context.Context, repo config.Repo, run apk.Run) error
	Download(ctx context.Context, repo config.Repo, run apk.Run, dir string) (string, error)
}

// APKSharer uploads APKs too big for Telegram and returns a download link (see package apkshare).
type APKSharer interface {
	Upload(ctx context.Context, taskID int64, path string) (url string, err error)
	TTL() time.Duration // how long links work
}

// Workspace manages task dirs and worktrees (see package workspace).
type Workspace interface {
	TaskDir(id int64) string
	Prepare(ctx context.Context, id int64, branch string, keys []string) error
	Setup(ctx context.Context, id int64, key string) error
	Check(ctx context.Context, id int64, keys []string) (bool, string)
	CommitAll(ctx context.Context, id int64, key, msg string) error
	// Ahead counts the commits the repo's task branch has over its base.
	Ahead(ctx context.Context, id int64, key string) (int, error)
	Remove(ctx context.Context, id int64) error
}

// Publisher pushes branches and manages MRs/PRs (see package publish).
type Publisher interface {
	Push(ctx context.Context, worktree, branch string) error
	Open(ctx context.Context, repo config.Repo, worktree, branch, title, body string) (string, error)
	Closed(ctx context.Context, repo config.Repo, url string) (bool, error)
}

// Deps are the engine's collaborators.
type Deps struct {
	Store  *store.Store
	Claude claude.Runner
	WS     Workspace
	Pub    Publisher
	Notify Notifier
	APK    APKBuilder // nil: test APKs are not offered
	Share  APKSharer  // nil: APKs over 50 MB get the CI run link instead of a download link
	// Release prepares and watches store releases; nil: releases are not offered.
	Release Releaser
	Cfg     config.Config
	NewID   func() string // new Claude session ids; defaults to random UUIDs
	// KillGroup kills a claude process group left over from a crashed bot; defaults to killStaleClaude.
	KillGroup func(pid int)
}

// Owner-facing texts.
const (
	MsgNothingToApprove = "Nothing is waiting for approval."
	MsgQueuedMessage    = "Got it. I'll pass this on when the current step finishes."
	MsgClosed           = "This task is closed. Start a new one with /new in General."
	MsgNoTask           = "There's no task in this topic. Start one with /new in General."
	msgApproveHint      = "Reply `approve`, or tell me what to change."

	MsgAPKOffer      = "Build a test APK of this branch?"
	MsgAPKLabel      = "📦 Build APK"
	APKButtonData    = "apk"
	MsgAPKNotNow     = "A test APK can be built only when this task's mobile changes are pushed and waiting for review."
	MsgAPKRunning    = "An APK build for this task is already running."
	apkMaxBytes      = 50 << 20 // Telegram's limit for files sent by bots
	apkMobileRepoKey = "mobile"
)

// Engine is safe for concurrent use. All task reads-modify-writes happen under mu;
// agent runs, checks and pushes happen outside it.
type Engine struct {
	d       Deps
	mu      sync.Mutex
	sem     chan struct{}
	cancels map[int64]context.CancelFunc
	apks    map[int64]bool // tasks with a test APK build running (in memory only)
	// relMu serializes PollRelease, so a merged release PR is tagged once.
	relMu       sync.Mutex
	relWatching bool // a goReleaseWatch loop is running (guarded by mu)
	wg          sync.WaitGroup
	base        context.Context
	stop        context.CancelFunc
}

// New returns an Engine.
func New(d Deps) *Engine {
	if d.NewID == nil {
		d.NewID = newUUID
	}
	if d.KillGroup == nil {
		d.KillGroup = killStaleClaude
	}
	n := d.Cfg.Limits.MaxConcurrent
	if n < 1 {
		n = 1
	}
	base, stop := context.WithCancel(context.Background())
	return &Engine{d: d, sem: make(chan struct{}, n), cancels: map[int64]context.CancelFunc{}, apks: map[int64]bool{}, base: base, stop: stop}
}

// Wait blocks until no background work is running.
func (e *Engine) Wait() { e.wg.Wait() }

// Shutdown kills running agents without recording their outcome, so they resume on the next start.
func (e *Engine) Shutdown() {
	e.stop()
	e.wg.Wait()
}

// NewTask creates a task and its topic and starts clarifying it.
func (e *Engine) NewTask(ctx context.Context, description string) (task.Task, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	title := firstLine(description, 40)
	t := task.Task{Title: title, Description: description, Phase: task.Clarify, SessionID: e.d.NewID()}
	if err := e.d.Store.Create(&t); err != nil {
		return t, err
	}
	th, err := e.d.Notify.CreateTopic(ctx, fmt.Sprintf("T%d %s", t.ID, title))
	if err != nil {
		return t, fmt.Errorf("create topic: %w", err)
	}
	t.ThreadID = th
	t.Branch = fmt.Sprintf("agent/T%d-%s", t.ID, task.Slug(title))
	_ = e.d.Store.LogMessage(t.ID, "owner", description)
	e.launch(&t, run{name: "clarify", fresh: true})
	return t, nil
}

// OnMessage handles a text the owner sent in a task's topic.
func (e *Engine) OnMessage(ctx context.Context, threadID int, text string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, err := e.d.Store.ByThread(threadID)
	if errors.Is(err, store.ErrNotFound) {
		e.send(threadID, MsgNoTask)
		return nil
	}
	if err != nil {
		return err
	}
	_ = e.d.Store.LogMessage(t.ID, "owner", text)
	switch {
	case t.Phase.Terminal():
		e.send(threadID, MsgClosed)
	case task.IsApprove(text):
		if !t.Phase.AtGate() {
			e.send(threadID, MsgNothingToApprove)
			return nil
		}
		e.apply(&t, task.Event{Kind: task.EvApprove}, info{})
	case t.RunInFlight || t.Phase == task.Checking || t.Phase == task.Pushing:
		t.Pending = append(t.Pending, text)
		if err := e.d.Store.Save(t); err != nil {
			return err
		}
		e.send(threadID, MsgQueuedMessage)
	default:
		e.apply(&t, task.Event{Kind: task.EvUserMessage}, info{text: text})
	}
	return nil
}

// Cancel stops a task. Its branches stay; its worktrees are removed.
func (e *Engine) Cancel(ctx context.Context, threadID int) error {
	return e.command(threadID, task.EvCancel)
}

// MarkDone closes a task in review.
func (e *Engine) MarkDone(ctx context.Context, threadID int) error {
	return e.command(threadID, task.EvDone)
}

func (e *Engine) command(threadID int, kind task.EventKind) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, err := e.d.Store.ByThread(threadID)
	if errors.Is(err, store.ErrNotFound) {
		e.send(threadID, MsgNoTask)
		return nil
	}
	if err != nil {
		return err
	}
	if _, _, err := task.Next(t, task.Event{Kind: kind}, e.d.Cfg.Limits.FixAttempts); err != nil {
		e.send(threadID, fmt.Sprintf("Can't do that while the task is %s.", t.Phase))
		return nil
	}
	e.apply(&t, task.Event{Kind: kind}, info{})
	return nil
}

// Status describes one task (threadID != 0) or every active task.
func (e *Engine) Status(ctx context.Context, threadID int) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if threadID != 0 {
		t, err := e.d.Store.ByThread(threadID)
		if errors.Is(err, store.ErrNotFound) {
			return MsgNoTask, nil
		}
		if err != nil {
			return "", err
		}
		return statusLine(t), nil
	}
	ts, err := e.d.Store.Active()
	if err != nil {
		return "", err
	}
	var lines []string
	for _, t := range ts {
		lines = append(lines, statusLine(t))
	}
	if len(lines) == 0 {
		lines = append(lines, "No active tasks.")
	}
	if r, err := e.d.Store.ActiveRelease(); err == nil {
		lines = append(lines, "Store "+releaseLine(r))
	}
	return strings.Join(lines, "\n"), nil
}

func statusLine(t task.Task) string {
	s := fmt.Sprintf("T%d %s: %s", t.ID, t.Title, t.Phase)
	if t.RunInFlight {
		s += " (agent working)"
	}
	if len(t.AffectedRepos) > 0 {
		s += " [" + strings.Join(t.AffectedRepos, ", ") + "]"
	}
	for _, k := range sortedKeys(t.PRURLs) {
		s += "\n  " + k + ": " + t.PRURLs[k]
	}
	return s
}

// info carries the details of an event that the state machine does not need.
type info struct {
	text    string // owner message or agent reply
	report  string // check report
	reason  string // why something failed
	docPath string // document to post
	// failedFrom, on an EvError, overrides the phase a retry goes back to.
	failedFrom task.Phase
}

// run is one agent run to launch.
type run struct {
	name  string
	data  prompts.Data
	fresh bool // first run of the session
	setup bool // run repo setup before the agent
	// interrupted: this run replays one that was cut off; the prompt says so first.
	interrupted bool
}

// apply feeds ev to the state machine, saves the task and performs the action. Caller holds mu.
func (e *Engine) apply(t *task.Task, ev task.Event, in info) {
	from := t.Phase
	next, act, err := task.Next(*t, ev, e.d.Cfg.Limits.FixAttempts)
	if err != nil {
		e.send(t.ThreadID, fmt.Sprintf("Can't do that while the task is %s.", t.Phase))
		return
	}
	t.Phase = next
	switch {
	case next == task.Failed:
		t.FailedFrom = from
		if in.failedFrom != "" {
			t.FailedFrom = in.failedFrom
		}
	case from == task.SpecDraft && next == task.AwaitSpec:
		t.AffectedRepos = ev.Marker.AffectedRepos
	case from == task.Revising && next == task.AwaitAddendum:
		t.PendingRepos = union(t.AffectedRepos, ev.Marker.AffectedRepos)
		t.AddendumN++
	case from == task.AwaitAddendum && next == task.Implementing:
		t.AffectedRepos, t.PendingRepos = t.PendingRepos, nil
	case from == task.Checking && next == task.Implementing:
		t.FixAttempts++
	case from == task.Failed && next == task.Implementing && t.FailedFrom == task.Checking:
		t.FixAttempts = 0
	case from == task.Checking && next == task.Pushing:
		t.FixAttempts = 0
	}
	if err := e.d.Store.Save(*t); err != nil {
		e.send(t.ThreadID, "Couldn't save the task: "+err.Error())
		return
	}

	switch act {
	case task.ActRun:
		e.startPhase(t, from, ev, in)
	case task.ActRunChecks:
		e.goChecks(t.ID)
	case task.ActPush:
		e.goPush(t.ID)
	case task.ActPostDoc:
		e.postDoc(t, in)
	case task.ActNotify:
		e.notify(t, in)
	case task.ActCleanup:
		if cancel, ok := e.cancels[t.ID]; ok {
			cancel() // the run's goroutine cleans up when it sees the terminal phase
		} else {
			e.goCleanup(*t)
		}
	}
	e.drainPending(t)
}

// startPhase begins the work of the phase the task just entered with ActRun.
func (e *Engine) startPhase(t *task.Task, from task.Phase, ev task.Event, in info) {
	switch t.Phase {
	case task.Checking: // resumed after a failure
		e.goChecks(t.ID)
		return
	case task.Pushing:
		e.goPush(t.ID)
		return
	}
	r := run{data: prompts.Data{Message: in.text}}
	switch {
	case from == task.Failed && t.FailedFrom == task.Checking:
		r.name = "fix" // no report: the failing output is earlier in this session
	case from == task.Failed:
		e.replay(t, in.text)
		return
	case t.Phase == task.Clarify:
		r.name = "clarify"
	case t.Phase == task.PRDDraft:
		r.name = "prd"
	case t.Phase == task.SpecDraft:
		r.name = "spec"
	case t.Phase == task.Implementing && from == task.Checking:
		r.name, r.data.Report = "fix", in.report
	case t.Phase == task.Implementing:
		r.name, r.setup = "implement", true
		if from == task.AwaitAddendum {
			r.data.Addendum = addendumName(t.AddendumN)
		}
	case t.Phase == task.Revising:
		r.name = "revise"
	}
	e.launch(t, r)
}

// drainPending turns messages queued during a run into a normal message once the task is idle.
func (e *Engine) drainPending(t *task.Task) {
	if len(t.Pending) == 0 || t.RunInFlight || t.Phase.Terminal() {
		return
	}
	switch t.Phase {
	case task.Clarify, task.AwaitPRD, task.AwaitSpec, task.AwaitAddendum, task.Review, task.Failed:
	default:
		return
	}
	text := strings.Join(t.Pending, "\n\n")
	t.Pending = nil
	e.apply(t, task.Event{Kind: task.EvUserMessage}, info{text: text})
}

// replay re-runs the task's last run after an interruption or failure, prefixed with a note
// that it was interrupted. message, if any, is the owner's new message. Caller holds mu.
func (e *Engine) replay(t *task.Task, message string) {
	lr := t.LastRun
	if lr == nil {
		lr = &task.RunRecord{Name: "clarify"}
	}
	r := run{name: lr.Name, setup: lr.Setup, interrupted: true, data: prompts.Data{
		Message: lr.Message, Report: lr.Report, Addendum: lr.Addendum}}
	t.Pending = append(append([]string(nil), lr.Pending...), t.Pending...)
	if message != "" {
		t.Pending = append(t.Pending, message)
	}
	e.launch(t, r)
}

// launch marks the task as running and starts the agent in the background. Caller holds mu.
func (e *Engine) launch(t *task.Task, r run) {
	r.data.TaskID, r.data.Title, r.data.Description = t.ID, t.Title, t.Description
	r.data.TaskDir = e.d.WS.TaskDir(t.ID)
	r.data.Repos, r.data.AddendumN = t.AffectedRepos, t.AddendumN
	r.data.Pending, t.Pending = t.Pending, nil
	t.LastRun = &task.RunRecord{Name: r.name, Message: r.data.Message, Report: r.data.Report,
		Addendum: r.data.Addendum, Pending: r.data.Pending, Setup: r.setup}
	t.RunInFlight = true
	if err := e.d.Store.Save(*t); err != nil {
		t.RunInFlight = false
		e.send(t.ThreadID, "Couldn't save the task: "+err.Error())
		return
	}
	snapshot := *t
	// Registered under mu before the goroutine starts, so Cancel always finds it.
	ctx, cancel := context.WithCancel(e.base)
	e.cancels[t.ID] = cancel
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		res := e.runAgent(ctx, snapshot, r)
		cancel()
		e.mu.Lock()
		delete(e.cancels, snapshot.ID)
		e.mu.Unlock()
		e.finishRun(snapshot.ID, res)
	}()
}

func (e *Engine) runAgent(ctx context.Context, t task.Task, r run) claude.Result {
	select {
	case e.sem <- struct{}{}:
	default:
		e.send(t.ThreadID, fmt.Sprintf("Queued: %d tasks are already running.", cap(e.sem)))
		select {
		case e.sem <- struct{}{}:
		case <-ctx.Done():
			return claude.Result{IsError: true, Reason: "cancelled", Text: "cancelled while queued"}
		}
	}
	defer func() { <-e.sem }()

	dir := e.d.WS.TaskDir(t.ID)
	if err := e.d.WS.Prepare(ctx, t.ID, t.Branch, e.repoKeys()); err != nil {
		return claude.Result{IsError: true, Text: "preparing worktrees: " + err.Error()}
	}
	if err := workspace.WriteClaudeMD(dir, e.d.Cfg.Repos); err != nil {
		return claude.Result{IsError: true, Text: "writing CLAUDE.md: " + err.Error()}
	}
	if r.setup {
		sctx, cancel := context.WithTimeout(ctx, e.d.Cfg.Limits.ImplTimeout)
		defer cancel()
		for _, k := range t.AffectedRepos {
			if err := e.d.WS.Setup(sctx, t.ID, k); err != nil {
				return claude.Result{IsError: true, Text: "setting up " + k + ": " + err.Error()}
			}
		}
	}
	prompt, err := prompts.Render(r.name, r.data)
	if err != nil {
		return claude.Result{IsError: true, Text: err.Error()}
	}
	if r.interrupted {
		note, err := prompts.Render("interrupted", r.data)
		if err != nil {
			return claude.Result{IsError: true, Text: err.Error()}
		}
		prompt = note + "\n---\n\n" + prompt
	}
	timeout, turns := e.d.Cfg.Limits.DocTimeout, e.d.Cfg.Limits.DocTurns
	if t.Phase == task.Implementing || t.Phase == task.Revising {
		timeout, turns = e.d.Cfg.Limits.ImplTimeout, e.d.Cfg.Limits.ImplTurns
	}
	spec := claude.RunSpec{
		Dir: dir, Prompt: prompt, SessionID: t.SessionID, Resume: !r.fresh,
		Perms: perms.For(t.Phase, dir, t.AffectedRepos), Timeout: timeout, MaxTurns: turns,
		OnStart: func(pid int) { e.setPID(t.ID, pid) },
	}
	progress := e.progress(ctx, t)
	res, err := e.d.Claude.Run(ctx, spec, progress)
	if err == nil && spec.Resume && res.IsError && strings.Contains(res.Text, "No conversation found") {
		// The session never got created (e.g. the first run was killed early): start it now.
		spec.Resume = false
		res, err = e.d.Claude.Run(ctx, spec, progress)
	}
	if err != nil {
		return claude.Result{IsError: true, Text: err.Error()}
	}
	return res
}

func (e *Engine) setPID(id int64, pid int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t, err := e.d.Store.Get(id); err == nil && t.RunInFlight {
		t.RunPID = pid
		_ = e.d.Store.Save(t)
	}
}

// progress keeps one message per run updated with the agent's latest action, at most every 3s.
func (e *Engine) progress(ctx context.Context, t task.Task) claude.Progress {
	msgID, _ := e.d.Notify.Send(ctx, t.ThreadID, fmt.Sprintf("Working (%s)…", t.Phase))
	var last time.Time
	return func(line string) {
		if msgID == 0 || time.Since(last) < 3*time.Second {
			return
		}
		last = time.Now()
		_ = e.d.Notify.Edit(ctx, t.ThreadID, msgID, fmt.Sprintf("Working (%s)… %s", t.Phase, line))
	}
}

// finishRun records the outcome of an agent run.
func (e *Engine) finishRun(id int64, res claude.Result) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.base.Err() != nil {
		return // shutting down: leave RunInFlight set so the run resumes on next start
	}
	t, err := e.d.Store.Get(id)
	if err != nil {
		return
	}
	t.RunInFlight, t.RunPID = false, 0
	if t.Phase.Terminal() { // cancelled while running
		_ = e.d.Store.Save(t)
		e.goCleanup(t)
		return
	}
	_ = e.d.Store.LogMessage(t.ID, "agent", res.Text)
	dir := e.d.WS.TaskDir(t.ID)
	in := info{text: stripMarkers(res.Text)}
	if res.IsError {
		in.reason = res.Text
		e.apply(&t, task.Event{Kind: task.EvError}, in)
		return
	}
	m, perr := marker.Parse(res.Text)
	if perr != nil {
		in.reason = perr.Error()
		e.apply(&t, task.Event{Kind: task.EvError}, in)
		return
	}
	ev := task.Event{Kind: task.EvRunDone, Marker: m}
	switch t.Phase {
	case task.PRDDraft:
		in.docPath = filepath.Join(dir, "prd.md")
		ev.DocExists = exists(in.docPath)
		in.reason = "the agent finished without writing prd.md"
	case task.SpecDraft:
		in.docPath = filepath.Join(dir, "spec.md")
		ev.DocExists = exists(in.docPath)
		in.reason = "the agent finished without writing spec.md or listing the affected repos"
	case task.Revising:
		if m != nil && m.Addendum != "" {
			in.docPath = filepath.Join(dir, filepath.Base(m.Addendum))
			if !exists(in.docPath) {
				in.reason = "the agent announced " + m.Addendum + " but did not write it"
				e.apply(&t, task.Event{Kind: task.EvError}, in)
				return
			}
			ev.NewRepos = len(union(t.AffectedRepos, m.AffectedRepos)) > len(t.AffectedRepos)
		}
	}
	e.apply(&t, ev, in)
}

// postDoc sends the phase's document and the agent's summary. Caller holds mu.
func (e *Engine) postDoc(t *task.Task, in info) {
	path := in.docPath
	if path == "" {
		return
	}
	_ = e.d.Notify.SendFile(e.base, t.ThreadID, path, filepath.Base(path))
	e.send(t.ThreadID, strings.TrimSpace(in.text)+"\n\n"+msgApproveHint)
}

// notify tells the owner about the phase the task just entered. Caller holds mu.
func (e *Engine) notify(t *task.Task, in info) {
	switch t.Phase {
	case task.Clarify:
		e.send(t.ThreadID, in.text)
	case task.Failed:
		msg := "Stopped: " + in.reason
		if in.report != "" {
			msg += "\n\n" + in.report
		}
		e.send(t.ThreadID, msg+"\n\nSend a message to retry this step, or /cancel.")
	case task.Review:
		var b strings.Builder
		b.WriteString("Ready for review:\n")
		for _, k := range sortedKeys(t.PRURLs) {
			fmt.Fprintf(&b, "- %s: %s\n", k, t.PRURLs[k])
		}
		b.WriteString("\nReply here to request changes, or /done when finished.")
		e.send(t.ThreadID, b.String())
		if _, ok := e.apkRepo(*t); ok {
			_, _ = e.d.Notify.SendButton(e.base, t.ThreadID, MsgAPKOffer, MsgAPKLabel, APKButtonData)
		}
	}
}

// apkRepo returns the mobile repo if a test APK of t's branch can be built now:
// t is in review with its mobile changes pushed, and the feature is configured.
func (e *Engine) apkRepo(t task.Task) (config.Repo, bool) {
	repo, ok := e.d.Cfg.Repo(apkMobileRepoKey)
	if !ok || repo.APKWorkflow == "" || e.d.APK == nil {
		return repo, false
	}
	if t.Phase != task.Review || !contains(t.AffectedRepos, apkMobileRepoKey) || t.PRURLs[apkMobileRepoKey] == "" {
		return repo, false
	}
	return repo, true
}

// BuildAPK builds a test APK of the task's mobile branch in CI and posts it to the topic.
// The owner asks for it with the button offered at review, or with /apk.
func (e *Engine) BuildAPK(ctx context.Context, threadID int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, err := e.d.Store.ByThread(threadID)
	if errors.Is(err, store.ErrNotFound) {
		e.send(threadID, MsgNoTask)
		return nil
	}
	if err != nil {
		return err
	}
	repo, ok := e.apkRepo(t)
	switch {
	case t.Phase.Terminal():
		e.send(threadID, MsgClosed)
	case !ok:
		e.send(threadID, MsgAPKNotNow)
	case e.apks[t.ID]:
		e.send(threadID, MsgAPKRunning)
	default:
		e.apks[t.ID] = true
		e.goAPK(t, repo)
	}
	return nil
}

// goAPK runs one test APK build in the background. It is not tied to the task's cancel func
// (a revision run may own that) and stops only on shutdown or APKTimeout. Caller holds mu.
func (e *Engine) goAPK(t task.Task, repo config.Repo) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.apks, t.ID)
			e.mu.Unlock()
		}()
		timeout := e.d.Cfg.Limits.APKTimeout
		if timeout <= 0 {
			timeout = 45 * time.Minute
		}
		ctx, cancel := context.WithTimeout(e.base, timeout)
		defer cancel()
		say := func(text string) {
			if e.base.Err() == nil { // shutting down: say nothing
				e.send(t.ThreadID, text)
			}
		}
		run, err := e.d.APK.Start(ctx, repo, t.Branch)
		if err != nil {
			say("Couldn't start the APK build: " + err.Error())
			return
		}
		say(fmt.Sprintf("Building a test APK of %s… %s", t.Branch, run.URL))
		if err := e.d.APK.Wait(ctx, repo, run); err != nil {
			say("APK build failed: " + err.Error() + "\nLog: " + run.URL)
			return
		}
		dir, err := os.MkdirTemp("", "devagent-apk-*")
		if err != nil {
			say("APK built, but I couldn't make a temp dir: " + err.Error() + "\nDownload it from: " + run.URL)
			return
		}
		defer os.RemoveAll(dir)
		path, err := e.d.APK.Download(ctx, repo, run, dir)
		if err != nil {
			say("APK built, but downloading it failed: " + err.Error() + "\nDownload it from: " + run.URL)
			return
		}
		fi, err := os.Stat(path)
		if err != nil {
			say("APK built, but I can't read it: " + err.Error() + "\nDownload it from: " + run.URL)
			return
		}
		caption := fmt.Sprintf("T%d · %s", t.ID, t.Branch)
		if v := apk.VersionFromName(path); v != "" {
			caption += " · v" + v
		}
		if fi.Size() > apkMaxBytes {
			mb := (fi.Size() + (1 << 20) - 1) >> 20
			if e.d.Share == nil {
				say(fmt.Sprintf("The APK is %d MB, over Telegram's 50 MB limit. Download it from: %s", mb, run.URL))
				return
			}
			link, err := e.d.Share.Upload(ctx, t.ID, path)
			if err != nil {
				say(fmt.Sprintf("The APK is %d MB, over Telegram's 50 MB limit, and uploading it failed: %s\nDownload it from: %s", mb, err, run.URL))
				return
			}
			say(fmt.Sprintf("%s — %d MB, too big for Telegram. Download (link valid %s): %s", caption, mb, linkLife(e.d.Share.TTL()), link))
			return
		}
		if e.base.Err() != nil {
			return
		}
		if err := e.d.Notify.SendFile(e.base, t.ThreadID, path, caption); err != nil {
			say("Couldn't send the APK: " + err.Error() + "\nDownload it from: " + run.URL)
		}
	}()
}

// linkLife says how long a download link works: "7 days", "1 day" or "12 hours".
func linkLife(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		if n := int(d / (24 * time.Hour)); n != 1 {
			return fmt.Sprintf("%d days", n)
		}
		return "1 day"
	}
	if h := int(d.Round(time.Hour) / time.Hour); h != 1 {
		return fmt.Sprintf("%d hours", h)
	}
	return "1 hour"
}

// goChecks runs the affected repos' checks in the background.
func (e *Engine) goChecks(id int64) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		t, ok := e.load(id, task.Checking)
		if !ok {
			return
		}
		e.send(t.ThreadID, "Running checks on "+strings.Join(t.AffectedRepos, ", ")+"…")
		ctx, done := e.cancellable(id, e.d.Cfg.Limits.ImplTimeout)
		passed, report := e.d.WS.Check(ctx, id, t.AffectedRepos)
		done()
		e.mu.Lock()
		defer e.mu.Unlock()
		if t, ok = e.reloadOrCleanup(id, task.Checking); !ok {
			return
		}
		if passed {
			e.apply(&t, task.Event{Kind: task.EvChecksPassed}, info{})
			return
		}
		e.apply(&t, task.Event{Kind: task.EvChecksFailed}, info{report: report,
			reason: fmt.Sprintf("checks still fail after %d fix attempts", e.d.Cfg.Limits.FixAttempts)})
	}()
}

// goPush commits, pushes and opens MRs/PRs for the affected repos in the background.
func (e *Engine) goPush(id int64) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		t, ok := e.load(id, task.Pushing)
		if !ok {
			return
		}
		ctx, done := e.cancellable(id, 15*time.Minute)
		urls, err := e.publish(ctx, t)
		done()
		e.mu.Lock()
		defer e.mu.Unlock()
		if t, ok = e.reloadOrCleanup(id, task.Pushing); !ok {
			return
		}
		if t.PRURLs == nil {
			t.PRURLs = map[string]string{}
		}
		for k, u := range urls {
			t.PRURLs[k] = u
		}
		if err != nil {
			in := info{reason: "publishing: " + err.Error()}
			if errors.Is(err, errNoChanges) {
				in.failedFrom = task.Implementing // pushing again would change nothing
			}
			e.apply(&t, task.Event{Kind: task.EvError}, in)
			return
		}
		e.apply(&t, task.Event{Kind: task.EvPushed}, info{})
	}()
}

// errNoChanges: no affected repo's branch has a commit over its base.
var errNoChanges = errors.New("no changes")

func (e *Engine) publish(ctx context.Context, t task.Task) (map[string]string, error) {
	title := fmt.Sprintf("T%d: %s", t.ID, t.Title)
	body := e.prBody(t)
	urls := map[string]string{}
	var unchanged []string
	for _, k := range t.AffectedRepos {
		repo, ok := e.d.Cfg.Repo(k)
		if !ok {
			return urls, fmt.Errorf("unknown repo %s", k)
		}
		wt := filepath.Join(e.d.WS.TaskDir(t.ID), k)
		if err := e.d.WS.CommitAll(ctx, t.ID, k, title); err != nil {
			return urls, fmt.Errorf("%s: commit: %w", k, err)
		}
		// A branch with no commits over its base would make an empty MR (GitLab)
		// or a refused PR (GitHub): leave the repo out.
		n, err := e.d.WS.Ahead(ctx, t.ID, k)
		if err != nil {
			return urls, fmt.Errorf("%s: %w", k, err)
		}
		if n == 0 {
			unchanged = append(unchanged, k)
			continue
		}
		if err := e.d.Pub.Push(ctx, wt, t.Branch); err != nil {
			return urls, fmt.Errorf("%s: push: %w", k, err)
		}
		if t.PRURLs[k] != "" {
			continue
		}
		u, err := e.d.Pub.Open(ctx, repo, wt, t.Branch, title, body)
		if err != nil {
			return urls, fmt.Errorf("%s: open: %w", k, err)
		}
		urls[k] = u
	}
	if len(unchanged) == len(t.AffectedRepos) {
		return urls, fmt.Errorf("%w in %s: the implementation step changed no files. Send any message to run it again", errNoChanges, strings.Join(unchanged, ", "))
	}
	if len(unchanged) > 0 {
		e.send(t.ThreadID, "No changes in "+strings.Join(unchanged, ", ")+", so no MR/PR there.")
	}
	return urls, nil
}

func (e *Engine) prBody(t task.Task) string {
	dir := e.d.WS.TaskDir(t.ID)
	var b strings.Builder
	for _, part := range []struct{ title, file string }{{"PRD", "prd.md"}, {"Technical spec", "spec.md"}} {
		if c, err := os.ReadFile(filepath.Join(dir, part.file)); err == nil {
			fmt.Fprintf(&b, "## %s\n\n%s\n\n", part.title, strings.TrimSpace(string(c)))
		}
	}
	for i := 1; i <= t.AddendumN; i++ {
		if c, err := os.ReadFile(filepath.Join(dir, addendumName(i))); err == nil {
			fmt.Fprintf(&b, "## Spec addendum %d\n\n%s\n\n", i, strings.TrimSpace(string(c)))
		}
	}
	b.WriteString("🤖 Generated by devagent with [Claude Code](https://claude.com/claude-code)\n")
	return b.String()
}

// goCleanup removes the task's worktrees and tells the owner.
func (e *Engine) goCleanup(t task.Task) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		msg := "Done. Worktrees removed; branches kept."
		if t.Phase == task.Cancelled {
			msg = "Cancelled. Worktrees removed; branches kept."
		}
		if err := e.d.WS.Remove(e.base, t.ID); err != nil {
			msg += "\nCouldn't remove worktrees: " + err.Error()
		}
		e.send(t.ThreadID, msg)
	}()
}

// cancellable returns a context bounded by timeout that Cancel can stop, and a func to release it.
func (e *Engine) cancellable(id int64, timeout time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(e.base, timeout)
	e.mu.Lock()
	e.cancels[id] = cancel
	e.mu.Unlock()
	return ctx, func() {
		cancel()
		e.mu.Lock()
		delete(e.cancels, id)
		e.mu.Unlock()
	}
}

// reloadOrCleanup is reload for background work: if the task was cancelled or closed meanwhile,
// it removes the worktrees (Cancel left that to us). Caller holds mu.
func (e *Engine) reloadOrCleanup(id int64, phase task.Phase) (task.Task, bool) {
	t, ok := e.reload(id, phase)
	if !ok && e.base.Err() == nil && t.Phase.Terminal() {
		e.goCleanup(t)
	}
	return t, ok
}

// load reads a task, if it is still in phase.
func (e *Engine) load(id int64, phase task.Phase) (task.Task, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reload(id, phase)
}

// reload re-reads a task; false if it moved on (e.g. cancelled) or we are shutting down. Caller holds mu.
func (e *Engine) reload(id int64, phase task.Phase) (task.Task, bool) {
	if e.base.Err() != nil {
		return task.Task{}, false
	}
	t, err := e.d.Store.Get(id)
	if err != nil || t.Phase != phase {
		return t, false
	}
	return t, true
}

// Resume restarts work that was in flight when the bot stopped, and posts the active tasks.
func (e *Engine) Resume(ctx context.Context) error {
	status, err := e.Status(ctx, 0)
	if err != nil {
		return err
	}
	e.send(0, "devagent online\n\n"+status)
	e.mu.Lock()
	defer e.mu.Unlock()
	ts, err := e.d.Store.Active()
	if err != nil {
		return err
	}
	for i := range ts {
		t := &ts[i]
		switch {
		case t.RunInFlight:
			if t.RunPID > 0 {
				e.d.KillGroup(t.RunPID) // a claude that outlived a crashed bot
			}
			t.RunPID = 0
			e.replay(t, "")
		case t.Phase == task.Checking:
			e.goChecks(t.ID)
		case t.Phase == task.Pushing:
			e.goPush(t.ID)
		}
	}
	e.resumeRelease()
	return nil
}

// PollOnce closes tasks in review whose MRs/PRs are all merged or closed.
func (e *Engine) PollOnce(ctx context.Context) error {
	e.mu.Lock()
	ts, err := e.d.Store.Active()
	e.mu.Unlock()
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Phase != task.Review || len(t.PRURLs) == 0 || !e.allClosed(ctx, t) {
			continue
		}
		offer := e.mobileMerged(ctx, t)
		e.mu.Lock()
		if cur, ok := e.reload(t.ID, task.Review); ok {
			e.apply(&cur, task.Event{Kind: task.EvAllClosed}, info{})
			if offer && cur.Phase == task.Done {
				e.offerRelease(cur)
			}
		}
		e.mu.Unlock()
	}
	return nil
}

func (e *Engine) allClosed(ctx context.Context, t task.Task) bool {
	for k, u := range t.PRURLs {
		repo, ok := e.d.Cfg.Repo(k)
		if !ok {
			return false
		}
		if closed, err := e.d.Pub.Closed(ctx, repo, u); err != nil || !closed {
			return false
		}
	}
	return true
}

func (e *Engine) send(threadID int, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	_, _ = e.d.Notify.Send(e.base, threadID, text)
}

func (e *Engine) repoKeys() []string {
	var ks []string
	for _, r := range e.d.Cfg.Repos {
		ks = append(ks, r.Key)
	}
	return ks
}

func addendumName(n int) string { return fmt.Sprintf("spec-addendum-%d.md", n) }

var markerRe = regexp.MustCompile("(?s)```devagent[ \t]*\n.*?```")

func stripMarkers(s string) string { return strings.TrimSpace(markerRe.ReplaceAllString(s, "")) }

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func union(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, x := range b {
		if !contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]string) []string {
	var ks []string
	for _, k := range []string{"backend", "web", "mobile", "devagent"} {
		if _, ok := m[k]; ok {
			ks = append(ks, k)
		}
	}
	return ks
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max])) + "…"
	}
	return s
}

// killStaleClaude kills process group pid if its leader is still a claude process.
func killStaleClaude(pid int) {
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil || !strings.Contains(string(out), "claude") {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
