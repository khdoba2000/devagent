package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/perms"
	"gitlab.com/barbertop/devagent/internal/prompts"
	"gitlab.com/barbertop/devagent/internal/release"
	"gitlab.com/barbertop/devagent/internal/store"
	"gitlab.com/barbertop/devagent/internal/task"
)

// Releaser prepares, tags and watches mobile store releases (see package release).
type Releaser interface {
	Prepare(ctx context.Context, repo config.Repo, dir string) (release.Draft, error)
	WriteBump(ctx context.Context, wt, next string, n release.Notes) error
	Remove(ctx context.Context, repo config.Repo, dir, branch string) error
	PR(ctx context.Context, repo config.Repo, url string) (state, mergeSHA string, err error)
	VersionAt(ctx context.Context, repo config.Repo, sha string) (string, error)
	Tag(ctx context.Context, repo config.Repo, tag, sha string) error
	FindRun(ctx context.Context, repo config.Repo, workflow, tag string) (release.Run, bool, error)
	RunStatus(ctx context.Context, repo config.Repo, id int64) (release.Run, error)
}

// Owner-facing release texts.
const (
	MsgReleaseOffer = "Release to App Store / Play Market?"
	MsgReleaseLabel = "🚀 Release"
	ReleaseData     = "release"
	MsgReleaseOff   = "Store releases aren't set up (MOBILE_RELEASE_WORKFLOWS is empty)."
	MsgReleaseBusy  = "A release is already in progress:"
	releaseRepoKey  = "mobile"
	// runMissingAfter: a store workflow that hasn't started this long after tagging is reported.
	runMissingAfter = 5 * time.Minute
)

// releaseRepo returns the mobile repo if store releases are configured.
func (e *Engine) releaseRepo() (config.Repo, bool) {
	repo, ok := e.d.Cfg.Repo(releaseRepoKey)
	if !ok || len(repo.ReleaseWorkflows) == 0 || e.d.Release == nil {
		return repo, false
	}
	return repo, true
}

func (e *Engine) releaseDir(id int64) string {
	return filepath.Join(e.d.Cfg.DataDir, "releases", fmt.Sprintf("R%d", id))
}

// mobileMerged reports whether t changed the mobile app and its mobile PR is merged.
func (e *Engine) mobileMerged(ctx context.Context, t task.Task) bool {
	repo, ok := e.releaseRepo()
	if !ok || !contains(t.AffectedRepos, releaseRepoKey) || t.PRURLs[releaseRepoKey] == "" {
		return false
	}
	state, _, err := e.d.Release.PR(ctx, repo, t.PRURLs[releaseRepoKey])
	return err == nil && state == "MERGED"
}

// offerRelease posts the release button in the topic of a task whose mobile PR was merged. Caller holds mu.
func (e *Engine) offerRelease(t task.Task) {
	_, _ = e.d.Notify.SendButton(e.base, t.ThreadID, MsgReleaseOffer, MsgReleaseLabel, ReleaseData)
}

