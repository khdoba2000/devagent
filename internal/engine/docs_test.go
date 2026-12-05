package engine

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/task"
)

var ctx = context.Background()

func TestHappyDocsFlow(t *testing.T) {
	h := newHarness(t,
		step{text: "1. Which screen?"},
		step{text: "Enough to write a PRD." + mark(`{"ready": true}`)},
		step{text: "PRD summary: bonus for barbers", write: map[string]string{"prd.md": "# PRD"}},
		step{text: "Spec summary" + mark(`{"affected_repos": ["backend", "mobile"]}`), write: map[string]string{"spec.md": "# Spec"}},
	)
	tk, err := h.e.NewTask(ctx, "Give barbers a bonus\nmore detail")
	if err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	if h.n.topics[0] != "T1 Give barbers a bonus" {
		t.Fatalf("topic %q", h.n.topics[0])
	}
	th := tk.ThreadID
	if got := h.task(t, th); got.Phase != task.Clarify || got.Branch != "agent/T1-give-barbers-a-bonus" {
		t.Fatalf("%+v", got)
	}
	if !h.n.said(th, "1. Which screen?") {
		t.Fatal("question not relayed")
	}
	specs := h.c.all()
	if specs[0].Resume || specs[0].SessionID != "sess-1" || specs[0].Dir != h.ws.TaskDir(1) {
		t.Fatalf("first run %+v", specs[0])
	}
	if !slices.Contains(specs[0].Perms.Disallowed, "Bash") {
		t.Fatal("clarify must not have Bash")
	}
	if h.ws.has("prepare agent/T1-give-barbers-a-bonus backend,web,mobile") == 0 {
		t.Fatalf("workspace not prepared: %v", h.ws.calls)
	}

	if err := h.e.OnMessage(ctx, th, "the home screen"); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	specs = h.c.all()
	if len(specs) != 3 {
		t.Fatalf("runs %d", len(specs))
	}
	if !specs[1].Resume || specs[1].SessionID != "sess-1" || !strings.Contains(specs[1].Prompt, "the home screen") {
		t.Fatalf("answer run %+v", specs[1])
	}
	if !strings.Contains(specs[2].Prompt, "prd.md") {
		t.Fatal("third run should write the PRD")
	}
	if got := h.task(t, th); got.Phase != task.AwaitPRD {
		t.Fatalf("phase %s", got.Phase)
	}
	if !slices.Contains(h.n.files, "prd.md") || !h.n.said(th, "PRD summary") || !h.n.said(th, "approve") {
		t.Fatalf("prd not posted: %v %v", h.n.files, h.n.sends)
	}

	h.e.OnMessage(ctx, th, "Approve")
	h.e.Wait()
	got := h.task(t, th)
	if got.Phase != task.AwaitSpec || !reflect.DeepEqual(got.AffectedRepos, []string{"backend", "mobile"}) {
		t.Fatalf("%+v", got)
	}
	if !slices.Contains(h.n.files, "spec.md") {
		t.Fatal("spec not posted")
	}
	if h.n.said(th, fence+"devagent") {
		t.Fatal("marker block leaked into Telegram")
	}
}

func TestFeedbackAtGateRevisesDoc(t *testing.T) {
	h := newHarness(t,
		step{text: "ready" + mark(`{"ready": true}`)},
		step{text: "PRD v1", write: map[string]string{"prd.md": "v1"}},
		step{text: "PRD v2", write: map[string]string{"prd.md": "v2"}},
	)
	tk, _ := h.e.NewTask(ctx, "x")
	h.e.Wait()
	h.e.OnMessage(ctx, tk.ThreadID, "add a limit of 3")
	h.e.Wait()
	specs := h.c.all()
	last := specs[len(specs)-1]
	if !strings.Contains(last.Prompt, "add a limit of 3") || !strings.Contains(last.Prompt, "prd.md") {
		t.Fatalf("prompt %s", last.Prompt)
	}
	if got := h.task(t, tk.ThreadID); got.Phase != task.AwaitPRD {
		t.Fatalf("phase %s", got.Phase)
	}
}

