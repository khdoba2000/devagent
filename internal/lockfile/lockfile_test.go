package lockfile

import (
	"path/filepath"
	"testing"
)

func TestSecondInstanceRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "devagent.lock")
	release, err := Acquire(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(p); err == nil {
		t.Fatal("second acquire must fail while the first holds the lock")
	}
	release()
	r2, err := Acquire(p)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	r2()
}