// Release starts a store release: a version bump PR with release notes. The owner asks for it
// with the button offered when a mobile task closes, or with /release (threadID 0: General).
func (e *Engine) Release(ctx context.Context, threadID int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	repo, ok := e.releaseRepo()
	if !ok {
		e.send(threadID, MsgReleaseOff)
		return nil
	}
	cur, err := e.d.Store.ActiveRelease()
	switch {
	case err == nil:
		e.send(threadID, MsgReleaseBusy+" "+releaseLine(cur))
		return nil
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	r := release.Release{ThreadID: threadID, Status: release.Drafting}
	var t task.Task
	if threadID != 0 {
		if t, err = e.d.Store.ByThread(threadID); err == nil {
			r.TaskID = t.ID
		}
	}
	if err := e.d.Store.CreateRelease(&r); err != nil {
		return err
	}
	e.goRelease(r, t, repo)
	return nil
}

// releaseLine describes a release for the owner.
func releaseLine(r release.Release) string {
	s := "release"
	if r.Version != "" {
		s += " v" + r.Version
	}
	switch r.Status {
	case release.Drafting:
		s += ": preparing the version bump"
	case release.PROpen:
		s += ": waiting for its PR to be merged " + r.PRURL
	case release.Building:
		s += ": store builds running"
		for _, k := range sortedRunKeys(r.Runs) {
			if u := r.Runs[k].URL; u != "" {
				s += "\n  " + k + ": " + u
			}
		}
	default:
		s += ": " + r.Status
	}
	return s
}

// goRelease prepares the bump branch, has the agent draft the notes, and opens the bump PR.
func (e *Engine) goRelease(r release.Release, t task.Task, repo config.Repo) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		dir := e.releaseDir(r.ID)
		say := func(text string) {
			if e.base.Err() == nil {
				e.send(r.ThreadID, text)
			}
		}
		branch := ""
		defer func() {
			if e.base.Err() != nil {
				return // shutting down: Resume fails the release and removes the worktree
			}
			cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_ = e.d.Release.Remove(cctx, repo, dir, branch)
		}()
		fail := func(why string) {
			if e.base.Err() != nil {
				return
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			r.Status = release.Failed
			_ = e.d.Store.SaveRelease(r)
			e.send(r.ThreadID, "Release failed: "+why+"\nSend /release to try again.")
		}
		ctx, cancel := context.WithTimeout(e.base, e.d.Cfg.Limits.DocTimeout+15*time.Minute)
		defer cancel()

		d, err := e.d.Release.Prepare(ctx, repo, dir)
		if err != nil {
			fail("preparing the version bump: " + err.Error())
			return
		}
		branch = d.Branch
		e.mu.Lock()
		r.Version, r.Branch = d.Next, d.Branch
		_ = e.d.Store.SaveRelease(r)
		e.mu.Unlock()
		say(fmt.Sprintf("Preparing release v%s (now v%s): drafting release notes…", d.Next, d.Current))

		notes, err := e.draftNotes(ctx, r, t, d, dir)
		if err != nil {
			fail("drafting release notes: " + err.Error())
			return
		}
		if err := e.d.Release.WriteBump(ctx, d.Worktree, d.Next, notes); err != nil {
			fail("committing the version bump: " + err.Error())
			return
		}
		if err := e.d.Pub.Push(ctx, d.Worktree, d.Branch); err != nil {
			fail("pushing " + d.Branch + ": " + err.Error())
			return
		}
		url, err := e.d.Pub.Open(ctx, repo, d.Worktree, d.Branch, "Release v"+d.Next, releasePRBody(d, notes))
		if err != nil {
			fail("opening the release PR: " + err.Error())
			return
		}
		if e.base.Err() != nil {
			return
		}
		e.mu.Lock()
		r.Status, r.PRURL = release.PROpen, url
		_ = e.d.Store.SaveRelease(r)
		e.send(r.ThreadID, fmt.Sprintf("Release PR for v%s: %s\n\nUzbek notes (Play Market):\n%s\n\n"+
			"Merge it to release: I'll tag v%s on %s, which submits iOS for App Store review and publishes Android to Play production (100%%). "+
			"Edit the version or notes in the PR first if needed. Close it to cancel.", d.Next, url, notes.UZ, d.Next, repo.Base))
		e.goReleaseWatch()
		e.mu.Unlock()
	}()
}

// draftNotes has the agent write the release notes from the change list, retrying once on a bad reply.
func (e *Engine) draftNotes(ctx context.Context, r release.Release, t task.Task, d release.Draft, dir string) (release.Notes, error) {
	changes := d.Changes
	if changes == "" {
		changes = "(no commits found)"
	}
	if err := os.WriteFile(filepath.Join(dir, "changes.md"), []byte(changes+"\n"), 0o644); err != nil {
		return release.Notes{}, err
	}
	prompt, err := prompts.Render("release_notes", prompts.Data{TaskID: t.ID, Title: t.Title, TaskDir: dir,
		Current: d.Current, Next: d.Next, LastTag: d.LastTag})
	if err != nil {
		return release.Notes{}, err
	}
	select {
	case e.sem <- struct{}{}:
	case <-ctx.Done():
		return release.Notes{}, ctx.Err()
	}
	defer func() { <-e.sem }()
	spec := claude.RunSpec{Dir: dir, Prompt: prompt, SessionID: e.d.NewID(), Perms: perms.ReleaseNotes(),
		Timeout: e.d.Cfg.Limits.DocTimeout, MaxTurns: 20}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		res, err := e.d.Claude.Run(ctx, spec, nil)
		if err != nil {
			return release.Notes{}, err
		}
		if res.IsError {
			return release.Notes{}, errors.New(firstLine(res.Text, 300))
		}
		n, perr := release.ParseNotes(res.Text)
		if perr == nil {
			return n, nil
		}
		lastErr = perr
		spec.Resume = true
		spec.Prompt = "Your reply was not usable: " + perr.Error() + "\nReply again with only the ```release-notes block."
	}
	return release.Notes{}, lastErr
}

