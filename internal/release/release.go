// Package release prepares mobile store releases and watches them: it bumps the version on a
// branch, writes the release notes, tags the merged bump on the base branch and follows the
// tag-triggered store workflows. It uses the bot's own git and gh login, never the agent's
// sealed environment.
package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/execx"
)

// Statuses of a release. Drafting, PROpen and Building are active; at most one release is active.
const (
	Drafting  = "drafting"  // the bump branch and notes are being prepared
	PROpen    = "pr_open"   // the bump PR waits for the owner to merge or close it
	Building  = "building"  // tagged; the store workflows run
	Done      = "done"      // every store workflow finished
	Failed    = "failed"    // stopped by an error
	Cancelled = "cancelled" // the bump PR was closed without merging
)

// Active reports whether a release in status s still has work to do.
func Active(s string) bool { return s == Drafting || s == PROpen || s == Building }

// Release is one store release, persisted by the store.
type Release struct {
	ID        int64
	ThreadID  int   // where progress is reported (0 = General)
	TaskID    int64 // task whose offer was tapped; 0 if none
	Status    string
	Version   string // e.g. 1.7.9+73; re-read from the merge commit before tagging
	Branch    string // release/v1.7.9+73
	PRURL     string
	Tag       string         // v1.7.9+73 once created
	Runs      map[string]Run // workflow file → its run for Tag
	TaggedAt  time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Run is one store workflow run.
type Run struct {
	ID         int64  `json:"id"`
	URL        string `json:"url"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Started    bool   `json:"started,omitempty"`  // "started" was reported
	Reported   bool   `json:"reported,omitempty"` // the outcome was reported
	Missing    bool   `json:"missing,omitempty"`  // "no run appeared" was reported
}

// Completed reports whether the run finished.
func (r Run) Completed() bool { return r.Status == "completed" }

// Notes are the "What's new" texts: Uzbek for Play Market, Russian for the App Store
// (the App Store listing has only Russian).
type Notes struct {
	UZ string `json:"uz"`
	RU string `json:"ru"`
}

// Store limits on release notes, in characters.
const (
	MaxPlayNotes  = 500
	MaxStoreNotes = 4000
)

// Files the notes are written to, relative to the mobile repo root.
const (
	NotesRU = "ios/fastlane/metadata/ru/release_notes.txt"
	NotesUZ = "android/whatsnew/whatsnew-uz"
	// NotesENForbidden must not exist: with it, fastlane tries to add an English App Store
	// localization and App Store Connect refuses the upload (the app name is taken in English).
	NotesENForbidden = "ios/fastlane/metadata/en-US"
)

// Draft is a prepared bump: a worktree on Branch, started from the base branch.
type Draft struct {
	Current  string // version on the base branch
	Next     string // bumped version
	LastTag  string // previous release tag; "" if none
	Changes  string // commits since LastTag, "- subject\nbody" each
	Branch   string
	Worktree string
}

var versionRe = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)\+(\d+)$`)

// Bump raises the patch and build numbers: 1.7.8+72 → 1.7.9+73.
func Bump(v string) (string, error) {
	m := versionRe.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return "", fmt.Errorf("version %q is not <major>.<minor>.<patch>+<build>", v)
	}
	n := make([]int, 4)
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return fmt.Sprintf("%d.%d.%d+%d", n[0], n[1], n[2]+1, n[3]+1), nil
}

var pubspecVersionRe = regexp.MustCompile(`(?m)^version:[ \t]*(\S+)[ \t]*$`)

// VersionOf returns the version from pubspec.yaml contents.
func VersionOf(pubspec string) (string, error) {
	ms := pubspecVersionRe.FindAllStringSubmatch(pubspec, -1)
	if len(ms) != 1 {
		return "", fmt.Errorf("pubspec.yaml: want one version line, found %d", len(ms))
	}
	if !versionRe.MatchString(ms[0][1]) {
		return "", fmt.Errorf("pubspec.yaml: version %q is not <major>.<minor>.<patch>+<build>", ms[0][1])
	}
	return ms[0][1], nil
}

var notesRe = regexp.MustCompile("(?s)```release-notes[ \\t]*\\n(.*?)```")

