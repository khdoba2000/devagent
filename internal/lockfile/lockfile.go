// Package lockfile keeps two devagent instances from running on the same data dir.
package lockfile

import (
	"fmt"
	"os"
	"syscall"
)

// Acquire takes an exclusive lock on path, or fails at once if another process holds it.
// The lock goes away with the process, so a crash never leaves it stuck.
func Acquire(path string) (release func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another devagent is already running (%s): %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
