package engine

import (
	"strings"
	"testing"
	"time"

	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/task"
)

// Review finding 1: a task whose checks failed for good recovers from the owner's message.
func TestChecksFailedTaskRecoversWithOwnerMessage(t *testing.T) {
	h := newHarness(t)
	h.ws.checks = []bool{false, false, false, false, true}
	atSpec(h, t)
	h.e.OnMessage(ctx, 7, "approve")
	h.e.Wait()
	if got := h.task(t, 7); got.Phase != task.Failed {
		t.Fatalf("setup: phase %s", got.Phase)
	}
	h.e.OnMessage(ctx, 7, "the vet failure is in foo.go")
	h.e.Wait()
	specs := h.c.all()
	last := specs[len(specs)-1]
	if !strings.Contains(last.Prompt, "the vet failure is in foo.go") || !strings.Contains(last.Prompt, "Fix the cause") {
		t.Fatalf("owner's hint not given to a fix run: %s", last.Prompt)
	}
	got := h.task(t, 7)
	if got.Phase != task.Review || got.FixAttempts != 0 {
		t.Fatalf("%+v", got)
	}
}

// Review finding 4: the running claude's pid is recorded so a restart can kill it.
func TestRunPIDRecorded(t *testing.T) {
	block := make(chan struct{})
	h := newHarness(t, step{block: block})
	h.c.started = make(chan claude.RunSpec, 2)
	tk, _ := h.e.NewTask(ctx, "x")
	<-h.c.started
	if got := h.task(t, tk.ThreadID); got.RunPID != 9000 {
		t.Fatalf("pid %d", got.RunPID)
	}
	close(block)
	h.e.Wait()
	if got := h.task(t, tk.ThreadID); got.RunPID != 0 {
		t.Fatalf("pid not cleared: %d", got.RunPID)
	}
}

// Review finding 6: /cancel stops running checks and cleans up once.
func TestCancelDuringChecks(t *testing.T) {
	h := newHarness(t)
	h.ws.blockChecks = true
	atSpec(h, t)
	h.e.OnMessage(ctx, 7, "approve")
	deadline := time.Now().Add(2 * time.Second)
	for h.task(t, 7).Phase != task.Checking {
		if time.Now().After(deadline) {
			t.Fatal("never reached checks")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	h.e.Cancel(ctx, 7)
	done := make(chan struct{})
	go func() { h.e.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("checks not stopped")
	}
	if h.ws.has("check cancelled") != 1 || h.ws.has("remove") != 1 || h.task(t, 7).Phase != task.Cancelled {
		t.Fatalf("calls %v phase %s", h.ws.calls, h.task(t, 7).Phase)
	}
}
