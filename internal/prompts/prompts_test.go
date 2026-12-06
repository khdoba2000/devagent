package prompts

import (
	"strings"
	"testing"
)

func TestRenderAll(t *testing.T) {
	d := Data{TaskID: 4, Title: "Bonus", Description: "Give barbers a bonus", TaskDir: "/t/T4",
		Message: "use the home screen", Pending: []string{"also x"}, Report: "## web: lint failed",
		Repos: []string{"backend", "mobile"}, Addendum: "spec-addendum-1.md", AddendumN: 2}
	for _, name := range []string{"clarify", "prd", "spec", "implement", "fix", "revise"} {
		out, err := Render(name, d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(out, "Messages received while you were working:") || !strings.Contains(out, "also x") {
			t.Errorf("%s: pending messages missing", name)
		}
	}
}

func TestContent(t *testing.T) {
	d := Data{TaskID: 4, Description: "Give barbers a bonus", TaskDir: "/t/T4", Message: "home", Report: "LINTFAIL",
		Repos: []string{"backend"}, AddendumN: 2}
	check := func(name string, wants ...string) {
		t.Helper()
		out, _ := Render(name, d)
		for _, w := range wants {
			if !strings.Contains(out, w) {
				t.Errorf("%s: missing %q", name, w)
			}
		}
		if strings.Contains(out, "Messages received while") {
			t.Errorf("%s: empty pending section rendered", name)
		}
	}
	check("clarify", "Give barbers a bonus", "home", `{"ready": true}`)
	check("prd", "/t/T4/prd.md", "acceptance criteria")
	check("spec", "/t/T4/spec.md", `"affected_repos"`, "backend, web, mobile, devagent")
	check("implement", "devagent: go vet ./..., go test ./...")
	check("implement", "spec.md", "backend/", "never push", "backend/docs/features/")
	check("clarify", "backend/docs/features/INDEX.md")
	check("revise", "backend/docs/features/")
	check("fix", "LINTFAIL")
	check("revise", "home", "spec-addendum-3.md", `"api_change"`)
	check("interrupted", "interrupted", "/t/T4")
	d.Report = ""
	check("fix", "earlier in this conversation")
	if _, err := Render("nope", d); err == nil {
		t.Error("unknown template must error")
	}
}
