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

// MR/PR link patterns per host. Anything else in the tool output (glab's
// "new version released" notice links a release page) is ignored.
var linkRe = map[string]*regexp.Regexp{
	"gitlab": regexp.MustCompile(`https://\S+/-/merge_requests/\d+`),
	"github": regexp.MustCompile(`https://\S+/pull/\d+`),
}

// glabNoUpdate turns off glab's update check, whose notice is printed next to command output.
const glabNoUpdate = "GLAB_CHECK_UPDATE=false"

func (p *Publisher) run(ctx context.Context, dir string, argv ...string) (string, error) {
	return p.exec(ctx, dir, argv[0]+" "+argv[1], argv...)
}

// glab runs glab with its update check disabled; errors are labelled "glab <subcommand>".
func (p *Publisher) glab(ctx context.Context, dir string, args ...string) (string, error) {
	argv := append([]string{"env", glabNoUpdate, "glab"}, args...)
	return p.exec(ctx, dir, "glab "+args[0], argv...)
}

func (p *Publisher) exec(ctx context.Context, dir, label string, argv ...string) (string, error) {
	out, err := p.ex.Run(ctx, dir, argv[0], argv[1:]...)
	if err != nil {
		return string(out), fmt.Errorf("%s: %w\n%s", label, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// lastLink returns the last MR/PR link for host in out, or "".
func lastLink(host, out string) string {
	re, ok := linkRe[host]
	if !ok {
		return ""
	}
	m := re.FindAllString(out, -1)
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1]
}

// decodeJSON decodes the first JSON object in out, ignoring any text around it.
func decodeJSON(out string, v any) error {
	if i := strings.IndexByte(out, '{'); i > 0 {
		out = out[i:]
	}
	return json.NewDecoder(strings.NewReader(out)).Decode(v)
}

// lookup finds the MR/PR for branch when create printed no link.
func (p *Publisher) lookup(ctx context.Context, repo config.Repo, worktree, branch string) (string, error) {
	var (
		out string
		err error
	)
	switch repo.Host {
	case "gitlab":
		out, err = p.glab(ctx, worktree, "mr", "view", branch, "--output", "json")
	case "github":
		out, err = p.run(ctx, worktree, "gh", "pr", "view", branch, "--json", "url")
	}
	if err != nil {
		return "", err
	}
	var v struct {
		WebURL string `json:"web_url"`
		URL    string `json:"url"`
	}
	if err := decodeJSON(out, &v); err != nil {
		return "", err
	}
	return lastLink(repo.Host, v.WebURL+" "+v.URL), nil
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
		out, err = p.glab(ctx, worktree, "mr", "create", "--source-branch", branch,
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
	if u := lastLink(repo.Host, out); u != "" {
		return u, nil
	}
	u, lerr := p.lookup(ctx, repo, worktree, branch)
	if lerr == nil && u != "" {
		return u, nil
	}
	msg := fmt.Sprintf("%s: no MR/PR URL in output: %s", repo.Key, strings.TrimSpace(out))
	if lerr != nil {
		return "", fmt.Errorf("%s (lookup by branch: %w)", msg, lerr)
	}
	return "", fmt.Errorf("%s", msg)
}

// Closed reports whether the MR/PR at url is merged or closed.
func (p *Publisher) Closed(ctx context.Context, repo config.Repo, url string) (bool, error) {
	var out string
	var err error
	switch repo.Host {
	case "gitlab":
		out, err = p.glab(ctx, repo.Path, "mr", "view", url, "--output", "json")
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
	if err := decodeJSON(out, &v); err != nil {
		return false, fmt.Errorf("%s state: %w", url, err)
	}
	switch strings.ToLower(v.State) {
	case "merged", "closed":
		return true, nil
	}
	return false, nil
}
