package task

import (
	"testing"

	"gitlab.com/barbertop/devagent/internal/marker"
)

func TestNext(t *testing.T) {
	ready := &marker.Marker{Ready: true}
	repos := &marker.Marker{AffectedRepos: []string{"backend"}}
	addAPI := &marker.Marker{Addendum: "spec-addendum-1.md", AffectedRepos: []string{"backend"}, APIChange: true}
	addNew := &marker.Marker{Addendum: "spec-addendum-1.md", AffectedRepos: []string{"backend", "web"}}

	cases := []struct {
		name   string
		from   Phase
		fix    int
		ev     Event
		want   Phase
		act    Action
		errors bool
	}{
		{"clarify msg", Clarify, 0, Event{Kind: EvUserMessage}, Clarify, ActRun, false},
		{"clarify ready", Clarify, 0, Event{Kind: EvRunDone, Marker: ready}, PRDDraft, ActRun, false},
		{"clarify question", Clarify, 0, Event{Kind: EvRunDone}, Clarify, ActNotify, false},
		{"prd written", PRDDraft, 0, Event{Kind: EvRunDone, DocExists: true}, AwaitPRD, ActPostDoc, false},
		{"prd missing", PRDDraft, 0, Event{Kind: EvRunDone}, Failed, ActNotify, false},
		{"prd approve", AwaitPRD, 0, Event{Kind: EvApprove}, SpecDraft, ActRun, false},
		{"prd feedback", AwaitPRD, 0, Event{Kind: EvUserMessage}, PRDDraft, ActRun, false},
		{"spec written", SpecDraft, 0, Event{Kind: EvRunDone, DocExists: true, Marker: repos}, AwaitSpec, ActPostDoc, false},
		{"spec no repos", SpecDraft, 0, Event{Kind: EvRunDone, DocExists: true}, Failed, ActNotify, false},
		{"spec no doc", SpecDraft, 0, Event{Kind: EvRunDone, Marker: repos}, Failed, ActNotify, false},
		{"spec approve", AwaitSpec, 0, Event{Kind: EvApprove}, Implementing, ActRun, false},
		{"spec feedback", AwaitSpec, 0, Event{Kind: EvUserMessage}, SpecDraft, ActRun, false},
		{"impl done", Implementing, 0, Event{Kind: EvRunDone}, Checking, ActRunChecks, false},
		{"checks pass", Checking, 1, Event{Kind: EvChecksPassed}, Pushing, ActPush, false},
		{"checks fail retry", Checking, 2, Event{Kind: EvChecksFailed}, Implementing, ActRun, false},
		{"checks fail give up", Checking, 3, Event{Kind: EvChecksFailed}, Failed, ActNotify, false},
		{"pushed", Pushing, 0, Event{Kind: EvPushed}, Review, ActNotify, false},
		{"review msg", Review, 0, Event{Kind: EvUserMessage}, Revising, ActRun, false},
		{"revise api change", Revising, 0, Event{Kind: EvRunDone, Marker: addAPI}, AwaitAddendum, ActPostDoc, false},
		{"revise new repo", Revising, 0, Event{Kind: EvRunDone, Marker: addNew, NewRepos: true}, AwaitAddendum, ActPostDoc, false},
		{"revise small", Revising, 0, Event{Kind: EvRunDone}, Checking, ActRunChecks, false},
		{"addendum approve", AwaitAddendum, 0, Event{Kind: EvApprove}, Implementing, ActRun, false},
		{"addendum feedback", AwaitAddendum, 0, Event{Kind: EvUserMessage}, Revising, ActRun, false},
		{"all closed", Review, 0, Event{Kind: EvAllClosed}, Done, ActCleanup, false},
		{"done cmd", Review, 0, Event{Kind: EvDone}, Done, ActCleanup, false},
		{"cancel impl", Implementing, 0, Event{Kind: EvCancel}, Cancelled, ActCleanup, false},
		{"cancel gate", AwaitSpec, 0, Event{Kind: EvCancel}, Cancelled, ActCleanup, false},
		{"cancel failed", Failed, 0, Event{Kind: EvCancel}, Cancelled, ActCleanup, false},
		{"error", Implementing, 0, Event{Kind: EvError}, Failed, ActNotify, false},
		{"approve mid impl", Implementing, 0, Event{Kind: EvApprove}, Implementing, ActNone, true},
		{"message when done", Done, 0, Event{Kind: EvUserMessage}, Done, ActNone, true},
		{"cancel when done", Done, 0, Event{Kind: EvCancel}, Done, ActNone, true},
		{"done not in review", Implementing, 0, Event{Kind: EvDone}, Implementing, ActNone, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, act, err := Next(Task{Phase: c.from, FixAttempts: c.fix}, c.ev, 3)
			if c.errors {
				if err == nil {
					t.Fatalf("want error, got %s", got)
				}
				return
			}
			if err != nil || got != c.want || act != c.act {
				t.Fatalf("got %s %v %v, want %s %v", got, act, err, c.want, c.act)
			}
		})
	}
}

func TestFailedResumesFromFailedFrom(t *testing.T) {
	got, act, err := Next(Task{Phase: Failed, FailedFrom: PRDDraft}, Event{Kind: EvUserMessage}, 3)
	if err != nil || got != PRDDraft || act != ActRun {
		t.Fatalf("got %s %v %v", got, act, err)
	}
}

func TestFailedChecksRetryRunsAFix(t *testing.T) {
	got, act, err := Next(Task{Phase: Failed, FailedFrom: Checking, FixAttempts: 3}, Event{Kind: EvUserMessage}, 3)
	if err != nil || got != Implementing || act != ActRun {
		t.Fatalf("got %s %v %v", got, act, err)
	}
}

func TestPhaseHelpers(t *testing.T) {
	for _, p := range []Phase{AwaitPRD, AwaitSpec, AwaitAddendum} {
		if !p.AtGate() {
			t.Errorf("%s should be a gate", p)
		}
	}
	if Clarify.AtGate() || Review.AtGate() {
		t.Error("not gates")
	}
	for _, p := range []Phase{Done, Cancelled} {
		if !p.Terminal() {
			t.Errorf("%s terminal", p)
		}
	}
	if Failed.Terminal() {
		t.Error("failed is resumable")
	}
}

func TestIsApprove(t *testing.T) {
	for _, s := range []string{"approve", " Approve. ", "APPROVE!", "approve\n"} {
		if !IsApprove(s) {
			t.Errorf("%q should approve", s)
		}
	}
	for _, s := range []string{"approved", "approve it", "ok", ""} {
		if IsApprove(s) {
			t.Errorf("%q should not approve", s)
		}
	}
}

func TestSlug(t *testing.T) {
	if got := Slug("Add SMS reminder toggle"); got != "add-sms-reminder-toggle" {
		t.Errorf("got %q", got)
	}
	if got := Slug("Мастерлар учун бонус"); got != "task" {
		t.Errorf("got %q", got)
	}
	long := Slug("make the barber calendar show the next seven days by default always")
	if len(long) > 30 || long[len(long)-1] == '-' {
		t.Errorf("got %q", long)
	}
	if got := Slug("  Fix: login!! (iOS) "); got != "fix-login-ios" {
		t.Errorf("got %q", got)
	}
}
