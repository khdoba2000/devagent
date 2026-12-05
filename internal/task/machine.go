package task

import (
	"fmt"
	"strings"

	"gitlab.com/barbertop/devagent/internal/marker"
)

// EventKind is what happened to a task.
type EventKind int

// Event kinds.
const (
	EvUserMessage EventKind = iota
	EvApprove
	EvRunDone
	EvChecksPassed
	EvChecksFailed
	EvPushed
	EvAllClosed
	EvDone
	EvCancel
	EvError
)

// Event is an input to the state machine.
type Event struct {
	Kind      EventKind
	Marker    *marker.Marker // parsed from the run's final text, if any
	DocExists bool           // the phase's document was written
	NewRepos  bool           // an addendum names repos not yet affected
}

// Action is what the engine must do after a transition.
type Action int

// Actions.
const (
	ActNone Action = iota
	ActRun
	ActRunChecks
	ActPush
	ActPostDoc
	ActNotify
	ActCleanup
)

// Next returns the phase after ev and the action to take. An error means ev is not valid in t's phase.
func Next(t Task, ev Event, maxFix int) (Phase, Action, error) {
	p := t.Phase
	if p.Terminal() {
		return p, ActNone, fmt.Errorf("task is %s", p)
	}
	switch ev.Kind {
	case EvCancel:
		return Cancelled, ActCleanup, nil
	case EvError:
		return Failed, ActNotify, nil
	}
	m := ev.Marker
	switch p {
	case Clarify:
		switch ev.Kind {
		case EvUserMessage:
			return Clarify, ActRun, nil
		case EvRunDone:
			if m != nil && m.Ready {
				return PRDDraft, ActRun, nil
			}
			return Clarify, ActNotify, nil
		}
	case PRDDraft:
		if ev.Kind == EvRunDone {
			if ev.DocExists {
				return AwaitPRD, ActPostDoc, nil
			}
			return Failed, ActNotify, nil
		}
	case AwaitPRD:
		switch ev.Kind {
		case EvApprove:
			return SpecDraft, ActRun, nil
		case EvUserMessage:
			return PRDDraft, ActRun, nil
		}
	case SpecDraft:
		if ev.Kind == EvRunDone {
			if ev.DocExists && m != nil && len(m.AffectedRepos) > 0 {
				return AwaitSpec, ActPostDoc, nil
			}
			return Failed, ActNotify, nil
		}
	case AwaitSpec:
		switch ev.Kind {
		case EvApprove:
			return Implementing, ActRun, nil
		case EvUserMessage:
			return SpecDraft, ActRun, nil
		}
	case Implementing:
		if ev.Kind == EvRunDone {
			return Checking, ActRunChecks, nil
		}
	case Checking:
		switch ev.Kind {
		case EvChecksPassed:
			return Pushing, ActPush, nil
		case EvChecksFailed:
			if t.FixAttempts < maxFix {
				return Implementing, ActRun, nil
			}
			return Failed, ActNotify, nil
		}
	case Pushing:
		if ev.Kind == EvPushed {
			return Review, ActNotify, nil
		}
	case Review:
		switch ev.Kind {
		case EvUserMessage:
			return Revising, ActRun, nil
		case EvAllClosed, EvDone:
			return Done, ActCleanup, nil
		}
	case Revising:
		if ev.Kind == EvRunDone {
			// The agent writes an addendum instead of code only when the request needs a
			// new repo or an API change; either way nothing proceeds without approval.
			if m != nil && m.Addendum != "" {
				return AwaitAddendum, ActPostDoc, nil
			}
			return Checking, ActRunChecks, nil
		}
	case AwaitAddendum:
		switch ev.Kind {
		case EvApprove:
			return Implementing, ActRun, nil
		case EvUserMessage:
			return Revising, ActRun, nil
		}
	case Failed:
		if ev.Kind == EvUserMessage && t.FailedFrom == Checking {
			// Re-running the same checks on the same code would just fail again: let the agent fix it.
			return Implementing, ActRun, nil
		}
		if ev.Kind == EvUserMessage && t.FailedFrom != "" {
			return t.FailedFrom, ActRun, nil
		}
	}
	return p, ActNone, fmt.Errorf("event %d not valid in phase %s", ev.Kind, p)
}

// IsApprove reports whether the owner's text is the approve command.
func IsApprove(text string) bool {
	s := strings.ToLower(strings.TrimSpace(text))
	s = strings.TrimRight(s, ".!")
	return s == "approve"
}