// ParseNotes reads the last release-notes block of an agent reply and checks it.
func ParseNotes(text string) (Notes, error) {
	ms := notesRe.FindAllStringSubmatch(text, -1)
	if len(ms) == 0 {
		return Notes{}, errors.New("no ```release-notes block in the reply")
	}
	var n Notes
	if err := json.Unmarshal([]byte(ms[len(ms)-1][1]), &n); err != nil {
		return Notes{}, fmt.Errorf("release-notes block: %w", err)
	}
	n.UZ, n.RU = strings.TrimSpace(n.UZ), strings.TrimSpace(n.RU)
	for _, f := range []struct {
		name, text string
		max        int
	}{{"uz", n.UZ, MaxPlayNotes}, {"ru", n.RU, MaxStoreNotes}} {
		if f.text == "" {
			return Notes{}, fmt.Errorf("release-notes: %q is empty", f.name)
		}
		if c := utf8.RuneCountInString(f.text); c > f.max {
			return Notes{}, fmt.Errorf("release-notes: %q has %d characters, at most %d allowed", f.name, c, f.max)
		}
	}
	return n, nil
}

// Tool runs the git and gh commands of a release.
type Tool struct{ ex execx.Runner }

// New returns a Tool.
func New(ex execx.Runner) *Tool { return &Tool{ex: ex} }

