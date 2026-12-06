package apk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.com/barbertop/devagent/internal/config"
)

// fakeGH answers gh commands with a scripted function and records them.
type fakeGH struct {
	mu    sync.Mutex
	calls []string
	reply func(args []string) (string, error)
}

func (f *fakeGH) Run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, dir+": "+name+" "+strings.Join(args, " "))
	f.mu.Unlock()
	out, err := f.reply(args)
	return []byte(out), err
}

var ctx = context.Background()

var mobile = config.Repo{Key: "mobile", Path: "/src/mobile", APKWorkflow: "android-apk.yml"}

func builder(f *fakeGH) *Builder {
	b := New(f)
	b.FindEvery, b.FindFor, b.WaitEvery = time.Millisecond, 50*time.Millisecond, time.Millisecond
	b.NewID = func() string { return "req42" }
	return b
}

func TestStartFindsItsRun(t *testing.T) {
	lists := 0
	f := &fakeGH{reply: func(a []string) (string, error) {
		if a[0] == "run" && a[1] == "list" {
			lists++
			if lists == 1 { // not registered yet
				return `[{"databaseId":1,"displayTitle":"Test APK other","url":"u1"}]`, nil
			}
			return `[{"databaseId":1,"displayTitle":"Test APK other","url":"u1"},{"databaseId":7,"displayTitle":"Test APK req42","url":"https://gh/run/7"}]`, nil
		}
		return "", nil
	}}
	r, err := builder(f).Start(ctx, mobile, "agent/T3-apk")
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != 7 || r.URL != "https://gh/run/7" {
		t.Fatalf("run %+v", r)
	}
	want := "/src/mobile: gh workflow run android-apk.yml --ref agent/T3-apk -f request_id=req42"
	if f.calls[0] != want {
		t.Fatalf("dispatch %q", f.calls[0])
	}
	if !strings.Contains(f.calls[1], "--branch agent/T3-apk") || !strings.Contains(f.calls[1], "--event workflow_dispatch") {
		t.Fatalf("list %q", f.calls[1])
	}
}

func TestStartTimesOut(t *testing.T) {
	f := &fakeGH{reply: func(a []string) (string, error) {
		if a[1] == "list" {
			return `[]`, nil
		}
		return "", nil
	}}
	if _, err := builder(f).Start(ctx, mobile, "b"); err == nil || !strings.Contains(err.Error(), "did not appear") {
		t.Fatalf("err %v", err)
	}
}

func TestStartDispatchError(t *testing.T) {
	f := &fakeGH{reply: func(a []string) (string, error) {
		return "could not find any workflows named android-apk.yml", errors.New("exit status 1")
	}}
	_, err := builder(f).Start(ctx, mobile, "b")
	if err == nil || !strings.Contains(err.Error(), "could not find any workflows") {
		t.Fatalf("err %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestStartWithoutWorkflow(t *testing.T) {
	f := &fakeGH{reply: func([]string) (string, error) { return "", nil }}
	if _, err := builder(f).Start(ctx, config.Repo{Key: "mobile"}, "b"); err == nil || len(f.calls) != 0 {
		t.Fatalf("err %v calls %v", err, f.calls)
	}
}

func TestWait(t *testing.T) {
	for _, c := range []struct {
		conclusion string
		ok         bool
	}{{"success", true}, {"failure", false}, {"cancelled", false}} {
		views := 0
		f := &fakeGH{reply: func(a []string) (string, error) {
			views++
			if views < 3 {
				return `{"status":"in_progress","conclusion":""}`, nil
			}
			return `{"status":"completed","conclusion":"` + c.conclusion + `"}`, nil
		}}
		err := builder(f).Wait(ctx, mobile, Run{ID: 7})
		if (err == nil) != c.ok {
			t.Fatalf("%s: err %v", c.conclusion, err)
		}
		if !c.ok && !strings.Contains(err.Error(), c.conclusion) {
			t.Fatalf("%s: err %v", c.conclusion, err)
		}
		if views != 3 || f.calls[0] != "/src/mobile: gh run view 7 --json status,conclusion" {
			t.Fatalf("views %d %v", views, f.calls)
		}
	}
}

func TestWaitStopsOnCancel(t *testing.T) {
	f := &fakeGH{reply: func([]string) (string, error) { return `{"status":"queued"}`, nil }}
	b := builder(f)
	b.WaitEvery = time.Hour
	c, cancel := context.WithCancel(ctx)
	cancel()
	if err := b.Wait(c, mobile, Run{ID: 7}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

func TestDownload(t *testing.T) {
	for _, c := range []struct {
		files []string
		ok    bool
	}{{[]string{"topmaster-1.7.8+72-arm64.apk"}, true}, {nil, false}, {[]string{"a.apk", "b.apk"}, false}} {
		dir := t.TempDir()
		f := &fakeGH{reply: func(a []string) (string, error) {
			for _, n := range c.files {
				os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644)
			}
			return "", nil
		}}
		p, err := builder(f).Download(ctx, mobile, Run{ID: 7}, dir)
		if (err == nil) != c.ok {
			t.Fatalf("%v: err %v", c.files, err)
		}
		if c.ok && filepath.Base(p) != c.files[0] {
			t.Fatalf("path %s", p)
		}
		if f.calls[0] != "/src/mobile: gh run download 7 --name apk --dir "+dir {
			t.Fatalf("call %q", f.calls[0])
		}
	}
}

func TestVersionFromName(t *testing.T) {
	for in, want := range map[string]string{
		"topmaster-1.7.8+72-arm64.apk":       "1.7.8+72",
		"/tmp/x/topmaster-2.0.0+1-arm64.apk": "2.0.0+1",
		"app-release.apk":                    "",
	} {
		if got := VersionFromName(in); got != want {
			t.Fatalf("%s: %q want %q", in, got, want)
		}
	}
}