func releasePRBody(d release.Draft, n release.Notes) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Version `%s` → `%s`", d.Current, d.Next)
	if d.LastTag != "" {
		fmt.Fprintf(&b, " (previous release `%s`)", d.LastTag)
	}
	b.WriteString(".\n\n**Merge to release:** devagent tags `v" + d.Next + "` on the merge commit, which submits iOS for App Store review " +
		"(press Release in App Store Connect after approval) and publishes Android to Play production at 100%. " +
		"Edit the version or notes in this PR before merging if needed; the tag uses the version in `pubspec.yaml` at merge. " +
		"Close the PR to cancel.\n\n")
	fmt.Fprintf(&b, "## Play Market (uz)\n\n%s\n\n## App Store (ru)\n\n%s\n\n## App Store (en)\n\n%s\n\n", n.UZ, n.RU, n.EN)
	b.WriteString("🤖 Generated by devagent with [Claude Code](https://claude.com/claude-code)\n")
	return b.String()
}

// goReleaseWatch polls the active release every ReleasePoll until it finishes. One watcher at a time.
// Caller holds mu.
func (e *Engine) goReleaseWatch() {
	every := e.d.Cfg.Limits.ReleasePoll
	if every <= 0 || e.relWatching {
		return
	}
	e.relWatching = true
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-e.base.Done():
				e.mu.Lock()
				e.relWatching = false
				e.mu.Unlock()
				return
			case <-t.C:
			}
			_ = e.PollRelease(e.base)
			e.mu.Lock()
			_, err := e.d.Store.ActiveRelease()
			if err != nil { // none left (or the store failed): stop; PollEvery still covers it
				e.relWatching = false
				e.mu.Unlock()
				return
			}
			e.mu.Unlock()
		}
	}()
}

// PollRelease moves the active release on: tags it when its PR is merged, cancels it when the
// PR is closed, and reports the store workflows' progress.
func (e *Engine) PollRelease(ctx context.Context) error {
	e.relMu.Lock()
	defer e.relMu.Unlock()
	e.mu.Lock()
	r, err := e.d.Store.ActiveRelease()
	e.mu.Unlock()
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.d.Release == nil {
		return nil
	}
	repo, ok := e.d.Cfg.Repo(releaseRepoKey)
	if !ok {
		return nil
	}
	switch r.Status {
	case release.PROpen:
		return e.pollReleasePR(ctx, repo, r)
	case release.Building:
		return e.pollReleaseRuns(ctx, repo, r)
	}
	return nil
}

// saveRelease stores r and, if text is set, tells the owner. Takes mu.
func (e *Engine) saveRelease(r release.Release, text string) {
	if e.base.Err() != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.d.Store.SaveRelease(r); err != nil {
		e.send(r.ThreadID, "Couldn't save the release: "+err.Error())
		return
	}
	if text != "" {
		e.send(r.ThreadID, text)
	}
}

func (e *Engine) pollReleasePR(ctx context.Context, repo config.Repo, r release.Release) error {
	state, sha, err := e.d.Release.PR(ctx, repo, r.PRURL)
	if err != nil {
		return err
	}
	switch state {
	case "CLOSED":
		r.Status = release.Cancelled
		e.saveRelease(r, fmt.Sprintf("Release PR for v%s was closed without merging; nothing was tagged.", r.Version))
		return nil
	case "MERGED":
	default:
		return nil
	}
	v, err := e.d.Release.VersionAt(ctx, repo, sha)
	if err != nil {
		r.Status = release.Failed
		e.saveRelease(r, "Release PR merged, but I couldn't read its version, so nothing was tagged: "+err.Error())
		return nil
	}
	tag := "v" + v
	if err := e.d.Release.Tag(ctx, repo, tag, sha); err != nil {
		r.Status = release.Failed
		msg := "Release PR merged, but tagging " + tag + " failed: " + err.Error()
		if errors.Is(err, release.ErrTagExists) {
			msg += "\nBump the build number and send /release again."
		}
		e.saveRelease(r, msg)
		return nil
	}
	r.Version, r.Tag, r.Status, r.TaggedAt = v, tag, release.Building, time.Now()
	r.Runs = map[string]release.Run{}
	e.saveRelease(r, fmt.Sprintf("Tagged %s on %s: the App Store and Play Market releases are starting. I'll report here when they finish.", tag, repo.Base))
	return nil
}

