#!/bin/sh
# Stand-in for the claude CLI. FAKE_MODE: ok | forever | env ; FAKE_PID_FILE gets our pid.
[ -n "$FAKE_PID_FILE" ] && echo $$ > "$FAKE_PID_FILE"
case "$FAKE_MODE" in
ok) cat "$FAKE_FIXTURE" ;;
env) printf '{"type":"result","subtype":"success","is_error":false,"session_id":"s","result":"[%s|%s|%s|%s=%s]"}\n' "$TELEGRAM_BOT_TOKEN" "$SSH_AUTH_SOCK" "$GH_TOKEN" "$GIT_CONFIG_KEY_0" "$GIT_CONFIG_VALUE_0" ;;
forever)
  i=0
  while true; do
    i=$((i+1))
    printf '{"type":"assistant","message":{"id":"msg_%d","content":[{"type":"tool_use","name":"Read","input":{"file_path":"/x/f%d.go"}}]}}\n' $i $i
    sleep 0.1
  done ;;
esac
