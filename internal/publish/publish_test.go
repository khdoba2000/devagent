package publish

import (
	"context"
	"os"
	"strings"
	"testing"

	"gitlab.com/barbertop/devagent/internal/config"
)

type call struct {
	dir  string
	argv []string
}

type fakeEx struct {
	calls []call
	out   map[string]string // command prefix → output
	body  string            // captured --body-file contents
}

func (f *fakeEx) Run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	argv := append([]string{name}, args...)
	f.calls = append(f.calls, call{dir, argv})
	for i, a := range argv {
		if a == "--body-file" {
			b, _ := os.ReadFile(argv[i+1])
			f.body = string(b)
		}
	}
	line := strings.Join(argv, " ")
	for p, o := range f.out {
		if strings.HasPrefix(line, p) {
			return []byte(o), nil
		}
	}
	return nil, nil
}

func (f *fakeEx) find(t *testing.T, prefix string) call {
	t.Helper()
	for _, c := range f.calls {
		if strings.HasPrefix(strings.Join(c.argv, " "), prefix) {
			return c
		}
	}
	t.Fatalf("no call %q in %v", prefix, f.calls)
	return call{}
}

func has(argv []string, flag, val string) bool {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == flag && argv[i+1] == val {
			return true
		}
	}
	return false
}

var (
	backend = config.Repo{Key: "backend", Base: "staging", Host: "gitlab"}
	web     = config.Repo{Key: "web", Base: "main", Host: "github"}
)

func TestPush(t *testing.T) {
	ex := &fakeEx{}
	if err := New(ex).Push(context.Background(), "/wt/backend", "agent/T1-x"); err != nil {
		t.Fatal(err)
	}
	c := ex.find(t, "git push")
	if c.dir != "/wt/backend" || strings.Join(c.argv, " ") != "git push -u origin agent/T1-x" {
		t.Fatalf("%+v", c)
	}
}

const glabPfx = "env GLAB_CHECK_UPDATE=false glab "

func TestOpenGitLab(t *testing.T) {
	ex := &fakeEx{out: map[string]string{glabPfx + "mr create": "Creating merge request...\n!12 Title (agent/T1-x)\n https://gitlab.com/barbertopuz/backend/monolith/-/merge_requests/12\n"}}
	url, err := New(ex).Open(context.Background(), backend, "/wt/backend", "agent/T1-x", "T1: x", "body text")
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://gitlab.com/barbertopuz/backend/monolith/-/merge_requests/12" {
		t.Fatalf("url %q", url)
	}
	c := ex.find(t, glabPfx+"mr create")
	if c.dir != "/wt/backend" || !has(c.argv, "--target-branch", "staging") || !has(c.argv, "--source-branch", "agent/T1-x") ||
		!has(c.argv, "--title", "T1: x") || !has(c.argv, "--description", "body text") {
		t.Fatalf("%v", c.argv)
	}
}

func TestOpenGitHub(t *testing.T) {
	ex := &fakeEx{out: map[string]string{"gh pr create": "https://github.com/khdoba2000/topmaster_web/pull/7\n"}}
	url, err := New(ex).Open(context.Background(), web, "/wt/web", "agent/T1-x", "T1: x", "the body")
	if err != nil || url != "https://github.com/khdoba2000/topmaster_web/pull/7" {
		t.Fatalf("%q %v", url, err)
	}
	c := ex.find(t, "gh pr create")
	if !has(c.argv, "--base", "main") || !has(c.argv, "--head", "agent/T1-x") || ex.body != "the body" {
		t.Fatalf("%v body=%q", c.argv, ex.body)
	}
}

const glabNotice = "\nA new version of glab has been released: v1.137.0 -> v1.138.0\nhttps://gitlab.com/gitlab-org/cli/-/releases/v1.138.0\n"

