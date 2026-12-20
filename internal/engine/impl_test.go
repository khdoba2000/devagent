package engine

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gitlab.com/barbertop/devagent/internal/task"
)

func (h *harness) seed(t *testing.T, x task.Task) task.Task {
	t.Helper()
	if x.SessionID == "" {
		x.SessionID = "sess-seed"
	}
	if x.Branch == "" {
		x.Branch = "agent/T1-x"
	}
	if x.Title == "" {
		x.Title = "Bonus"
	}
	if err := h.st.Create(&x); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(h.ws.TaskDir(x.ID), 0o755)
	os.WriteFile(filepath.Join(h.ws.TaskDir(x.ID), "prd.md"), []byte("# PRD body"), 0o644)
	os.WriteFile(filepath.Join(h.ws.TaskDir(x.ID), "spec.md"), []byte("# Spec body"), 0o644)
	return x
}

func atSpec(h *harness, t *testing.T) task.Task {
	return h.seed(t, task.Task{ThreadID: 7, Phase: task.AwaitSpec, AffectedRepos: []string{"backend", "mobile"}})
}

func TestImplementToReview(t *testing.T) {
	h := newHarness(t, step{text: "Implemented."})
	atSpec(h, t)
	h.e.OnMessage(ctx, 7, "approve")
	h.e.Wait()
	if h.ws.has("setup backend") != 1 || h.ws.has("setup mobile") != 1 || h.ws.has("setup web") != 0 {
		t.Fatalf("setup %v", h.ws.calls)
	}
	spec := h.c.all()[0]
	if !spec.Resume || !strings.Contains(spec.Prompt, "spec.md") || !slices.Contains(spec.Perms.Disallowed, "Bash(git push:*)") {
		t.Fatalf("implement run %+v", spec)
	}
	if h.ws.has("check backend,mobile") != 1 || h.ws.has("commit backend") != 1 || h.ws.has("commit mobile") != 1 {
		t.Fatalf("calls %v", h.ws.calls)
	}
	if !reflect.DeepEqual(h.p.pushed, []string{"backend", "mobile"}) || !reflect.DeepEqual(h.p.opened, []string{"backend", "mobile"}) {
		t.Fatalf("pushed %v opened %v", h.p.pushed, h.p.opened)
	}
	got := h.task(t, 7)
	if got.Phase != task.Review || got.PRURLs["backend"] != "https://example/backend/1" || got.PRURLs["mobile"] != "https://example/mobile/1" {
		t.Fatalf("%+v", got)
	}
	if !h.n.said(7, "https://example/backend/1") || !h.n.said(7, "https://example/mobile/1") {
		t.Fatal("links not posted")
	}
}

func TestNoChangesFailsWithoutPublishing(t *testing.T) {
	h := newHarness(t, step{text: "Implemented."})
	h.ws.unchanged = map[string]bool{"backend": true, "mobile": true}
	atSpec(h, t)
	h.e.OnMessage(ctx, 7, "approve")
	h.e.Wait()
	if len(h.p.pushed) != 0 || len(h.p.opened) != 0 {
		t.Fatalf("pushed %v opened %v", h.p.pushed, h.p.opened)
	}
	got := h.task(t, 7)
	if got.Phase != task.Failed || got.FailedFrom != task.Implementing {
		t.Fatalf("retry must re-implement, not re-push: %+v", got)
	}
	if !h.n.said(7, "no changes") {
		t.Fatal("owner not told why")
	}
}

func TestUnchangedRepoGetsNoPR(t *testing.T) {
	h := newHarness(t, step{text: "Implemented."})
	h.ws.unchanged = map[string]bool{"mobile": true}
	atSpec(h, t)
	h.e.OnMessage(ctx, 7, "approve")
	h.e.Wait()
	if !reflect.DeepEqual(h.p.pushed, []string{"backend"}) || !reflect.DeepEqual(h.p.opened, []string{"backend"}) {
		t.Fatalf("pushed %v opened %v", h.p.pushed, h.p.opened)
	}
	got := h.task(t, 7)
	if got.Phase != task.Review || got.PRURLs["mobile"] != "" {
		t.Fatalf("%+v", got)
	}
	if !h.n.said(7, "mobile") {
		t.Fatal("owner not told mobile was skipped")
	}
}

