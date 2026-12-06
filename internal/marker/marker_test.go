package marker

import (
	"reflect"
	"strings"
	"testing"
)

const fence = "```"

func TestParseNoBlock(t *testing.T) {
	m, err := Parse("just some text\n" + fence + "go\nx := 1\n" + fence)
	if m != nil || err != nil {
		t.Fatalf("got %v %v", m, err)
	}
}

func TestParseReady(t *testing.T) {
	m, err := Parse("I have enough.\n" + fence + "devagent\n{\"ready\": true}\n" + fence + "\n")
	if err != nil || m == nil || !m.Ready {
		t.Fatalf("got %+v %v", m, err)
	}
}

func TestParseLastBlockWins(t *testing.T) {
	txt := fence + "devagent\n{\"ready\": true}\n" + fence + "\nlater\n" + fence + "devagent\n{\"affected_repos\":[\"backend\",\"mobile\"],\"api_change\":true,\"addendum\":\"spec-addendum-1.md\"}\n" + fence
	m, err := Parse(txt)
	if err != nil {
		t.Fatal(err)
	}
	if m.Ready || !m.APIChange || m.Addendum != "spec-addendum-1.md" || !reflect.DeepEqual(m.AffectedRepos, []string{"backend", "mobile"}) {
		t.Fatalf("got %+v", m)
	}
}

func TestParseUnknownRepo(t *testing.T) {
	_, err := Parse(fence + "devagent\n{\"affected_repos\":[\"backend\",\"ios\"]}\n" + fence)
	if err == nil || !strings.Contains(err.Error(), "ios") {
		t.Fatalf("err %v", err)
	}
}

func TestParseMalformed(t *testing.T) {
	if _, err := Parse(fence + "devagent\n{ready: yes}\n" + fence); err == nil {
		t.Fatal("want error")
	}
}

func TestDevagentIsAValidRepo(t *testing.T) {
	m, err := Parse(fence + "devagent\n{\"affected_repos\":[\"devagent\"]}\n" + fence)
	if err != nil || len(m.AffectedRepos) != 1 || m.AffectedRepos[0] != "devagent" {
		t.Fatalf("%+v %v", m, err)
	}
}
