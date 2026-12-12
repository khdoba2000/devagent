# Claude CLI notes (verified 2026-12-05, Claude Code 2.1.337)

Verified with `scripts/probe.sh`.

## Sealing

```
claude -p <prompt> --output-format stream-json --verbose \
  --setting-sources project --settings <abs agent-settings.json> \
  --strict-mcp-config --mcp-config '{"mcpServers":{}}' \
  --plugin-dir <superpowers dir> --permission-mode dontAsk
```

- `init` event: `tools` has no `mcp__*`, `mcp_servers` is `[]`, `plugins` = superpowers plus Claude Code's built-in `cc-plugin-*` ones. User plugins (postman, gopls) are not loaded.
- `--bare` can't be used: it never reads OAuth/keychain, so the subscription login fails.
- Even sealed, the tool list includes `RemoteTrigger`, `PushNotification`, `SendMessage`, `CronCreate`, `CronDelete`, `CronList`, `ScheduleWakeup`, `EnterWorktree`, `ExitWorktree`, `DesignSync`, `Monitor`, `ListAgents`, `TaskStop`, `NotebookEdit`, `WebSearch`. Disallow them all explicitly in every phase.

## Permissions (with `--permission-mode dontAsk`)

- An Edit rule covers both Write and Edit. Verified form: `Edit(//` + absolute path + `/*.md)`, so the rule starts `Edit(///Users/...`. `*` matches one level and `**` matches recursively.
- Anything not allowed is denied, **except** dontAsk still lets read-only Bash like `echo hi` run. So the docs phases must pass `--disallowedTools Bash`, which removes the Bash tool entirely.
- `Bash(git commit:*)` allows `git add -A && git commit -m t` when both parts are allowed. `ls /`, `rm`, `git push`, `git checkout`, `gh` were denied with the implementing-style rules.
- Denials are listed in the `result` event's `permission_denials`: `[{tool_name, tool_use_id, tool_input}]`.

## Sessions

- First run: `--session-id <uuid v4, lowercase>`. Later runs: `--resume <uuid>`. Context carries.
- An invalid or unknown id prints a plain-text `Error: ...` / `No conversation found ...` line on stdout, then a JSON `result` event with `is_error: true`, `subtype: error_during_execution`, and exit code 1. The parser must skip non-JSON lines.

## Stream format (one JSON object per line)

- `{"type":"system","subtype":"init","session_id":...,"tools":[...],"mcp_servers":[...],"plugins":[...]}`, along with other `system` subtypes (`hook_started`, `hook_response`, `thinking_tokens`).
- `{"type":"assistant","message":{"id":"msg_...","content":[{"type":"thinking"|"text"|"tool_use","name":...,"input":{...}}]}}`. **One API turn is split across several `assistant` events that share `message.id`.** Count turns by distinct `message.id`.
- `{"type":"user","message":{"content":[{"type":"tool_result",...}]}}`
- `{"type":"result","subtype":"success"|"error_during_execution"|...,"is_error":bool,"session_id":...,"num_turns":n,"result":"final text"|null,"permission_denials":[...]}`

## glab / gh output (internal/publish)

- When a newer glab is out, glab prints `A new version of glab has been released: ...` plus a `https://gitlab.com/gitlab-org/cli/-/releases/vX` link after the command output (it also lands after `mr view --output json`). The bot runs glab as `env GLAB_CHECK_UPDATE=false glab ...` and only accepts `/-/merge_requests/N` / `/pull/N` links, so the notice can't be taken for the MR link. The env var name was not verified against the installed glab (glab could not be run from the agent's sandbox); the link filter fixes the bug on its own either way.
- If create prints no MR/PR link, the bot looks it up by branch: `glab mr view <branch> --output json` (`web_url`) / `gh pr view <branch> --json url` (`url`).

## Fixtures

- `internal/claude/testdata/stream_success.jsonl`: a 2-turn run (session `b3e68e9b-ea02-4b34-9ef1-91f1673373fe`) whose final text ends with "contains a single line: **`z`**."
- `internal/claude/testdata/stream_error.jsonl`: `--resume` with an unknown id.
