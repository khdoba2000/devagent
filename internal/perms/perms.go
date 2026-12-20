// Package perms decides which tools the agent may use in each phase.
package perms

import (
	"fmt"

	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/task"
)

// Built-in tools that appear even in sealed runs and must never be used (docs/cli-notes.md).
var alwaysDenied = []string{
	"WebFetch", "WebSearch", "RemoteTrigger", "PushNotification", "SendMessage",
	"CronCreate", "CronDelete", "CronList", "ScheduleWakeup", "EnterWorktree", "ExitWorktree",
	"DesignSync", "Monitor", "ListAgents", "TaskStop", "NotebookEdit",
}

var implBash = []string{
	"Bash(go:*)", "Bash(make:*)", "Bash(npm:*)", "Bash(npx:*)", "Bash(fvm:*)", "Bash(dart:*)", "Bash(flutter:*)",
	"Bash(git status:*)", "Bash(git diff:*)", "Bash(git add:*)", "Bash(git commit:*)", "Bash(git log:*)",
	"Bash(git show:*)", "Bash(ls:*)", "Bash(cat:*)",
	// The agent starts in the task dir and moves into a worktree with cd; read-only
	// helpers let it pipe and peek. Each part of a compound command must match a rule.
	"Bash(cd:*)", "Bash(head:*)", "Bash(tail:*)", "Bash(grep:*)", "Bash(wc:*)", "Bash(sed -n:*)",
}

var implDenied = []string{
	"Bash(git push:*)", "Bash(git merge:*)", "Bash(git rebase:*)", "Bash(git reset:*)", "Bash(git checkout:*)",
	"Bash(git switch:*)", "Bash(git branch:*)", "Bash(git worktree:*)", "Bash(gh:*)", "Bash(glab:*)",
}

// editRule is the verified absolute-path form: "//" followed by the absolute path.
func editRule(absPattern string) string { return "Edit(//" + absPattern + ")" }

// For returns the permissions for a run in phase. editableRepos are the repo keys
// (worktree dir names) the agent may change; only used when implementing or revising.
func For(phase task.Phase, taskDir string, editableRepos []string) claude.Perms {
	docs := editRule(taskDir + "/*.md")
	switch phase {
	case task.Clarify, task.PRDDraft, task.SpecDraft:
		return claude.Perms{
			Mode:       "dontAsk",
			Allowed:    []string{"Read", "Grep", "Glob", docs},
			Disallowed: append([]string{"Bash"}, alwaysDenied...),
		}
	case task.Implementing, task.Revising:
		allowed := []string{"Read", "Grep", "Glob", "TodoWrite", "Task", "Skill", docs}
		for _, k := range editableRepos {
			allowed = append(allowed, editRule(taskDir+"/"+k+"/**"))
		}
		return claude.Perms{
			Mode:       "dontAsk",
			Allowed:    append(allowed, implBash...),
			Disallowed: append(append([]string{}, implDenied...), alwaysDenied...),
		}
	}
	panic(fmt.Sprintf("perms: no agent run in phase %s", phase))
}

// ReleaseNotes is for the run that drafts store release notes: it may only read
// (the change list in its release dir) and reply. No file edits, no commands.
func ReleaseNotes() claude.Perms {
	return claude.Perms{
		Mode:       "dontAsk",
		Allowed:    []string{"Read", "Grep", "Glob"},
		Disallowed: append([]string{"Bash", "Edit", "Write"}, alwaysDenied...),
	}
}
