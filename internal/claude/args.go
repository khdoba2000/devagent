// Package claude runs the Claude Code CLI headless and sealed (see docs/cli-notes.md).
package claude

import "time"

// Perms are the tool permissions for one run.
type Perms struct {
	Allowed    []string
	Disallowed []string
	Mode       string
}

// RunSpec describes one agent run.
type RunSpec struct {
	Dir       string // working directory: the task dir
	Prompt    string
	SessionID string
	Resume    bool // false: start SessionID; true: resume it
	Perms     Perms
	Timeout   time.Duration
	MaxTurns  int
	OnStart   func(pid int) // called once the process (and its process group) exists
}

// BuildArgs returns the CLI arguments for spec. The prompt comes first so variadic
// flags can never swallow it.
func BuildArgs(spec RunSpec, settingsPath, pluginDir string) []string {
	a := []string{"-p", spec.Prompt,
		"--output-format", "stream-json", "--verbose",
		"--setting-sources", "project",
		"--settings", settingsPath,
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--plugin-dir", pluginDir,
	}
	if spec.Perms.Mode != "" {
		a = append(a, "--permission-mode", spec.Perms.Mode)
	}
	if spec.Resume {
		a = append(a, "--resume", spec.SessionID)
	} else {
		a = append(a, "--session-id", spec.SessionID)
	}
	if len(spec.Perms.Allowed) > 0 {
		a = append(append(a, "--allowedTools"), spec.Perms.Allowed...)
	}
	if len(spec.Perms.Disallowed) > 0 {
		a = append(append(a, "--disallowedTools"), spec.Perms.Disallowed...)
	}
	return a
}
