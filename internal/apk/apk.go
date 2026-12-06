// Package apk builds test APKs of a task branch with the mobile repo's GitHub Actions workflow
// and downloads them. It uses the bot's own gh login, not the agent's sealed environment.
package apk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/execx"
)

// Artifact is the name of the workflow artifact that holds the APK.
const Artifact = "apk"

// Run is one workflow run.
type Run struct {
	ID  int64
	URL string
}

// Builder starts, watches and downloads workflow runs with gh.
type Builder struct {
	ex execx.Runner
	// Polling; tests shorten them.
	FindEvery, FindFor, WaitEvery time.Duration
	NewID                         func() string
}

// New returns a Builder.
func New(ex execx.Runner) *Builder {
	return &Builder{ex: ex, FindEvery: 5 * time.Second, FindFor: 2 * time.Minute, WaitEvery: 20 * time.Second, NewID: newID}
}

func (b *Builder) gh(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := b.ex.Run(ctx, dir, "gh", args...)
	if err != nil {
		return string(out), fmt.Errorf("gh %s %s: %w\n%s", args[0], args[1], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Start dispatches repo's APK workflow on branch and returns the run it created.
// gh runs in the owner's checkout (repo.Path) so it finds the GitHub repo from origin.
func (b *Builder) Start(ctx context.Context, repo config.Repo, branch string) (Run, error) {
	if repo.APKWorkflow == "" {
		return Run{}, fmt.Errorf("%s has no APK workflow", repo.Key)
	}
	id := b.NewID()
	if _, err := b.gh(ctx, repo.Path, "workflow", "run", repo.APKWorkflow, "--ref", branch, "-f", "request_id="+id); err != nil {
		return Run{}, err
	}
	deadline := time.Now().Add(b.FindFor)
	for {
		out, err := b.gh(ctx, repo.Path, "run", "list", "--workflow", repo.APKWorkflow, "--branch", branch,
			"--event", "workflow_dispatch", "--limit", "20", "--json", "databaseId,displayTitle,url")
		if err != nil {
			return Run{}, err
		}
		r, ok, err := findRun(out, id)
		if err != nil {
			return Run{}, err
		}
		if ok {
			return r, nil
		}
		if time.Now().After(deadline) {
			return Run{}, fmt.Errorf("the workflow run for request %s did not appear within %s", id, b.FindFor)
		}
		if err := sleep(ctx, b.FindEvery); err != nil {
			return Run{}, err
		}
	}
}

// Wait blocks until run completes; an error if it did not succeed.
func (b *Builder) Wait(ctx context.Context, repo config.Repo, run Run) error {
	for {
		out, err := b.gh(ctx, repo.Path, "run", "view", strconv.FormatInt(run.ID, 10), "--json", "status,conclusion")
		if err != nil {
			return err
		}
		var v struct{ Status, Conclusion string }
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			return fmt.Errorf("run %d status: %w", run.ID, err)
		}
		if v.Status == "completed" {
			if v.Conclusion != "success" {
				return fmt.Errorf("the build finished with %q", v.Conclusion)
			}
			return nil
		}
		if err := sleep(ctx, b.WaitEvery); err != nil {
			return err
		}
	}
}

// Download fetches the run's APK artifact into dir and returns the APK's path.
func (b *Builder) Download(ctx context.Context, repo config.Repo, run Run, dir string) (string, error) {
	if _, err := b.gh(ctx, repo.Path, "run", "download", strconv.FormatInt(run.ID, 10), "--name", Artifact, "--dir", dir); err != nil {
		return "", err
	}
	apks, err := filepath.Glob(filepath.Join(dir, "*.apk"))
	if err != nil {
		return "", err
	}
	if len(apks) != 1 {
		return "", fmt.Errorf("expected one APK in the %q artifact, found %d", Artifact, len(apks))
	}
	return apks[0], nil
}

// findRun picks the run whose title carries reqID from `gh run list --json` output.
func findRun(listJSON, reqID string) (Run, bool, error) {
	var runs []struct {
		DatabaseID   int64  `json:"databaseId"`
		DisplayTitle string `json:"displayTitle"`
		URL          string `json:"url"`
	}
	if err := json.Unmarshal([]byte(listJSON), &runs); err != nil {
		return Run{}, false, fmt.Errorf("gh run list: %w", err)
	}
	for _, r := range runs {
		if strings.Contains(r.DisplayTitle, reqID) {
			return Run{ID: r.DatabaseID, URL: r.URL}, true, nil
		}
	}
	return Run{}, false, nil
}

// VersionFromName returns "1.7.8+72" for "topmaster-1.7.8+72-arm64.apk", or "" if it doesn't match.
func VersionFromName(name string) string {
	s := strings.TrimSuffix(filepath.Base(name), ".apk")
	if !strings.HasPrefix(s, "topmaster-") {
		return ""
	}
	s = strings.TrimPrefix(s, "topmaster-")
	if i := strings.LastIndexByte(s, '-'); i > 0 {
		s = s[:i]
	}
	return s
}

// TempDir is where Download output goes; the caller removes it.
func TempDir() (string, error) { return os.MkdirTemp("", "devagent-apk-*") }

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func newID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
