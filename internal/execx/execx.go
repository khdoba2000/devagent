// Package execx runs external commands behind an interface so callers can be tested with fakes.
package execx

import (
	"context"
	"os/exec"
)

// Runner runs a command in dir and returns its combined output.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) ([]byte, error)
}

// OS runs real processes.
type OS struct{}

// Run implements Runner.
func (OS) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}
