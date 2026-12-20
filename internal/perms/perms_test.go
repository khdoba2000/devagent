package perms

import (
	"slices"
	"strings"
	"testing"

	"gitlab.com/barbertop/devagent/internal/task"
)

const dir = "/data/tasks/T1"

func TestDocsPhases(t *testing.T) {
	for _, p := range []task.Phase{task.Clarify, task.PRDDraft, task.SpecDraft} {
		got := For(p, dir, []string{"backend"})
		if got.Mode != "dontAsk" {
			t.Errorf("%s mode %s", p, got.Mode)
		}
		if !slices.Contains(got.Allowed, "Edit(///data/tasks/T1/*.md)") {
			t.Errorf("%s allowed %v", p, got.Allowed)
		}
		for _, a := range got.Allowed {
			if strings.Contains(a, "backend") || strings.HasPrefix(a, "Bash") {
				t.Errorf("%s must not allow %s", p, a)
			}
		}
		for _, d := range []string{"Bash", "WebFetch", "WebSearch", "RemoteTrigger", "PushNotification", "CronCreate"} {
			if !slices.Contains(got.Disallowed, d) {
				t.Errorf("%s must disallow %s", p, d)
			}
		}
	}
}

func TestImplementingEditsOnlyAffectedRepos(t *testing.T) {
	for _, p := range []task.Phase{task.Implementing, task.Revising} {
		got := For(p, dir, []string{"backend"})
		if !slices.Contains(got.Allowed, "Edit(///data/tasks/T1/backend/**)") {
			t.Errorf("%s allowed %v", p, got.Allowed)
		}
		if !slices.Contains(got.Allowed, "Edit(///data/tasks/T1/*.md)") {
			t.Errorf("%s needs addendum rule", p)
		}
		for _, a := range got.Allowed {
			if strings.Contains(a, "/web/") || strings.Contains(a, "/mobile/") {
				t.Errorf("%s must not allow %s", p, a)
			}
		}
		for _, d := range []string{"Bash(git push:*)", "Bash(gh:*)", "Bash(glab:*)", "Bash(git checkout:*)", "Bash(git worktree:*)", "SendMessage"} {
			if !slices.Contains(got.Disallowed, d) {
				t.Errorf("%s must disallow %s", p, d)
			}
		}
		for _, a := range []string{"Bash(cd:*)", "Bash(head:*)", "Bash(tail:*)", "Bash(grep:*)", "Bash(wc:*)", "Bash(sed -n:*)"} {
			if !slices.Contains(got.Allowed, a) {
				t.Errorf("%s must allow %s", p, a)
			}
		}
		if slices.Contains(got.Allowed, "Bash(sed:*)") {
			t.Errorf("%s must not allow in-place sed", p)
		}
		if slices.Contains(got.Disallowed, "Bash") {
			t.Errorf("%s needs Bash", p)
		}
	}
}

func TestReleaseNotesOnlyReads(t *testing.T) {
	got := ReleaseNotes()
	if got.Mode != "dontAsk" || !slices.Equal(got.Allowed, []string{"Read", "Grep", "Glob"}) {
		t.Fatalf("%+v", got)
	}
	for _, d := range []string{"Bash", "Edit", "Write", "WebFetch", "SendMessage"} {
		if !slices.Contains(got.Disallowed, d) {
			t.Errorf("must disallow %s", d)
		}
	}
}

func TestNoRunPhasePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("want panic")
		}
	}()
	For(task.AwaitSpec, dir, nil)
}
