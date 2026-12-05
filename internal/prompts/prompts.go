// Package prompts renders the agent prompt for each phase.
package prompts

import (
	"embed"
	"strings"
	"text/template"
)

//go:embed tmpl/*.tmpl
var files embed.FS

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"inc":  func(n int) int { return n + 1 },
	"join": strings.Join,
}).ParseFS(files, "tmpl/*.tmpl"))

// Data is everything a prompt may refer to.
type Data struct {
	TaskID      int64
	Title       string
	Description string
	TaskDir     string
	Message     string   // the owner's message that triggered this run
	Pending     []string // owner messages received while the previous run was working
	Report      string   // failing check output (fix)
	Repos       []string // affected repos
	Addendum    string   // approved addendum file (implement)
	AddendumN   int      // addenda written so far
}

// Render renders the named prompt: clarify, prd, spec, implement, fix, revise, interrupted.
func Render(name string, d Data) (string, error) {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name+".tmpl", d); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()) + "\n", nil
}
