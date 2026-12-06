# devagent

A Telegram bot on your Mac. You give it a task, and headless Claude Code works through it:
clarify → PRD → **approve** → spec → **approve** → implement → checks → MRs/PRs.
It covers the TopMaster backend (GitLab MR to `main`), web and mobile (GitHub PR to `main`), and devagent itself (GitHub PR to `main`; checkout at `DEVAGENT_PATH`, default `~/go/src/gitlab.com/barbertop/devagent`).
You review and merge. The agent never pushes or merges.

Design: `docs/superpowers/specs/2026-12-05-devagent-design.md`. CLI details: `docs/cli-notes.md`.

## Setup (once)

1. Create a bot with @BotFather and copy its token.
2. Create a private group, turn on **Topics** in its settings, and add the bot as an admin with **Manage topics**.
3. Find your user ID and the group's chat ID. For example, send a message in the group and open
   `https://api.telegram.org/bot<TOKEN>/getUpdates`: `message.from.id` is yours and `message.chat.id` is the group's (it starts with `-100`).
4. `cp .env.example .env` and fill it in. `SUPERPOWERS_PLUGIN_DIR` is the folder under
   `~/.claude/plugins/cache/claude-plugins-official/superpowers/` for the installed version.
5. Make sure `claude`, `git`, `glab`, `gh`, `npm` and `fvm` work in your shell and are logged in.
   For test APKs, `gh` must be able to run workflows: `gh auth status` should list the `workflow` scope (`gh auth refresh -s workflow`).

## Run

```bash
make run     # builds, then runs under caffeinate so the Mac doesn't idle-sleep mid-task
```

Only one instance runs per data dir (lock file). Closing the terminal (SIGHUP) stops it cleanly.
If it crashes, the next start kills any claude it left running before resuming.
Run it only when you want. Messages sent while it is off are picked up at start (Telegram keeps them for 24 hours).
A step that was cut off resumes on the next start.

## Use

- In **General**: `/new <what you want>` creates a topic for the task. `/tasks` lists active tasks.
- In a **task topic**: answer the agent's questions in plain text. Reply `approve` to a PRD, spec or addendum,
  or describe what to change. `/status`, `/cancel` and `/done` also work.
- After the MRs/PRs are open, more messages in the topic become revisions. Small ones are pushed to the same branches.
  If one needs another repo or changes the API, the agent writes a spec addendum and waits for `approve`.
- When a task that changes the mobile app is ready for review, the bot offers **📦 Build APK**. Tapping it (or sending `/apk` in the topic)
  runs the mobile repo's `android-apk.yml` workflow on the task branch and posts the APK (arm64, production backend, debug-signed) to the topic.
  If the build fails you get the log link. Actions in the APK are real (bookings, SMS, payments).
  Set `MOBILE_APK_WORKFLOW=` (empty) in `.env` to turn the offer off.
- Telegram doesn't let bots send files over 50 MB. With `APK_S3_BUCKET` set (see `.env.example`), a bigger APK is uploaded to
  `test-apk/T<n>/<random>/` in that bucket and the topic gets a direct download link that works without a login, for `APK_LINK_TTL`
  (7 days by default). Anyone with the link can install the APK until then, so share it no further than the topic.
  Without a bucket, you get the CI run link (needs a GitHub login; the APK is inside a zip).
  The bot's keys need only `s3:PutObject` on `<bucket>/test-apk/*`. Add a lifecycle rule to the bucket that deletes `test-apk/` objects after 14 days.
- A task closes on its own once all its MRs/PRs are merged or closed (checked every 15 minutes), or when you send `/done`.

## Safety

- Agent runs are sealed. They ignore your user Claude settings and have no MCP servers. Only the superpowers plugin is loaded.
  Re-verify with `scripts/probe.sh <superpowers dir>` after Claude Code updates.
- Each stage limits the agent's tools (`internal/perms`). While drafting documents it can only write `*.md` in the task folder.
  While implementing, its edit tools reach only the affected repos' worktrees, and the commands `git push`, `gh` and `glab` are denied.
- The agent can change devagent itself, including its own permissions (`internal/perms`), sealing (`internal/claude`) and publishing (`internal/publish`). It is told to name such changes in its summary; review those diffs closely. Nothing changes until you merge and restart the bot.
- This is not a sandbox. While implementing, the agent may run `go`, `make`, `npm` and `npx`, which can execute arbitrary code.
  As a backstop, the agent's environment points `origin`'s push URL at nowhere and drops `SSH_AUTH_SOCK`, `GH_TOKEN` and `GITLAB_TOKEN`.
  **Protect `main` (and `staging`) on GitLab and `main` on GitHub** so a push can never land there directly.
- Work happens in git worktrees under `~/.devagent/tasks/T<n>/`. Your normal checkouts are never switched or modified.
- Only your Telegram user, in the configured group, is served.
