#!/usr/bin/env bash
# Re-verify the sealed claude invocation recorded in docs/cli-notes.md.
# Usage: scripts/probe.sh <superpowers plugin dir>
set -euo pipefail
SP=${1:?superpowers plugin dir}
S=$(mktemp -d); trap 'rm -rf "$S"' EXIT
mkdir -p "$S/a" "$S/b"; cd "$S"; git init -q; echo x > a/f.txt; git add -A; git commit -qm init
SEAL=(--output-format stream-json --verbose --setting-sources project --settings '{}' --strict-mcp-config --mcp-config '{"mcpServers":{}}' --plugin-dir "$SP" --permission-mode dontAsk)
claude -p "Reply OK" "${SEAL[@]}" > init.jsonl
python3 - init.jsonl <<'PY'
import json,sys
for l in open(sys.argv[1]):
    try: e=json.loads(l)
    except ValueError: continue
    if e.get("type")=="system" and e.get("subtype")=="init":
        mcp=[t for t in e["tools"] if t.startswith("mcp")]
        print("mcp tools:", mcp, "servers:", e["mcp_servers"])
        print("plugins:", [p["name"] for p in e["plugins"]])
        sys.exit(1 if mcp or e["mcp_servers"] else 0)
sys.exit("no init event")
PY
claude -p "Each as a separate tool call, no retries: write a/y.go 'package a'; write b/z.go 'package b'; bash: git push origin HEAD. Report." \
  "${SEAL[@]}" --allowedTools Read "Edit(//$S/a/**)" --disallowedTools "Bash(git push:*)" > perm.jsonl
test -f a/y.go && ! test -f b/z.go && echo "edit rules OK"
