// Package execx runs external commands behind an interface so callers can be tested with fakes.
package execx

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

// Runner runs a command in dir and returns its combined output.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) ([]byte, error)
}

// OS runs real processes. Each runs in its own process group; cancelling ctx kills the
// whole group, so a hung grandchild (a test binary under make) cannot keep it running.
type OS struct{}

// Run implements Runner.
func (OS) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd.CombinedOutput()
}
