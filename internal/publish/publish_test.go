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

func TestOpenGitLab(t *testing.T) {
	ex := &fakeEx{out: map[string]string{"glab mr create": "Creating merge request...\n!12 Title (agent/T1-x)\n https://gitlab.com/barbertopuz/backend/monolith/-/merge_requests/12\n"}}
	url, err := New(ex).Open(context.Background(), backend, "/wt/backend", "agent/T1-x", "T1: x", "body text")
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://gitlab.com/barbertopuz/backend/monolith/-/merge_requests/12" {
		t.Fatalf("url %q", url)
	}
	c := ex.find(t, "glab mr create")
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

func TestOpenNoURLIsError(t *testing.T) {
	ex := &fakeEx{out: map[string]string{"gh pr create": "something odd"}}
	if _, err := New(ex).Open(context.Background(), web, "/wt/web", "b", "t", "x"); err == nil {
		t.Fatal("want error")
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
		{web, `{"state":"MERGED"}`, true},
		{web, `{"state":"CLOSED"}`, true},
		{web, `{"state":"OPEN"}`, false},
	}
	for _, c := range cases {
		ex := &fakeEx{out: map[string]string{"glab mr view": c.out, "gh pr view": c.out}}
		got, err := New(ex).Closed(context.Background(), c.repo, "https://x/1")
		if err != nil || got != c.want {
			t.Errorf("%s %s: got %v %v", c.repo.Key, c.out, got, err)
		}
	}
}
