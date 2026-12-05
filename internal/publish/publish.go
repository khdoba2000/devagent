// Package publish pushes task branches and opens and watches MRs (GitLab) and PRs (GitHub).
package publish

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"

	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/execx"
)

// Publisher talks to git, glab and gh.
type Publisher struct{ ex execx.Runner }

// New returns a Publisher.
func New(ex execx.Runner) *Publisher { return &Publisher{ex: ex} }

var urlRe = regexp.MustCompile(`https://\S+`)

func (p *Publisher) run(ctx context.Context, dir string, argv ...string) (string, error) {
	out, err := p.ex.Run(ctx, dir, argv[0], argv[1:]...)
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w\n%s", argv[0], argv[1], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Push pushes branch from the worktree to origin.
func (p *Publisher) Push(ctx context.Context, worktree, branch string) error {
	_, err := p.run(ctx, worktree, "git", "push", "-u", "origin", branch)
	return err
}

// Open creates the MR/PR for branch into repo.Base and returns its URL.
func (p *Publisher) Open(ctx context.Context, repo config.Repo, worktree, branch, title, body string) (string, error) {
	var (
		out string
		err error
	)
	switch repo.Host {
	case "gitlab":
		out, err = p.run(ctx, worktree, "glab", "mr", "create", "--source-branch", branch,
			"--target-branch", repo.Base, "--title", title, "--description", body, "--yes")
	case "github":
		f, ferr := os.CreateTemp("", "devagent-pr-*.md")
		if ferr != nil {
			return "", ferr
		}
		defer os.Remove(f.Name())
		if _, ferr := f.WriteString(body); ferr != nil {
			f.Close()
			return "", ferr
		}
		f.Close()
		out, err = p.run(ctx, worktree, "gh", "pr", "create", "--base", repo.Base, "--head", branch,
			"--title", title, "--body-file", f.Name())
	default:
		return "", fmt.Errorf("unknown host %q for %s", repo.Host, repo.Key)
	}
	if err != nil {
		return "", err
	}
	urls := urlRe.FindAllString(out, -1)
	if len(urls) == 0 {
		return "", fmt.Errorf("%s: no URL in output: %s", repo.Key, strings.TrimSpace(out))
	}
	return urls[len(urls)-1], nil
}

// Closed reports whether the MR/PR at url is merged or closed.
func (p *Publisher) Closed(ctx context.Context, repo config.Repo, url string) (bool, error) {
	var out string
	var err error
	switch repo.Host {
	case "gitlab":
		out, err = p.run(ctx, repo.Path, "glab", "mr", "view", url, "--output", "json")
	case "github":
		out, err = p.run(ctx, repo.Path, "gh", "pr", "view", url, "--json", "state")
	default:
		return false, fmt.Errorf("unknown host %q", repo.Host)
	}
	if err != nil {
		return false, err
	}
	var v struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return false, fmt.Errorf("%s state: %w", url, err)
	}
	switch strings.ToLower(v.State) {
	case "merged", "closed":
		return true, nil
	}
	return false, nil
}
