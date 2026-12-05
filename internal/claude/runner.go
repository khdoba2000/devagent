package claude

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Runner runs one agent turn-sequence to completion.
type Runner interface {
	Run(ctx context.Context, spec RunSpec, onProgress Progress) (Result, error)
}

// CLI runs the real claude binary.
type CLI struct{ bin, settings, pluginDir string }

// NewCLI returns a Runner for the claude binary at bin.
func NewCLI(bin, settingsPath, pluginDir string) *CLI {
	return &CLI{bin: bin, settings: settingsPath, pluginDir: pluginDir}
}

// Run starts claude, streams its output and enforces the timeout and turn limit.
// It returns an error only when the process cannot be started.
func (c *CLI) Run(ctx context.Context, spec RunSpec, onProgress Progress) (Result, error) {
	cmd := exec.Command(c.bin, BuildArgs(spec, c.settings, c.pluginDir)...)
	cmd.Dir = spec.Dir
	cmd.Env = childEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	cmd.Stderr = cmd.Stdout // StdoutPipe set Stdout; CLI errors arrive on either stream
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("start claude: %w", err)
	}
	if spec.OnStart != nil {
		spec.OnStart(cmd.Process.Pid)
	}

	var (
		once   sync.Once
		reason string
	)
	kill := func(why string) {
		once.Do(func() {
			reason = why
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		})
	}
	timer := time.AfterFunc(spec.Timeout, func() { kill("timeout") })
	defer timer.Stop()
	stop := context.AfterFunc(ctx, func() { kill("cancelled") })
	defer stop()

	res, perr := parse(out, onProgress, func(n int) {
		if spec.MaxTurns > 0 && n > spec.MaxTurns {
			kill("max_turns")
		}
	})
	werr := cmd.Wait()
	once.Do(func() {}) // no kill after this point
	if reason != "" {
		res.Reason, res.IsError = reason, true
		res.Text = strings.TrimSpace(fmt.Sprintf("run stopped: %s\n%s", reason, res.Text))
		return res, nil
	}
	if perr != nil {
		res.IsError, res.Reason = true, "exit"
		res.Text = perr.Error()
	} else if werr != nil && !res.IsError {
		res.IsError, res.Reason = true, "exit"
	}
	return res, nil
}

// Variables the agent never gets: the bot's token, and credentials it could push or call APIs with.
var hiddenEnv = []string{"TELEGRAM_BOT_TOKEN", "SSH_AUTH_SOCK", "GH_TOKEN", "GITHUB_TOKEN", "GITLAB_TOKEN", "GLAB_TOKEN"}

// childEnv is the bot's environment minus secrets, plus a backstop that makes `git push`
// to origin fail even if the agent reaches git through a tool its permissions allow (go run, make, npm).
// The bot's own pushes use its normal environment.
func childEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if contains(hiddenEnv, name) || strings.HasPrefix(name, "GIT_CONFIG_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=remote.origin.pushurl",
		"GIT_CONFIG_VALUE_0=disabled://devagent-agent-may-not-push",
	)
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
