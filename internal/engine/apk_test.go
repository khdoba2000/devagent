package engine

import (
	"errors"
	"strings"
	"testing"

	"gitlab.com/barbertop/devagent/internal/task"
)

// reachReview pushes a seeded task and waits until it is in review.
func reachReview(t *testing.T, h *harness, repos ...string) task.Task {
	t.Helper()
	h.seed(t, task.Task{ThreadID: 7, Phase: task.Pushing, AffectedRepos: repos})
	if err := h.e.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	got := h.task(t, 7)
	if got.Phase != task.Review {
		t.Fatalf("phase %s", got.Phase)
	}
	return got
}

func TestAPKOfferedAtReviewForMobile(t *testing.T) {
	h := newHarness(t)
	reachReview(t, h, "backend", "mobile")
	if h.n.nButtons() != 1 || h.n.buttons[0] != (sent{7, MsgAPKOffer + "|" + MsgAPKLabel + "|" + APKButtonData}) {
		t.Fatalf("buttons %v", h.n.buttons)
	}
	if h.apk.nStarts() != 0 {
		t.Fatal("built without being asked")
	}
}

func TestAPKNotOfferedWithoutMobile(t *testing.T) {
	h := newHarness(t)
	reachReview(t, h, "backend", "web")
	if h.n.nButtons() != 0 {
		t.Fatalf("buttons %v", h.n.buttons)
	}
}

func TestAPKNotOfferedWhenOff(t *testing.T) {
	h := newHarness(t)
	h.e.d.APK = nil
	reachReview(t, h, "mobile")
	if h.n.nButtons() != 0 {
		t.Fatalf("buttons %v", h.n.buttons)
	}
	h.e.BuildAPK(ctx, 7)
	h.e.Wait()
	if !h.n.said(7, MsgAPKNotNow) {
		t.Fatalf("sends %v", h.n.sends)
	}
}

func TestBuildAPKPostsFile(t *testing.T) {
	h := newHarness(t)
	tk := reachReview(t, h, "mobile")
	if err := h.e.BuildAPK(ctx, 7); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	if len(h.apk.starts) != 1 || h.apk.starts[0] != "mobile "+tk.Branch {
		t.Fatalf("starts %v", h.apk.starts)
	}
	if !h.n.said(7, "Building a test APK of "+tk.Branch) || !h.n.said(7, "https://gh/run/7") {
		t.Fatalf("sends %v", h.n.sends)
	}
	want := "T1 · " + tk.Branch + " · v1.7.8+72"
	if len(h.n.files) != 1 || h.n.files[0] != "topmaster-1.7.8+72-arm64.apk" || h.n.captions[0] != want {
		t.Fatalf("files %v captions %v", h.n.files, h.n.captions)
	}
	// The running flag is cleared: a rebuild works.
	h.e.BuildAPK(ctx, 7)
	h.e.Wait()
	if h.apk.nStarts() != 2 {
		t.Fatalf("starts %v", h.apk.starts)
	}
}

func TestBuildAPKOnlyInReview(t *testing.T) {
	h := newHarness(t)
	h.seed(t, task.Task{ThreadID: 7, Phase: task.AwaitSpec, AffectedRepos: []string{"mobile"}})
	h.seed(t, task.Task{ThreadID: 8, Phase: task.Done, AffectedRepos: []string{"mobile"}})
	h.e.BuildAPK(ctx, 7)
	h.e.BuildAPK(ctx, 8)
	h.e.BuildAPK(ctx, 9)
	h.e.Wait()
	if h.apk.nStarts() != 0 {
		t.Fatalf("starts %v", h.apk.starts)
	}
	if !h.n.said(7, MsgAPKNotNow) || !h.n.said(8, MsgClosed) || !h.n.said(9, MsgNoTask) {
		t.Fatalf("sends %v", h.n.sends)
	}
}

func TestBuildAPKOncePerTask(t *testing.T) {
	h := newHarness(t)
	reachReview(t, h, "mobile")
	h.apk.block = make(chan struct{})
	h.e.BuildAPK(ctx, 7)
	h.e.BuildAPK(ctx, 7)
	close(h.apk.block)
	h.e.Wait()
	if h.apk.nStarts() != 1 || !h.n.said(7, MsgAPKRunning) || len(h.n.files) != 1 {
		t.Fatalf("starts %v sends %v files %v", h.apk.starts, h.n.sends, h.n.files)
	}
}

func TestBuildAPKTooBig(t *testing.T) {
	h := newHarness(t)
	reachReview(t, h, "mobile")
	h.apk.size = 51 << 20
	h.e.BuildAPK(ctx, 7)
	h.e.Wait()
	if len(h.n.files) != 0 || !h.n.said(7, "51 MB, over Telegram's 50 MB limit. Download it from: https://gh/run/7") {
		t.Fatalf("files %v sends %v", h.n.files, h.n.sends)
	}
}

func TestBuildAPKFailures(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*fakeAPK)
		want string
	}{
		{"build", func(f *fakeAPK) { f.waitErr = errors.New(`the build finished with "failure"`) }, "APK build failed: the build finished with \"failure\"\nLog: https://gh/run/7"},
		{"start", func(f *fakeAPK) { f.startErr = errors.New("no workflow on this branch") }, "Couldn't start the APK build: no workflow on this branch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			reachReview(t, h, "mobile")
			c.set(h.apk)
			h.e.BuildAPK(ctx, 7)
			h.e.Wait()
			if len(h.n.files) != 0 || !h.n.said(7, c.want) {
				t.Fatalf("files %v sends %v", h.n.files, h.n.sends)
			}
			// A failed build doesn't touch the task.
			if got := h.task(t, 7); got.Phase != task.Review {
				t.Fatalf("phase %s", got.Phase)
			}
		})
	}
}

func TestAPKShutdownSaysNothing(t *testing.T) {
	h := newHarness(t)
	reachReview(t, h, "mobile")
	h.apk.block = make(chan struct{})
	h.e.BuildAPK(ctx, 7)
	h.e.Shutdown()
	for _, s := range h.n.sends {
		if strings.Contains(s.text, "failed") || strings.Contains(s.text, "Couldn't") {
			t.Fatalf("said %q after shutdown", s.text)
		}
	}
}