func (e *Engine) pollReleaseRuns(ctx context.Context, repo config.Repo, r release.Release) error {
	if r.Runs == nil {
		r.Runs = map[string]release.Run{}
	}
	var msgs []string
	var firstErr error
	allDone := true
	for _, wf := range repo.ReleaseWorkflows {
		run := r.Runs[wf]
		if run.ID == 0 {
			found, ok, err := e.d.Release.FindRun(ctx, repo, wf, r.Tag)
			if err != nil {
				firstErr, allDone = errors.Join(firstErr, err), false
				continue
			}
			if !ok {
				allDone = false
				if !run.Missing && time.Since(r.TaggedAt) > runMissingAfter {
					run.Missing = true
					r.Runs[wf] = run
					msgs = append(msgs, fmt.Sprintf("%s: no %s run has started for %s after %s. Check the repo's Actions tab.",
						storeName(wf), wf, r.Tag, runMissingAfter))
				}
				continue
			}
			found.Missing = run.Missing
			run = found
		} else if !run.Completed() {
			st, err := e.d.Release.RunStatus(ctx, repo, run.ID)
			if err != nil {
				firstErr, allDone = errors.Join(firstErr, err), false
				continue
			}
			run.Status, run.Conclusion = st.Status, st.Conclusion
			if st.URL != "" {
				run.URL = st.URL
			}
		}
		if !run.Started && !run.Completed() {
			run.Started = true
			msgs = append(msgs, fmt.Sprintf("%s release started: %s", storeName(wf), run.URL))
		}
		if run.Completed() && !run.Reported {
			run.Started, run.Reported = true, true
			msgs = append(msgs, runOutcome(wf, run))
		}
		if !run.Completed() {
			allDone = false
		}
		r.Runs[wf] = run
	}
	switch {
	case allDone:
		r.Status = release.Done
		msgs = append(msgs, fmt.Sprintf("Release %s finished.", r.Tag))
	case time.Since(r.TaggedAt) > e.releaseWatch():
		r.Status = release.Failed
		var urls []string
		for _, k := range sortedRunKeys(r.Runs) {
			if u := r.Runs[k].URL; u != "" && !r.Runs[k].Completed() {
				urls = append(urls, u)
			}
		}
		m := fmt.Sprintf("Stopped watching release %s after %s; some store builds haven't finished.", r.Tag, e.releaseWatch())
		if len(urls) > 0 {
			m += " Check: " + strings.Join(urls, " ")
		}
		msgs = append(msgs, m)
	}
	e.saveRelease(r, strings.Join(msgs, "\n\n"))
	return firstErr
}

func (e *Engine) releaseWatch() time.Duration {
	if d := e.d.Cfg.Limits.ReleaseWatch; d > 0 {
		return d
	}
	return 2 * time.Hour
}

// storeName names the store a workflow file releases to.
func storeName(wf string) string {
	switch {
	case strings.Contains(wf, "ios"):
		return "App Store"
	case strings.Contains(wf, "android"):
		return "Play Market"
	}
	return wf
}

func runOutcome(wf string, run release.Run) string {
	if run.Conclusion != "success" {
		return fmt.Sprintf("❌ %s release failed (%s). Log: %s", storeName(wf), run.Conclusion, run.URL)
	}
	switch storeName(wf) {
	case "App Store":
		return "✅ App Store: uploaded and submitted for review. Press Release in App Store Connect after Apple approves."
	case "Play Market":
		return "✅ Play Market: published to production."
	}
	return "✅ " + wf + " succeeded: " + run.URL
}

func sortedRunKeys(m map[string]release.Run) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// resumeRelease fails a release cut off while drafting and restarts the watcher for one
// waiting on its PR or builds. Caller holds mu.
func (e *Engine) resumeRelease() {
	r, err := e.d.Store.ActiveRelease()
	if err != nil {
		return
	}
	if r.Status != release.Drafting {
		e.goReleaseWatch()
		return
	}
	r.Status = release.Failed
	_ = e.d.Store.SaveRelease(r)
	e.send(r.ThreadID, "Release preparation was interrupted by a restart. Send /release to try again.")
	repo, ok := e.d.Cfg.Repo(releaseRepoKey)
	if !ok || e.d.Release == nil {
		return
	}
	dir, branch := e.releaseDir(r.ID), r.Branch
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		_ = e.d.Release.Remove(e.base, repo, dir, branch)
	}()
}