func (t *Tool) run(ctx context.Context, dir string, argv ...string) (string, error) {
	out, err := t.ex.Run(ctx, dir, argv[0], argv[1:]...)
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w\n%s", argv[0], argv[1], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

const maxChanges = 20 << 10

// Prepare makes a worktree at <dir>/mobile on a new branch release/v<next>, started from the
// freshly fetched base branch, and collects the commits since the last release tag.
// In the owner's checkout it only fetches and adds a worktree.
func (t *Tool) Prepare(ctx context.Context, repo config.Repo, dir string) (Draft, error) {
	base := "origin/" + repo.Base
	if _, err := t.run(ctx, repo.Path, "git", "fetch", "-q", "--tags", "origin", repo.Base); err != nil {
		return Draft{}, err
	}
	pub, err := t.run(ctx, repo.Path, "git", "show", base+":pubspec.yaml")
	if err != nil {
		return Draft{}, err
	}
	d := Draft{}
	if d.Current, err = VersionOf(pub); err != nil {
		return Draft{}, err
	}
	if d.Next, err = Bump(d.Current); err != nil {
		return Draft{}, err
	}
	if out, err := t.run(ctx, repo.Path, "git", "describe", "--tags", "--abbrev=0", "--match", "v*", base); err == nil {
		d.LastTag = strings.TrimSpace(out)
	}
	rng := base
	if d.LastTag != "" {
		rng = d.LastTag + ".." + base
	}
	log, err := t.run(ctx, repo.Path, "git", "log", "--no-merges", "--format=- %s%n%b", rng)
	if err != nil {
		return Draft{}, err
	}
	if len(log) > maxChanges {
		log = log[:maxChanges] + "\n…(truncated)\n"
	}
	d.Changes = strings.TrimSpace(log)
	d.Branch = "release/v" + d.Next
	d.Worktree = filepath.Join(dir, repo.Key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Draft{}, err
	}
	// Leftovers of an earlier failed attempt at the same version.
	_, _ = t.run(ctx, repo.Path, "git", "worktree", "prune")
	_, _ = t.run(ctx, repo.Path, "git", "branch", "-D", d.Branch)
	if _, err := t.run(ctx, repo.Path, "git", "worktree", "add", "-q", "-b", d.Branch, d.Worktree, base); err != nil {
		return Draft{}, err
	}
	return d, nil
}

// WriteBump sets version: in pubspec.yaml, writes the Play (uz) and App Store (ru) notes,
// removes any en-US App Store notes folder (see NotesENForbidden) and commits.
func (t *Tool) WriteBump(ctx context.Context, wt, next string, n Notes) error {
	p := filepath.Join(wt, "pubspec.yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if _, err := VersionOf(string(b)); err != nil {
		return err
	}
	out := pubspecVersionRe.ReplaceAllLiteralString(string(b), "version: "+next)
	if err := os.WriteFile(p, []byte(out), 0o644); err != nil {
		return err
	}
	for _, f := range []struct{ path, text string }{{NotesRU, n.RU}, {NotesUZ, n.UZ}} {
		fp := filepath.Join(wt, f.path)
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(fp, []byte(f.text+"\n"), 0o644); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(filepath.Join(wt, NotesENForbidden)); err != nil {
		return err
	}
	if _, err := t.run(ctx, wt, "git", "add", "-A"); err != nil {
		return err
	}
	_, err = t.run(ctx, wt, "git", "commit", "-q", "-m", "Release v"+next)
	return err
}

// Remove deletes the release worktree, its local branch (the pushed one stays) and dir.
func (t *Tool) Remove(ctx context.Context, repo config.Repo, dir, branch string) error {
	wt := filepath.Join(dir, repo.Key)
	var errs []error
	if _, err := os.Stat(wt); err == nil {
		if _, err := t.run(ctx, repo.Path, "git", "worktree", "remove", "--force", wt); err != nil {
			errs = append(errs, err)
		}
	}
	if branch != "" {
		_, _ = t.run(ctx, repo.Path, "git", "branch", "-D", branch)
	}
	if err := os.RemoveAll(dir); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// PR returns the PR's state (OPEN, CLOSED, MERGED) and, once merged, its merge commit.
func (t *Tool) PR(ctx context.Context, repo config.Repo, url string) (state, mergeSHA string, err error) {
	out, err := t.run(ctx, repo.Path, "gh", "pr", "view", url, "--json", "state,mergeCommit")
	if err != nil {
		return "", "", err
	}
	var v struct {
		State       string `json:"state"`
		MergeCommit *struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return "", "", fmt.Errorf("%s state: %w", url, err)
	}
	state = strings.ToUpper(v.State)
	if v.MergeCommit != nil {
		mergeSHA = v.MergeCommit.OID
	}
	if state == "MERGED" && mergeSHA == "" {
		return "", "", fmt.Errorf("%s is merged but has no merge commit", url)
	}
	return state, mergeSHA, nil
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// VersionAt reads the pubspec.yaml version at commit sha of the base branch.
func (t *Tool) VersionAt(ctx context.Context, repo config.Repo, sha string) (string, error) {
	if !shaRe.MatchString(sha) {
		return "", fmt.Errorf("bad commit %q", sha)
	}
	if _, err := t.run(ctx, repo.Path, "git", "fetch", "-q", "origin", repo.Base); err != nil {
		return "", err
	}
	pub, err := t.run(ctx, repo.Path, "git", "show", sha+":pubspec.yaml")
	if err != nil {
		return "", err
	}
	return VersionOf(pub)
}

var tagRe = regexp.MustCompile(`^v\d+\.\d+\.\d+\+\d+$`)

// ErrTagExists means the tag is already on GitHub; it is never moved.
var ErrTagExists = errors.New("tag already exists")

// Tag creates the lightweight tag at sha on GitHub with the owner's gh login, so the
// push-tag workflows run. An existing tag is never moved.
func (t *Tool) Tag(ctx context.Context, repo config.Repo, tag, sha string) error {
	if !tagRe.MatchString(tag) {
		return fmt.Errorf("bad tag %q", tag)
	}
	if !shaRe.MatchString(sha) {
		return fmt.Errorf("bad commit %q", sha)
	}
	ref := "tags/" + strings.ReplaceAll(tag, "+", "%2B")
	out, err := t.run(ctx, repo.Path, "gh", "api", "repos/{owner}/{repo}/git/ref/"+ref)
	switch {
	case err == nil:
		return fmt.Errorf("%s: %w", tag, ErrTagExists)
	case !strings.Contains(out, "Not Found") && !strings.Contains(out, "404"):
		return err
	}
	_, err = t.run(ctx, repo.Path, "gh", "api", "-X", "POST", "repos/{owner}/{repo}/git/refs",
		"-f", "ref=refs/tags/"+tag, "-f", "sha="+sha)
	return err
}

type ghRun struct {
	DatabaseID int64  `json:"databaseId"`
	URL        string `json:"url"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// FindRun returns the run of workflow started by pushing tag, if it exists yet.
func (t *Tool) FindRun(ctx context.Context, repo config.Repo, workflow, tag string) (Run, bool, error) {
	out, err := t.run(ctx, repo.Path, "gh", "run", "list", "--workflow", workflow, "--branch", tag,
		"--event", "push", "--limit", "5", "--json", "databaseId,url,status,conclusion")
	if err != nil {
		return Run{}, false, err
	}
	var runs []ghRun
	if err := json.Unmarshal([]byte(out), &runs); err != nil {
		return Run{}, false, fmt.Errorf("gh run list: %w", err)
	}
	if len(runs) == 0 {
		return Run{}, false, nil
	}
	r := runs[0]
	return Run{ID: r.DatabaseID, URL: r.URL, Status: r.Status, Conclusion: r.Conclusion}, true, nil
}

// RunStatus returns the current status of run id.
func (t *Tool) RunStatus(ctx context.Context, repo config.Repo, id int64) (Run, error) {
	out, err := t.run(ctx, repo.Path, "gh", "run", "view", strconv.FormatInt(id, 10), "--json", "databaseId,url,status,conclusion")
	if err != nil {
		return Run{}, err
	}
	var r ghRun
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return Run{}, fmt.Errorf("run %d status: %w", id, err)
	}
	return Run{ID: id, URL: r.URL, Status: r.Status, Conclusion: r.Conclusion}, nil
}