func TestChecksFailThenFixed(t *testing.T) {
	h := newHarness(t, step{text: "Implemented."}, step{text: "Fixed lint."})
	h.ws.checks = []bool{false, true}
	atSpec(h, t)
	h.e.OnMessage(ctx, 7, "approve")
	h.e.Wait()
	specs := h.c.all()
	if len(specs) != 2 || !strings.Contains(specs[1].Prompt, "LINT-ERROR-42") {
		t.Fatalf("fix run missing report: %d", len(specs))
	}
	if h.ws.has("setup") != 2 {
		t.Fatal("fix runs must not re-run setup")
	}
	got := h.task(t, 7)
	if got.Phase != task.Review || got.FixAttempts != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestChecksFailThreeTimes(t *testing.T) {
	h := newHarness(t)
	h.ws.checks = []bool{false, false, false, false}
	atSpec(h, t)
	h.e.OnMessage(ctx, 7, "approve")
	h.e.Wait()
	if n := len(h.c.all()); n != 4 { // implement + 3 fixes
		t.Fatalf("runs %d", n)
	}
	got := h.task(t, 7)
	if got.Phase != task.Failed || got.FailedFrom != task.Checking {
		t.Fatalf("%+v", got)
	}
	if !h.n.said(7, "LINT-ERROR-42") {
		t.Fatal("report not sent")
	}
	if len(h.p.pushed) != 0 {
		t.Fatal("pushed failing code")
	}
}

func inReview(h *harness, t *testing.T) task.Task {
	return h.seed(t, task.Task{ThreadID: 7, Phase: task.Review, AffectedRepos: []string{"backend"},
		PRURLs: map[string]string{"backend": "https://example/backend/1"}})
}

func TestSmallRevisionPushesWithoutGate(t *testing.T) {
	h := newHarness(t, step{text: "Renamed the field."})
	inReview(h, t)
	h.e.OnMessage(ctx, 7, "rename field to bonus_amount")
	h.e.Wait()
	spec := h.c.all()[0]
	if !strings.Contains(spec.Prompt, "rename field to bonus_amount") {
		t.Fatal("message not in prompt")
	}
	for _, a := range spec.Perms.Allowed {
		if strings.Contains(a, "/web/") || strings.Contains(a, "/mobile/") {
			t.Fatalf("revision may edit %s", a)
		}
	}
	if !reflect.DeepEqual(h.p.pushed, []string{"backend"}) || len(h.p.opened) != 0 {
		t.Fatalf("pushed %v opened %v", h.p.pushed, h.p.opened)
	}
	if got := h.task(t, 7); got.Phase != task.Review {
		t.Fatalf("phase %s", got.Phase)
	}
}

func TestRevisionNewRepoNeedsApproval(t *testing.T) {
	h := newHarness(t,
		step{text: "Needs web too." + mark(`{"addendum": "spec-addendum-1.md", "affected_repos": ["backend", "web"]}`),
			write: map[string]string{"spec-addendum-1.md": "# Addendum"}},
		step{text: "Implemented addendum."},
	)
	inReview(h, t)
	h.e.OnMessage(ctx, 7, "also show it on the website")
	h.e.Wait()
	got := h.task(t, 7)
	if got.Phase != task.AwaitAddendum || !reflect.DeepEqual(got.AffectedRepos, []string{"backend"}) ||
		!reflect.DeepEqual(got.PendingRepos, []string{"backend", "web"}) || got.AddendumN != 1 {
		t.Fatalf("%+v", got)
	}
	if !slices.Contains(h.n.files, "spec-addendum-1.md") || len(h.p.pushed) != 0 {
		t.Fatal("addendum not posted, or pushed before approval")
	}
	h.e.OnMessage(ctx, 7, "approve")
	h.e.Wait()
	got = h.task(t, 7)
	if !reflect.DeepEqual(got.AffectedRepos, []string{"backend", "web"}) || got.Phase != task.Review {
		t.Fatalf("%+v", got)
	}
	impl := h.c.all()[1]
	if !strings.Contains(impl.Prompt, "spec-addendum-1.md") || !slices.ContainsFunc(impl.Perms.Allowed, func(a string) bool { return strings.Contains(a, "/web/**") }) {
		t.Fatalf("implement after addendum %+v", impl)
	}
	if !reflect.DeepEqual(h.p.opened, []string{"web"}) {
		t.Fatalf("only web should get a new PR: %v", h.p.opened)
	}
}

func TestRevisionAPIChangeNeedsApproval(t *testing.T) {
	h := newHarness(t, step{text: "API change." + mark(`{"addendum": "spec-addendum-1.md", "affected_repos": ["backend"], "api_change": true}`),
		write: map[string]string{"spec-addendum-1.md": "# Addendum"}})
	inReview(h, t)
	h.e.OnMessage(ctx, 7, "return the amount in tiyin")
	h.e.Wait()
	if got := h.task(t, 7); got.Phase != task.AwaitAddendum {
		t.Fatalf("phase %s", got.Phase)
	}
}
