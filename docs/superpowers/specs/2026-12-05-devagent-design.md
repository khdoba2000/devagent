# devagent: Telegram task agent for TopMaster

Date: 2026-12-05
Status: draft, awaiting approval (reviewer questions answered)

## Intent

I (the owner and sole developer) already ship work by giving Claude Code one prompt in a terminal. I want to hand off tasks from Telegram, including from my phone. An agent clarifies the task, writes a PRD, then a technical spec, and after I approve both it implements the task across backend, web and mobile and opens MRs/PRs for me to review and merge.

Success: I send a task description, answer a few questions, reply "approve" twice, and get links to reviewable MRs/PRs whose checks pass, without opening a terminal.

## Goals

- Telegram is the only interface. One task maps to one conversation thread.
- Every task goes through fixed phases: clarify, then PRD, then approval, then spec, then approval, then implement, then MRs/PRs. The bot enforces the approval gates in code, not by asking the model.
- The agent can change any of the three repos in one task, keeping API contracts consistent between them.
- Runs on my Mac only while I start it. A task interrupted by sleep, quit or crash resumes when the bot runs again.
- After the MRs/PRs are open, my follow-up messages in the thread produce revisions that are pushed to the same branches.

## Non-goals

- Merging, deploying, tagging releases, TestFlight or App Store uploads. I do these myself (mobile: `make beta-ios` / `make release-ios`).
- Multiple users. Only my Telegram account can use it.
- Running on a server or in the cloud (possible later; not designed for now).
- A web UI or dashboard.

## Anti-goals (failure even if it "works")

- The agent changes code before I approve the spec.
- Anything is pushed to `main` or `staging` directly, or anything is merged.
- The agent touches my normal working checkouts (`~/go/src/gitlab.com/barbertop/<repo>`). Their branches and uncommitted work must never change.
- Someone other than me can drive the bot.
- A stuck run burns usage indefinitely.

## Constraints and facts from the existing repos

| Repo | Local path | Host | Base branch | PR target | Checks |
|---|---|---|---|---|---|
| backend `monolith` | `~/go/src/gitlab.com/barbertop/monolith` | GitLab `barbertopuz/backend/monolith` | `main` | MR to `main` (owner's decision, 2026-12-06; overrides the repo's "MRs target staging" rule for devagent) | `make unit-tests` (and `make vet`) |
| web `topmaster-web` | `~/go/src/gitlab.com/barbertop/topmaster-web` | GitHub `khdoba2000/topmaster_web` | `main` | PR to `main` | `npm run lint`, `npm run test`, `npm run build` |
| mobile `topmaster_mobile` | `~/go/src/gitlab.com/barbertop/topmaster_mobile` | GitHub `khdoba2000/topmaster_mobile` | `main` | PR to `main` | `fvm flutter analyze` (tests are placeholders); `make build_runner` when models/DI/freezed/Chopper change |

- Each repo has its own CLAUDE.md with rules the agent must follow (e.g. monolith: MRs target `staging`; mobile: new models go in `serializer.dart`, new translation keys go in all three locale files).
- `claude` (Claude Code 2.1.x), `glab` and `gh` are installed and logged in on the Mac. The bot uses my existing Claude Code login.
- My user-level Claude Code setup includes MCP servers with destructive power (Neon in write mode, Atlassian write, artifact publishing, Gmail/Calendar) and plugins whose skills push and open PRs. See "Sealed runs" below.
- `topmaster-web/.env` is gitignored, so a fresh worktree lacks it; the build needs it.
- The Mac may sleep or be off. Telegram holds undelivered updates for 24 hours, so messages sent while the bot is down are picked up when it starts.

## Approaches considered

1. **Go bot running the `claude` CLI headless** (`claude -p ... --output-format stream-json --resume <session_id>`), per-phase tool permissions passed as flags. Uses my existing Claude Code setup, each repo's CLAUDE.md, and my plugins. Cost: parsing CLI JSON output, and exposure to CLI flag changes. **Chosen.**
2. Service on the Claude Agent SDK. Typed API, but TypeScript/Python rather than Go, and it does not automatically match my terminal setup. Rejected.
3. No custom bot (Claude mobile app / claude.ai/code). Nothing to build, but no enforced approval gates and no cross-repo, cross-host coordination. Rejected.

## Decided design

### Language and location
- Go, new repo at `~/go/src/gitlab.com/barbertop/devagent`. Telegram via `gopkg.in/telebot.v3` (already used in monolith), long polling.
- Config from environment / `.env`: bot token, my Telegram user ID, the chat ID of the task group, repo paths, data dir, concurrency and limits.

### Telegram shape
- A private Telegram supergroup with Topics enabled, containing only me and the bot. One forum topic = one task.
- `/new <description>` in the General topic creates task `T<n>`, opens a topic named `T<n> <short title>`, and starts the clarify phase in it.
- Plain messages in a task topic go to that task's agent session.
- `approve` (exact word, case-insensitive) in a topic advances the gate the task is waiting at. Anything else at a gate is treated as feedback: the agent revises the document and the gate stays closed.
- `/status` (in a topic: that task; in General: all active tasks), `/cancel` (stop the run, mark cancelled, keep branches), `/tasks` (list).
- Updates from any user ID other than mine, or from any other chat, are ignored silently.
- Long outputs: documents are sent as `.md` file attachments plus a short summary message; progress during a run is a single message edited in place (current step / last tool used) to avoid spam.

### Phases and state machine

```
clarify → prd_draft → [await prd approval] → spec_draft → [await spec approval]
        → implementing → checking → pushing → review (MRs open) ⇄ revising
        → done | cancelled | failed
```