func TestApproveNotAtGate(t *testing.T) {
	h := newHarness(t, step{text: "Which screen?"})
	tk, _ := h.e.NewTask(ctx, "x")
	h.e.Wait()
	h.e.OnMessage(ctx, tk.ThreadID, "approve")
	h.e.Wait()
	if len(h.c.all()) != 1 {
		t.Fatal("approve must not reach the agent")
	}
	if !h.n.said(tk.ThreadID, "Nothing is waiting for approval") {
		t.Fatal("no reply")
	}
}

func TestMessageDuringRunIsQueued(t *testing.T) {
	block := make(chan struct{})
	h := newHarness(t, step{text: "Q1", block: block}, step{text: "Q2"})
	h.c.started = make(chan claude.RunSpec, 4)
	tk, _ := h.e.NewTask(ctx, "x")
	<-h.c.started
	if err := h.e.OnMessage(ctx, tk.ThreadID, "also X"); err != nil {
		t.Fatal(err)
	}
	if n := len(h.c.all()); n != 1 {
		t.Fatalf("second run started while first in flight: %d", n)
	}
	if !h.n.said(tk.ThreadID, "when the current step finishes") {
		t.Fatal("no ack")
	}
	close(block)
	<-h.c.started
	h.e.Wait()
	specs := h.c.all()
	if len(specs) != 2 || !strings.Contains(specs[1].Prompt, "also X") {
		t.Fatalf("queued message not delivered: %d %v", len(specs), specs)
	}
	if got := h.task(t, tk.ThreadID); len(got.Pending) != 0 || got.RunInFlight {
		t.Fatalf("%+v", got)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	block := make(chan struct{})
	h := newHarness(t, step{block: block}, step{block: block}, step{block: block})
	h.c.started = make(chan claude.RunSpec, 4)
	var threads []int
	for i := 0; i < 3; i++ {
		tk, _ := h.e.NewTask(ctx, "task")
		threads = append(threads, tk.ThreadID)
	}
	<-h.c.started
	<-h.c.started
	select {
	case <-h.c.started:
		t.Fatal("third run started past the limit")
	case <-time.After(200 * time.Millisecond):
	}
	queued := 0
	for _, th := range threads {
		if h.n.said(th, "Queued") {
			queued++
		}
	}
	if queued != 1 {
		t.Fatalf("queued notices %d", queued)
	}
	close(block)
	h.e.Wait()
	if len(h.c.all()) != 3 {
		t.Fatal("third run never ran")
	}
}

func TestMissingDocFails(t *testing.T) {
	h := newHarness(t,
		step{text: "ready" + mark(`{"ready": true}`)},
		step{text: "oops, forgot"},
		step{text: "PRD", write: map[string]string{"prd.md": "x"}},
	)
	tk, _ := h.e.NewTask(ctx, "x")
	h.e.Wait()
	got := h.task(t, tk.ThreadID)
	if got.Phase != task.Failed || got.FailedFrom != task.PRDDraft {
		t.Fatalf("%+v", got)
	}
	if !h.n.said(tk.ThreadID, "prd.md") {
		t.Fatal("failure reason not explained")
	}
	h.e.OnMessage(ctx, tk.ThreadID, "try again")
	h.e.Wait()
	if got := h.task(t, tk.ThreadID); got.Phase != task.AwaitPRD {
		t.Fatalf("phase %s", got.Phase)
	}
	retry := h.c.all()[2].Prompt
	if !strings.Contains(retry, "Write the PRD") || !strings.Contains(retry, "try again") {
		t.Fatalf("retry lost the step's instruction or the owner's message: %s", retry)
	}
}

func TestAgentErrorFails(t *testing.T) {
	h := newHarness(t, step{text: "run stopped: timeout", err: true})
	tk, _ := h.e.NewTask(ctx, "x")
	h.e.Wait()
	got := h.task(t, tk.ThreadID)
	if got.Phase != task.Failed || got.FailedFrom != task.Clarify || got.RunInFlight {
		t.Fatalf("%+v", got)
	}
	if !h.n.said(tk.ThreadID, "timeout") {
		t.Fatal("reason not shown")
	}
}

func TestUnknownThread(t *testing.T) {
	h := newHarness(t)
	h.e.OnMessage(ctx, 999, "hello")
	if !h.n.said(999, "/new") {
		t.Fatal("no hint")
	}
}
