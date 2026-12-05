// Package task holds the task model and the phase state machine.
package task

import "time"

// Phase is where a task is in its lifecycle.
type Phase string

// Phases, in lifecycle order.
const (
	Clarify       Phase = "clarify"
	PRDDraft      Phase = "prd_draft"
	AwaitPRD      Phase = "await_prd"
	SpecDraft     Phase = "spec_draft"
	AwaitSpec     Phase = "await_spec"
	Implementing  Phase = "implementing"
	Checking      Phase = "checking"
	Pushing       Phase = "pushing"
	Review        Phase = "review"
	Revising      Phase = "revising"
	AwaitAddendum Phase = "await_addendum"
	Done          Phase = "done"
	Cancelled     Phase = "cancelled"
	Failed        Phase = "failed"
)

// Terminal reports whether no further work happens in this phase.
func (p Phase) Terminal() bool { return p == Done || p == Cancelled }

// AtGate reports whether the task is waiting for the owner's approve.
func (p Phase) AtGate() bool { return p == AwaitPRD || p == AwaitSpec || p == AwaitAddendum }

// Task is one unit of work driven from one Telegram topic.
type Task struct {
	ID            int64
	ThreadID      int
	Title         string
	Description   string
	Phase         Phase
	FailedFrom    Phase
	SessionID     string
	AffectedRepos []string
	Branch        string
	PRURLs        map[string]string // repo key → MR/PR URL
	FixAttempts   int
	AddendumN     int
	PendingRepos  []string // repos an addendum adds; applied when it is approved
	RunInFlight   bool
	RunPID        int        // process group of the running claude, to kill it after a crash
	LastRun       *RunRecord // the most recent agent run, replayed after an interruption
	Pending       []string   // owner messages received during a run
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// RunRecord is what an agent run was asked to do, kept so it can be replayed.
type RunRecord struct {
	Name     string   `json:"name"`
	Message  string   `json:"message,omitempty"`
	Report   string   `json:"report,omitempty"`
	Addendum string   `json:"addendum,omitempty"`
	Pending  []string `json:"pending,omitempty"`
	Setup    bool     `json:"setup,omitempty"`
}