func TestOpenGitLabIgnoresUpdateNotice(t *testing.T) {
	ex := &fakeEx{out: map[string]string{glabPfx + "mr create": "Creating merge request...\n https://gitlab.com/barbertopuz/backend/monolith/-/merge_requests/12\n" + glabNotice}}
	url, err := New(ex).Open(context.Background(), backend, "/wt/backend", "agent/T1-x", "T1: x", "b")
	if err != nil || url != "https://gitlab.com/barbertopuz/backend/monolith/-/merge_requests/12" {
		t.Fatalf("%q %v", url, err)
	}
}

func TestOpenGitHubIgnoresOtherURLs(t *testing.T) {
	ex := &fakeEx{out: map[string]string{"gh pr create": "https://github.com/khdoba2000/topmaster_web/pull/7\nsee https://github.com/cli/cli/releases/tag/v2.0.0\n"}}
	url, err := New(ex).Open(context.Background(), web, "/wt/web", "b", "t", "x")
	if err != nil || url != "https://github.com/khdoba2000/topmaster_web/pull/7" {
		t.Fatalf("%q %v", url, err)
	}
}

func TestOpenFallsBackToBranchLookup(t *testing.T) {
	cases := []struct {
		repo config.Repo
		out  map[string]string
		want string
		view string
	}{
		{backend, map[string]string{
			glabPfx + "mr create": "Creating merge request..." + glabNotice,
			glabPfx + "mr view":   `{"iid":5,"web_url":"https://gitlab.com/g/p/-/merge_requests/5"}` + glabNotice,
		}, "https://gitlab.com/g/p/-/merge_requests/5", glabPfx + "mr view agent/T1-x --output json"},
		{web, map[string]string{
			"gh pr create": "done",
			"gh pr view":   `{"url":"https://github.com/o/r/pull/9"}`,
		}, "https://github.com/o/r/pull/9", "gh pr view agent/T1-x --json url"},
	}
	for _, c := range cases {
		ex := &fakeEx{out: c.out}
		url, err := New(ex).Open(context.Background(), c.repo, "/wt", "agent/T1-x", "t", "x")
		if err != nil || url != c.want {
			t.Fatalf("%s: %q %v", c.repo.Key, url, err)
		}
		if v := ex.find(t, c.view); v.dir != "/wt" {
			t.Fatalf("%s: lookup dir %q", c.repo.Key, v.dir)
		}
	}
}

func TestOpenNoURLIsError(t *testing.T) {
	for _, out := range []map[string]string{
		{"gh pr create": "something odd"}, // lookup prints nothing
		{"gh pr create": "something odd", "gh pr view": `{"url":"https://github.com/o/r/issues/3"}`},
		{glabPfx + "mr create": glabNotice, glabPfx + "mr view": "not json"},
	} {
		repo := web
		if _, ok := out["gh pr create"]; !ok {
			repo = backend
		}
		if u, err := New(&fakeEx{out: out}).Open(context.Background(), repo, "/wt", "b", "t", "x"); err == nil {
			t.Fatalf("%v: want error, got %q", out, u)
		}
	}
}

func TestClosed(t *testing.T) {
	cases := []struct {
		repo config.Repo
		out  string
		want bool
	}{
		{backend, `{"iid":12,"state":"merged"}`, true},
		{backend, `{"iid":12,"state":"closed"}`, true},
		{backend, `{"iid":12,"state":"opened"}`, false},
		{backend, `{"iid":12,"state":"merged"}` + glabNotice, true},
		{web, `{"state":"MERGED"}`, true},
		{web, `{"state":"CLOSED"}`, true},
		{web, `{"state":"OPEN"}`, false},
	}
	for _, c := range cases {
		ex := &fakeEx{out: map[string]string{glabPfx + "mr view": c.out, "gh pr view": c.out}}
		got, err := New(ex).Closed(context.Background(), c.repo, "https://x/1")
		if err != nil || got != c.want {
			t.Errorf("%s %s: got %v %v", c.repo.Key, c.out, got, err)
		}
	}
}