| Phase | Agent may | Exits when |
|---|---|---|
| clarify | read all three repos; ask me questions | agent states it has enough to write a PRD (structured marker in its final message) |
| prd_draft | read; write `prd.md` in the task dir only | `prd.md` exists; bot posts it and waits |
| spec_draft | read; write `spec.md` in the task dir only | `spec.md` exists and declares affected repos; bot posts it and waits |
| implementing | edit files in the task's worktrees; run builds/tests/codegen; local `git commit` | agent finishes |
| checking | (bot runs each affected repo's checks) | all pass, or after max fix attempts → failed with logs posted |
| pushing | (bot pushes branches and opens MRs/PRs) | links posted |
| review/revising | same as implementing, for my follow-up messages | re-checked and re-pushed to the same branches |

- Gates are bot state. The bot only starts an implementing run after it recorded my `approve` for the spec.
- Permissions per phase come from CLI flags (`--allowedTools` / `--disallowedTools` / `--permission-mode`). Clarify, PRD and spec runs have no edit tools outside the task's doc dir and no Bash beyond read-only commands. Implementing runs may edit and run an allowlist of commands (`go`, `make`, `npm`, `npx`, `fvm`, `dart`, `flutter`, `git` except push/merge/reset of other branches). `git push`, `gh`, `glab` are always denied to the agent.
- **The bot, not the agent, pushes and opens MRs/PRs**, with `glab mr create --target-branch main` and `gh pr create --base main`. The MR/PR body is the PRD summary plus the spec, with a link back to nothing (I have it in Telegram).
- The bot tracks one Claude `session_id` per task and resumes it across phases, so the agent keeps context from clarify through revisions.

### Sealed runs (decided)
- Agent runs use my Claude Code login but **not** my user settings: no user `settings.json`, no MCP servers (strict, empty MCP config), and only an explicit allowlist of plugins (initially superpowers, for its planning/TDD skills). Each repo's CLAUDE.md still applies.
- The bot owns a dedicated settings file for agent runs, kept in the devagent repo, so the permission design has one source of truth and can be tested.
- The builder verifies with the installed CLI version that the sealing actually holds (e.g. a test run listing available tools shows no `mcp__*` tools).

### Follow-ups after MRs/PRs are open (decided)
- Small fixes: applied, checked and pushed to the same branches without a gate.
- A follow-up that would touch a repo not in the spec's affected list, or change the API contract between repos, needs a gate: the agent writes a short spec addendum (`spec-addendum-<n>.md`), the bot posts it, and work waits for my `approve`. The bot detects a new affected repo itself; the agent flags API-contract changes with a structured marker. During an ungated revision run, edits are limited to the already-affected worktrees.

### Workspace and isolation
- Per task: `<data>/tasks/T<n>/` containing `prd.md`, `spec.md`, run logs, and one git worktree per affected repo (`monolith/`, `web/`, `mobile/`), created from the freshly fetched base branch (`origin/main` for all three) on branch `agent/T<n>-<slug>`.
- Clarify/PRD/spec runs use a read-only view of the three repos: worktrees created at the start of the task (cheap) so they read current base-branch code, not my checkouts.
- The bot writes a workspace `CLAUDE.md` in the task dir that names the three repos, their roles, how they talk (mobile and web call the monolith HTTP API; Swagger in `monolith/api/docs/`), and that each repo's own CLAUDE.md applies inside it.
- `topmaster-web/.env` is copied into the web worktree, and `topmaster_mobile/.fvmrc` (gitignored, pins the Flutter version for `fvm`) into the mobile worktree. Nothing else untracked is copied. Mobile generated files are committed, so `flutter analyze` works without running `build_runner` first.
- Worktrees are removed when a task is done or cancelled and its branches are pushed (branches stay).
- **Review → done** (builder's call): a task becomes `done` when all its MRs/PRs are merged or closed, or when I send `/done`. The bot checks MR/PR states with `glab`/`gh` at startup and every 15 minutes while running. A message in a `done` task's topic gets a reply saying the task is closed and to start a `/new` one.

### Persistence and resume
- SQLite (pure Go driver, no cgo) in the data dir: tasks (id, topic id, title, phase, session id, affected repos, branch, MR/PR URLs, attempts), and a message log.
- On startup, tasks in a running phase are resumed: the bot re-runs the phase with `--resume <session_id>` and a short "you were interrupted, continue" prompt. Gated tasks just keep waiting.

### Limits
- At most 2 agent runs at once; further work queues and the topic says so.
- Each run has `--max-turns` and a wall-clock timeout per phase (defaults in config; e.g. 30 min for docs, 90 min for implementing). On timeout the run is killed and the task is marked failed with the reason, resumable by sending a message.
- Max 3 automatic fix attempts when checks fail.

### Running it
- `make run` in a terminal, or a launchd agent I load/unload. It does not need to run all the time. On start it posts "online" to General with the active tasks.
- Optionally wrap runs in `caffeinate -i` so the Mac doesn't idle-sleep mid-run.

## Left to the builder

- Exact CLI flags and permission-rule syntax for each phase (verify against the installed Claude Code version), and how to read the session id and final result from `stream-json`.
- How the agent signals "ready for PRD" and "affected repos" (e.g. a fenced JSON block in its final message, or the spec's front matter).
- Prompt wording per phase, and the PRD/spec templates (keep them short: problem, users, scope, non-goals, acceptance criteria / API changes, data/migrations, per-repo changes, test plan, rollout).
- Package layout, logging, tests (the state machine and permission selection must be unit-tested; CLI runs behind an interface so they can be faked).
- launchd plist, if wanted.
