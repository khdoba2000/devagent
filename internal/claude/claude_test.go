package claude

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBuildArgs(t *testing.T) {
	spec := RunSpec{Prompt: "do it", SessionID: "sid-1", Perms: Perms{
		Allowed: []string{"Read", "Edit(//t/*.md)"}, Disallowed: []string{"Bash"}, Mode: "dontAsk"}}
	a := BuildArgs(spec, "/abs/agent-settings.json", "/plugins/sp")
	s := strings.Join(a, " ")
	if a[0] != "-p" || a[1] != "do it" {
		t.Fatalf("prompt must come first: %v", a)
	}
	for _, want := range []string{
		"--output-format stream-json", "--verbose", "--setting-sources project",
		"--settings /abs/agent-settings.json", "--strict-mcp-config", `--mcp-config {"mcpServers":{}}`,
		"--plugin-dir /plugins/sp", "--permission-mode dontAsk", "--session-id sid-1",
		"--allowedTools Read Edit(//t/*.md)", "--disallowedTools Bash",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
	if strings.Contains(s, "--resume") {
		t.Error("new session must not resume")
	}
	spec.Resume = true
	s = strings.Join(BuildArgs(spec, "/a", "/p"), " ")
	if !strings.Contains(s, "--resume sid-1") || strings.Contains(s, "--session-id") {
		t.Errorf("resume args: %s", s)
	}
}

func TestParseStreamSuccess(t *testing.T) {
	f, _ := os.Open("testdata/stream_success.jsonl")
	defer f.Close()
	var lines []string
	r, err := ParseStream(f, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if r.SessionID != "b3e68e9b-ea02-4b34-9ef1-91f1673373fe" || r.IsError || r.Turns != 2 {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(r.Text, "contains a single line: **`z`**") {
		t.Fatalf("text %q", r.Text)
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "Read ") || !strings.HasSuffix(lines[0], "a/f.txt") {
		t.Fatalf("progress %v", lines)
	}
}

func TestParseStreamError(t *testing.T) {
	f, _ := os.Open("testdata/stream_error.jsonl")
	defer f.Close()
	r, err := ParseStream(f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsError || r.Turns != 0 || !strings.Contains(r.Text, "No conversation found") {
		t.Fatalf("got %+v", r)
	}
}

func fake(t *testing.T, mode string) (*CLI, string) {
	t.Helper()
	pid := filepath.Join(t.TempDir(), "pid")
	t.Setenv("FAKE_MODE", mode)
	t.Setenv("FAKE_PID_FILE", pid)
	abs, _ := filepath.Abs("testdata/stream_success.jsonl")
	t.Setenv("FAKE_FIXTURE", abs)
	bin, _ := filepath.Abs("testdata/fakeclaude.sh")
	return NewCLI(bin, "/s", "/p"), pid
}

func assertDead(t *testing.T, pidFile string) {
	t.Helper()
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid == 0 {
		t.Fatal("no pid")
	}
	time.Sleep(50 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("process %d still alive", pid)
	}
}

func TestRunOK(t *testing.T) {
	c, _ := fake(t, "ok")
	r, err := c.Run(context.Background(), RunSpec{Dir: t.TempDir(), Prompt: "x", SessionID: "s", Timeout: 5 * time.Second, MaxTurns: 10}, nil)
	if err != nil || r.IsError || r.Turns != 2 || r.Reason != "" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestRunTimeout(t *testing.T) {
	c, pid := fake(t, "forever")
	start := time.Now()
	r, err := c.Run(context.Background(), RunSpec{Dir: t.TempDir(), Prompt: "x", SessionID: "s", Timeout: 500 * time.Millisecond, MaxTurns: 1000}, nil)
	if err != nil || r.Reason != "timeout" || !r.IsError {
		t.Fatalf("%+v %v", r, err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("did not stop promptly")
	}
	assertDead(t, pid)
}

func TestRunMaxTurns(t *testing.T) {
	c, pid := fake(t, "forever")
	r, err := c.Run(context.Background(), RunSpec{Dir: t.TempDir(), Prompt: "x", SessionID: "s", Timeout: 10 * time.Second, MaxTurns: 3}, nil)
	if err != nil || r.Reason != "max_turns" || !r.IsError || r.Turns != 4 {
		t.Fatalf("%+v %v", r, err)
	}
	assertDead(t, pid)
}

func TestRunCancel(t *testing.T) {
	c, pid := fake(t, "forever")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	r, _ := c.Run(ctx, RunSpec{Dir: t.TempDir(), Prompt: "x", SessionID: "s", Timeout: 10 * time.Second, MaxTurns: 1000}, nil)
	if r.Reason != "cancelled" {
		t.Fatalf("%+v", r)
	}
	assertDead(t, pid)
}

func TestRunEnvironmentBackstop(t *testing.T) {
	c, _ := fake(t, "env")
	t.Setenv("TELEGRAM_BOT_TOKEN", "secret")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("GH_TOKEN", "ghp_x")
	r, err := c.Run(context.Background(), RunSpec{Dir: t.TempDir(), Prompt: "x", SessionID: "s", Timeout: 5 * time.Second, MaxTurns: 10}, nil)
	if err != nil || r.Text != "[|||remote.origin.pushurl=disabled://devagent-agent-may-not-push]" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestRunReportsPID(t *testing.T) {
	c, pidFile := fake(t, "ok")
	var got int
	_, err := c.Run(context.Background(), RunSpec{Dir: t.TempDir(), Prompt: "x", SessionID: "s", Timeout: 5 * time.Second, MaxTurns: 10,
		OnStart: func(pid int) { got = pid }}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(pidFile)
	if want, _ := strconv.Atoi(strings.TrimSpace(string(b))); got == 0 || got != want {
		t.Fatalf("OnStart pid %d, process %d", got, want)
	}
}
