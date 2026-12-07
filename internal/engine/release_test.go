package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/barbertop/devagent/internal/release"
	"gitlab.com/barbertop/devagent/internal/store"
	"gitlab.com/barbertop/devagent/internal/task"
)

const mergeSHA = "0123456789abcdef0123456789abcdef01234567"

func notesReply(uz string) string {
	return "Notes:\n" + fence + "release-notes\n" + fmt.Sprintf(`{"uz":%q,"ru":"Новые бонусы","en":"New bonuses"}`, uz) + "\n" + fence
}

func active(t *testing.T, h *harness) release.Release {
	t.Helper()
	r, err := h.st.ActiveRelease()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// seedRelease stores a release in status st and returns it.
func seedRelease(t *testing.T, h *harness, r release.Release) release.Release {
	t.Helper()
	if r.ThreadID == 0 {
		r.ThreadID = 7
	}
	if err := h.st.CreateRelease(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReleaseOfferedWhenMobileMerged(t *testing.T) {
	h := newHarness(t)
	h.seed(t, task.Task{ThreadID: 7, Phase: task.Review, AffectedRepos: []string{"backend", "mobile"},
		PRURLs: map[string]string{"backend": "https://example/backend/1", "mobile": "https://example/mobile/1"}})
	h.seed(t, task.Task{ThreadID: 8, Phase: task.Review, AffectedRepos: []string{"mobile"},
		PRURLs: map[string]string{"mobile": "https://example/mobile/2"}})
	h.seed(t, task.Task{ThreadID: 9, Phase: task.Review, AffectedRepos: []string{"web"},
		PRURLs: map[string]string{"web": "https://example/web/3"}})
	for _, u := range []string{"https://example/backend/1", "https://example/mobile/1", "https://example/mobile/2", "https://example/web/3"} {
		h.p.closed[u] = true
	}
	h.rel.pr["https://example/mobile/1"] = "MERGED"
	h.rel.pr["https://example/mobile/2"] = "CLOSED" // closed without merging: no offer
	if err := h.e.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	for _, th := range []int{7, 8, 9} {
		if got := h.task(t, th); got.Phase != task.Done {
			t.Fatalf("T%d phase %s", th, got.Phase)
		}
	}
	want := sent{7, MsgReleaseOffer + "|" + MsgReleaseLabel + "|" + ReleaseData}
	if h.n.nButtons() != 1 || h.n.buttons[0] != want {
		t.Fatalf("buttons %v", h.n.buttons)
	}
	if h.rel.has("prepare") != 0 {
		t.Fatal("released without being asked")
	}
}

func TestReleaseNotOfferedWhenOff(t *testing.T) {
	for name, off := range map[string]func(*harness){
		"no releaser":  func(h *harness) { h.e.d.Release = nil },
		"no workflows": func(h *harness) { h.e.d.Cfg.Repos[2].ReleaseWorkflows = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			off(h)
			h.seed(t, task.Task{ThreadID: 7, Phase: task.Review, AffectedRepos: []string{"mobile"},
				PRURLs: map[string]string{"mobile": "https://example/mobile/1"}})
			h.p.closed["https://example/mobile/1"] = true
			h.rel.pr["https://example/mobile/1"] = "MERGED"
			h.e.PollOnce(ctx)
			h.e.Wait()
			if h.n.nButtons() != 0 {
				t.Fatalf("buttons %v", h.n.buttons)
			}
			h.e.Release(ctx, 7)
			h.e.Wait()
			if !h.n.said(7, MsgReleaseOff) || h.rel.has("prepare") != 0 {
				t.Fatalf("sends %v calls %v", h.n.sends, h.rel.calls)
			}
		})
	}
}

func TestReleaseOpensBumpPR(t *testing.T) {
	h := newHarness(t, step{text: notesReply("Yangi bonuslar")})
	h.seed(t, task.Task{ThreadID: 7, Phase: task.Done, Title: "Bonus", AffectedRepos: []string{"mobile"}})
	if err := h.e.Release(ctx, 7); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	r := active(t, h)
	if r.Status != release.PROpen || r.PRURL != "https://example/mobile/1" || r.Version != "1.7.9+73" ||
		r.Branch != "release/v1.7.9+73" || r.TaskID != 1 || r.ThreadID != 7 {
		t.Fatalf("%+v", r)
	}
	if h.rel.has("bump 1.7.9+73") != 1 || h.rel.notes != (release.Notes{UZ: "Yangi bonuslar", RU: "Новые бонусы", EN: "New bonuses"}) {
		t.Fatalf("calls %v notes %+v", h.rel.calls, h.rel.notes)
	}
	if !slices.Equal(h.p.pushed, []string{"mobile"}) || !slices.Equal(h.p.opened, []string{"mobile"}) {
		t.Fatalf("pushed %v opened %v", h.p.pushed, h.p.opened)
	}
	if h.rel.has("remove R1 release/v1.7.9+73") != 1 {
		t.Fatalf("worktree not removed: %v", h.rel.calls)
	}
	specs := h.c.all()
	if len(specs) != 1 {
		t.Fatalf("runs %d", len(specs))
	}
	dir := filepath.Join(h.e.d.Cfg.DataDir, "releases", "R1")
	s := specs[0]
	if s.Dir != dir || s.Resume || !strings.Contains(s.Prompt, dir+"/changes.md") || !strings.Contains(s.Prompt, `T1 "Bonus"`) {
		t.Fatalf("spec %+v", s)
	}
	for _, d := range []string{"Bash", "Edit", "Write"} {
		if !slices.Contains(s.Perms.Disallowed, d) {
			t.Fatalf("notes run may use %s: %+v", d, s.Perms)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "changes.md")); !strings.Contains(string(b), "Add bonus screen") {
		t.Fatalf("changes.md %q", b)
	}
	if !h.n.said(7, "Release PR for v1.7.9+73: https://example/mobile/1") || !h.n.said(7, "Yangi bonuslar") {
		t.Fatalf("sends %v", h.n.sends)
	}
	// One release at a time, wherever it is asked for.
	h.e.Release(ctx, 0)
	h.e.Wait()
	if !h.n.said(0, MsgReleaseBusy) || !h.n.said(0, "https://example/mobile/1") || h.rel.has("prepare") != 1 {
		t.Fatalf("sends %v calls %v", h.n.sends, h.rel.calls)
	}
	// Status in General lists it.
	if st, _ := h.e.Status(ctx, 0); !strings.Contains(st, "Store release v1.7.9+73: waiting for its PR") {
		t.Fatalf("status %q", st)
	}
}

func TestReleaseFromGeneralHasNoTask(t *testing.T) {
	h := newHarness(t, step{text: notesReply("Xatolar tuzatildi")})
	h.e.Release(ctx, 0)
	h.e.Wait()
	r := active(t, h)
	if r.TaskID != 0 || r.ThreadID != 0 || r.Status != release.PROpen {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(h.c.all()[0].Prompt, "after task") {
		t.Fatal("prompt names a task")
	}
}

func TestReleaseNotesRetriedOnce(t *testing.T) {
	h := newHarness(t, step{text: "Sure! Here are some notes."}, step{text: notesReply("Yangi")})
	h.e.Release(ctx, 0)
	h.e.Wait()
	specs := h.c.all()
	if len(specs) != 2 || !specs[1].Resume || specs[1].SessionID != specs[0].SessionID || !strings.Contains(specs[1].Prompt, "release-notes") {
		t.Fatalf("specs %+v", specs)
	}
	if r := active(t, h); r.Status != release.PROpen {
		t.Fatalf("%+v", r)
	}
}

func TestReleaseFailsOnBadNotes(t *testing.T) {
	long := strings.Repeat("a", release.MaxPlayNotes+1)
	h := newHarness(t, step{text: notesReply(long)}, step{text: notesReply(long)}, step{text: notesReply("ok")})
	h.e.Release(ctx, 7)
	h.e.Wait()
	if _, err := h.st.ActiveRelease(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still active: %v", err)
	}
	if !h.n.said(7, "Release failed: drafting release notes") || h.rel.has("remove R1") != 1 || len(h.p.opened) != 0 {
		t.Fatalf("sends %v calls %v opened %v", h.n.sends, h.rel.calls, h.p.opened)
	}
	// A failed release doesn't block the next one.
	h.e.Release(ctx, 7)
	h.e.Wait()
	if r := active(t, h); r.ID != 2 || r.Status != release.PROpen {
		t.Fatalf("%+v", r)
	}
}

func TestReleasePrepareFails(t *testing.T) {
	h := newHarness(t)
	h.rel.prepareErr = errors.New("pubspec.yaml: version \"x\" is bad")
	h.e.Release(ctx, 7)
	h.e.Wait()
	if !h.n.said(7, "Release failed: preparing the version bump: pubspec.yaml") || len(h.c.all()) != 0 {
		t.Fatalf("sends %v", h.n.sends)
	}
}

func TestReleasePRClosedCancels(t *testing.T) {
	h := newHarness(t)
	seedRelease(t, h, release.Release{Status: release.PROpen, Version: "1.7.9+73", PRURL: "https://gh/pr/5"})
	h.e.PollRelease(ctx) // still open: nothing happens
	if r := active(t, h); r.Status != release.PROpen {
		t.Fatalf("%+v", r)
	}
	h.rel.pr["https://gh/pr/5"] = "CLOSED"
	if err := h.e.PollRelease(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.ActiveRelease(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still active: %v", err)
	}
	if h.rel.has("tag") != 0 || !h.n.said(7, "closed without merging; nothing was tagged") {
		t.Fatalf("calls %v sends %v", h.rel.calls, h.n.sends)
	}
}

func TestReleaseMergedTagsVersionAtMerge(t *testing.T) {
	h := newHarness(t)
	seedRelease(t, h, release.Release{Status: release.PROpen, Version: "1.7.9+73", PRURL: "https://gh/pr/5"})
	h.rel.pr["https://gh/pr/5"] = "MERGED"
	h.rel.mergeSHA = mergeSHA
	h.rel.version = "1.8.0+80" // the owner edited the version in the PR
	if err := h.e.PollRelease(ctx); err != nil {
		t.Fatal(err)
	}
	if h.rel.has("version-at "+mergeSHA) != 1 || h.rel.has("tag v1.8.0+80 "+mergeSHA) != 1 {
		t.Fatalf("calls %v", h.rel.calls)
	}
	r := active(t, h)
	if r.Status != release.Building || r.Tag != "v1.8.0+80" || r.Version != "1.8.0+80" || r.TaggedAt.IsZero() {
		t.Fatalf("%+v", r)
	}
	if !h.n.said(7, "Tagged v1.8.0+80 on main") {
		t.Fatalf("sends %v", h.n.sends)
	}
	// Polling again does not tag twice.
	h.e.PollRelease(ctx)
	if h.rel.has("tag ") != 1 {
		t.Fatalf("calls %v", h.rel.calls)
	}
}

func TestReleaseTagExistsFails(t *testing.T) {
	h := newHarness(t)
	seedRelease(t, h, release.Release{Status: release.PROpen, Version: "1.7.9+73", PRURL: "https://gh/pr/5"})
	h.rel.pr["https://gh/pr/5"] = "MERGED"
	h.rel.mergeSHA, h.rel.version = mergeSHA, "1.7.9+73"
	h.rel.tagErr = fmt.Errorf("v1.7.9+73: %w", release.ErrTagExists)
	h.e.PollRelease(ctx)
	if _, err := h.st.ActiveRelease(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still active: %v", err)
	}
	if !h.n.said(7, "tagging v1.7.9+73 failed") || !h.n.said(7, "Bump the build number") {
		t.Fatalf("sends %v", h.n.sends)
	}
}

func building(t *testing.T, h *harness, taggedAgo time.Duration) {
	t.Helper()
	seedRelease(t, h, release.Release{Status: release.Building, Version: "1.7.9+73", Tag: "v1.7.9+73",
		TaggedAt: time.Now().Add(-taggedAgo)})
}

func TestReleaseRunsReported(t *testing.T) {
	h := newHarness(t)
	building(t, h, time.Minute)
	h.e.PollRelease(ctx) // nothing started yet, too early to complain
	if len(h.n.sends) != 0 {
		t.Fatalf("sends %v", h.n.sends)
	}
	h.rel.runs["ios-release.yml"] = release.Run{ID: 5, URL: "https://gh/run/5", Status: "in_progress"}
	h.rel.runs["android-release.yml"] = release.Run{ID: 6, URL: "https://gh/run/6", Status: "queued"}
	h.e.PollRelease(ctx)
	if !h.n.said(7, "App Store release started: https://gh/run/5") || !h.n.said(7, "Play Market release started: https://gh/run/6") {
		t.Fatalf("sends %v", h.n.sends)
	}
	h.rel.status[5] = release.Run{ID: 5, URL: "https://gh/run/5", Status: "completed", Conclusion: "success"}
	h.rel.status[6] = release.Run{ID: 6, URL: "https://gh/run/6", Status: "in_progress"}
	h.e.PollRelease(ctx)
	if !h.n.said(7, "✅ App Store: uploaded and submitted for review") || active(t, h).Status != release.Building {
		t.Fatalf("sends %v", h.n.sends)
	}
	n := len(h.n.sends)
	h.e.PollRelease(ctx) // nothing new: nothing said
	if len(h.n.sends) != n {
		t.Fatalf("repeated: %v", h.n.sends[n:])
	}
	h.rel.status[6] = release.Run{ID: 6, URL: "https://gh/run/6", Status: "completed", Conclusion: "failure"}
	h.e.PollRelease(ctx)
	if !h.n.said(7, "❌ Play Market release failed (failure). Log: https://gh/run/6") || !h.n.said(7, "Release v1.7.9+73 finished.") {
		t.Fatalf("sends %v", h.n.sends)
	}
	if _, err := h.st.ActiveRelease(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still active: %v", err)
	}
	if got := strings.Count(fmt.Sprint(h.n.sends), "App Store: uploaded"); got != 1 {
		t.Fatalf("App Store outcome said %d times", got)
	}
}

func TestReleaseRunsFinishedBeforeFirstLook(t *testing.T) {
	h := newHarness(t)
	building(t, h, time.Minute)
	h.rel.runs["ios-release.yml"] = release.Run{ID: 5, URL: "u5", Status: "completed", Conclusion: "success"}
	h.rel.runs["android-release.yml"] = release.Run{ID: 6, URL: "u6", Status: "completed", Conclusion: "success"}
	h.e.PollRelease(ctx)
	if h.n.said(7, "release started") || !h.n.said(7, "✅ Play Market: published to production.") || !h.n.said(7, "finished") {
		t.Fatalf("sends %v", h.n.sends)
	}
}

func TestReleaseMissingRunReportedOnce(t *testing.T) {
	h := newHarness(t)
	building(t, h, 10*time.Minute)
	h.rel.runs["ios-release.yml"] = release.Run{ID: 5, URL: "u5", Status: "in_progress"}
	h.e.PollRelease(ctx)
	h.e.PollRelease(ctx)
	got := strings.Count(fmt.Sprint(h.n.sends), "no android-release.yml run has started for v1.7.9+73")
	if got != 1 {
		t.Fatalf("said %d times: %v", got, h.n.sends)
	}
	if active(t, h).Status != release.Building {
		t.Fatal("gave up too early")
	}
}

func TestReleaseWatchTimesOut(t *testing.T) {
	h := newHarness(t)
	building(t, h, 2*time.Hour) // ReleaseWatch is 1h in the harness
	h.rel.runs["ios-release.yml"] = release.Run{ID: 5, URL: "https://gh/run/5", Status: "in_progress"}
	h.rel.status[5] = release.Run{ID: 5, URL: "https://gh/run/5", Status: "in_progress"}
	h.e.PollRelease(ctx)
	if _, err := h.st.ActiveRelease(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still active: %v", err)
	}
	if !h.n.said(7, "Stopped watching release v1.7.9+73") || !h.n.said(7, "https://gh/run/5") {
		t.Fatalf("sends %v", h.n.sends)
	}
}

func TestResumeFailsInterruptedDraft(t *testing.T) {
	h := newHarness(t)
	seedRelease(t, h, release.Release{Status: release.Drafting, Version: "1.7.9+73", Branch: "release/v1.7.9+73"})
	if err := h.e.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	h.e.Wait()
	if _, err := h.st.ActiveRelease(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still active: %v", err)
	}
	if !h.n.said(7, "interrupted by a restart") || h.rel.has("remove R1 release/v1.7.9+73") != 1 {
		t.Fatalf("sends %v calls %v", h.n.sends, h.rel.calls)
	}
}

func TestResumeKeepsOpenRelease(t *testing.T) {
	h := newHarness(t)
	seedRelease(t, h, release.Release{Status: release.PROpen, Version: "1.7.9+73", PRURL: "https://gh/pr/5"})
	h.e.Resume(ctx)
	h.e.Wait()
	if r := active(t, h); r.Status != release.PROpen {
		t.Fatalf("%+v", r)
	}
	if !h.n.said(0, "Store release v1.7.9+73: waiting for its PR to be merged https://gh/pr/5") {
		t.Fatalf("sends %v", h.n.sends)
	}
}

func TestReleaseWatcherPolls(t *testing.T) {
	h := newHarness(t)
	h.e.d.Cfg.Limits.ReleasePoll = 5 * time.Millisecond
	seedRelease(t, h, release.Release{Status: release.PROpen, Version: "1.7.9+73", PRURL: "https://gh/pr/5"})
	h.rel.mu.Lock()
	h.rel.pr["https://gh/pr/5"] = "CLOSED"
	h.rel.mu.Unlock()
	h.e.Resume(ctx)
	h.e.Wait() // the watcher stops once no release is active
	if _, err := h.st.ActiveRelease(); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still active: %v", err)
	}
}
