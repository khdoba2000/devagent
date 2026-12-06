package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gitlab.com/barbertop/devagent/internal/config"
)

var roles = map[string]string{
	"backend": "Go monolith API (PostgreSQL, Redis). Swagger docs in `backend/api/docs/`. devagent opens its MRs into `main`.",
	"web":     "Next.js 14 web app. Calls the backend through its own `/api` proxy routes.",
	"mobile":  "Flutter app (client + barber roles). Calls the backend HTTP API via Chopper services.",
	"devagent": "this bot itself (Go: Telegram, the claude CLI, git worktrees). A change takes effect only after the owner merges it and restarts the bot. " +
		"Changes to `internal/perms` (permissions), `internal/claude` (the sealed environment) or `internal/publish` are security-sensitive: name each one in your summary.",
}

// WriteClaudeMD writes the workspace CLAUDE.md that orients the agent in a task dir.
func WriteClaudeMD(taskDir string, repos []config.Repo) error {
	var b strings.Builder
	b.WriteString("# Task workspace\n\nYou are working on one task for TopMaster, a barbershop booking platform in Uzbekistan.\n")
	b.WriteString("This directory holds the task's documents (prd.md, spec.md, spec-addendum-N.md) and one git worktree per repository:\n\n")
	for _, r := range repos {
		fmt.Fprintf(&b, "- `%s/` — %s (branch base: `%s`)\n", r.Key, roles[r.Key], r.Base)
	}
	b.WriteString(`
Mobile and web both call the backend HTTP API, whose contract is documented with Swagger in ` + "`backend/api/docs/`" + `.
When a change touches the API, keep backend, web and mobile consistent with each other.

Start with the feature map ` + "`backend/docs/features/INDEX.md`" + `: one line per feature with where it lives in each repository, and a short file per feature. Read only the feature files the task needs instead of exploring the code from scratch.

Each repository has its own CLAUDE.md with rules that apply inside it. Read it before changing that repository.

Never push, merge, switch branches or open merge/pull requests: the bot does that after checks pass.
`)
	return os.WriteFile(filepath.Join(taskDir, "CLAUDE.md"), []byte(b.String()), 0o644)
}
