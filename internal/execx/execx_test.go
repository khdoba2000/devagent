package execx

import (
	"context"
	"testing"
	"time"
)

// A cancelled command must not wait for grandchildren that hold its output pipe
// (e.g. `make` → `go test` → a hung test binary).
func TestCancelKillsWholeProcessTree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := OS{}.Run(ctx, t.TempDir(), "sh", "-c", "sleep 30 & sleep 30; wait")
	if err == nil {
		t.Fatal("want error")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestRunOutput(t *testing.T) {
	out, err := OS{}.Run(context.Background(), t.TempDir(), "sh", "-c", "echo hi; echo err >&2")
	if err != nil || string(out) != "hi\nerr\n" {
		t.Fatalf("%q %v", out, err)
	}
}
