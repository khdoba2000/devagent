package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/task"
)

func TestResumeOnlyInFlight(t *testing.T) {
	h := newHarness(t, step{text: "Implemented."})
	h.seed(t, task.Task{ThreadID: 7, Phase: task.Implementing, RunInFlight: true, AffectedRepos: []string{"backend"},
		RunPID: 4242, LastRun: &task.RunRecord{Name: "implement", Setup: true, Pending: []string{"use int64 ids"}}})
	h.seed(t, task.Task{ThreadID: 8, Phase: task.AwaitSpec, AffectedRepos: []string{"web"}})
	if err := h.e.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	specs := h.c.all()
	if len(specs) != 1 || !specs[0].Resume || !strings.Contains(specs[0].Prompt, "interrupted") {
		t.Fatalf("runs %+v", specs)
	}
	// The interrupted step's own instruction and the owner's queued message are replayed.
	if !strings.Contains(specs[0].Prompt, "Work only in these worktrees") || !strings.Contains(specs[0].Prompt, "use int64 ids") {
		t.Fatalf("prompt lost the interrupted step: %s", specs[0].Prompt)
	}
	// Setup may have been what was interrupted (npm ci), so it runs again.
	if h.ws.has("setup backend") != 1 {
		t.Fatal("setup not re-run")
	}
	if !slices.Equal(h.killed, []int{4242}) {
		t.Fatalf("stale claude not killed: %v", h.killed)
	}
	if !h.n.said(0, "devagent online") || !h.n.said(0, "T2") {
		t.Fatalf("no online message: %v", h.n.sends)
	}
	if got := h.task(t, 8); got.Phase != task.AwaitSpec {
		t.Fatal("gated task changed")
	}
}

func TestPollMarksDone(t *testing.T) {
	h := newHarness(t)
	h.seed(t, task.Task{ThreadID: 7, Phase: task.Review, AffectedRepos: []string{"backend", "web"},
		PRURLs: map[string]string{"backend": "https://example/backend/1", "web": "https://example/web/1"}})
	h.seed(t, task.Task{ThreadID: 8, Phase: task.Review, AffectedRepos: []string{"mobile"},
		PRURLs: map[string]string{"mobile": "https://example/mobile/2"}})
	h.p.closed["https://example/backend/1"] = true
	h.p.closed["https://example/web/1"] = true
	if err := h.e.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	if got := h.task(t, 7); got.Phase != task.Done {
		t.Fatalf("phase %s", got.Phase)
	}
	if h.ws.has("remove T1") != 1 || h.ws.has("remove T2") != 0 {
		t.Fatalf("calls %v", h.ws.calls)
	}
	if got := h.task(t, 8); got.Phase != task.Review {
		t.Fatal("open PR task closed")
	}
}

func TestCancelKillsRun(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	h := newHarness(t, step{block: block})
	h.c.started = make(chan claude.RunSpec, 2)
	tk, _ := h.e.NewTask(ctx, "x")
	<-h.c.started
	h.e.Cancel(ctx, tk.ThreadID)
	done := make(chan struct{})
	go func() { h.e.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run not killed")
	}
	got := h.task(t, tk.ThreadID)
	if got.Phase != task.Cancelled || got.RunInFlight {
		t.Fatalf("%+v", got)
	}
	if h.ws.has("remove T1") != 1 || !h.n.said(tk.ThreadID, "Cancelled") {
		t.Fatalf("cleanup missing %v", h.ws.calls)
	}
}

func TestMarkDone(t *testing.T) {
	h := newHarness(t)
	inReview(h, t)
	h.e.MarkDone(ctx, 7)
	h.e.Wait()
	if got := h.task(t, 7); got.Phase != task.Done {
		t.Fatalf("phase %s", got.Phase)
	}
	if h.ws.has("remove") != 1 {
		t.Fatal("worktrees not removed")
	}
}

func TestMessageAfterDone(t *testing.T) {
	h := newHarness(t)
	h.seed(t, task.Task{ThreadID: 7, Phase: task.Done})
	h.e.OnMessage(ctx, 7, "one more thing")
	h.e.Wait()
	if len(h.c.all()) != 0 || !h.n.said(7, "/new") {
		t.Fatal("closed task reopened")
	}
}

func TestShutdownLeavesRunInFlight(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	h := newHarness(t, step{block: block})
	h.c.started = make(chan claude.RunSpec, 2)
	tk, _ := h.e.NewTask(ctx, "x")
	<-h.c.started
	h.e.Shutdown()
	if got := h.task(t, tk.ThreadID); !got.RunInFlight || got.Phase != task.Clarify {
		t.Fatalf("%+v", got)
	}
}
