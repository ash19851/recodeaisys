#!/usr/bin/env bash
# recall-hook.sh — zcode Stop hook for recordaisys.
#
# Install (see adapters/README.md): user-level hooks only (project-level
# hooks are not executed by zcode). ~/.zcode/cli/config.json:
#   { "hooks": { "enabled": true,
#       "events": { "Stop": [ { "command": "~/.local/bin/recall-zcode-hook.sh" } ] } } }
#
# zcode passes the hook payload (session_id, cwd, transcript_path, ...) as
# JSON on stdin. transcript_path points to a temp file that is DELETED as
# soon as this hook returns, so we must stage it synchronously first
# ("recall hook-prep" copies it into ~/.recall/tmp), and only then background
# the upload. Fail-safe: any problem exits 0 silently.

set -u

# Locate the recall binary: PATH first, then the install location fallback
# (GUI-launched agents often miss the login shell's PATH). RECALL_BIN stays
# the explicit override and is never silently substituted.
if [ -n "${RECALL_BIN:-}" ]; then
  RECALL="$RECALL_BIN"
  command -v "$RECALL" >/dev/null 2>&1 || exit 0
elif command -v recall >/dev/null 2>&1; then
  RECALL=recall
elif [ -x "${HOME:-}/.local/bin/recall" ]; then
  RECALL="${HOME:-}/.local/bin/recall"
else
  exit 0
fi

input=$(cat)
[ -n "$input" ] || exit 0

# Surface pending upload failures once (best-effort grep of state.json;
# never blocks the upload). recall doctor shows details.
state_file="${RECALL_HOME:-$HOME/.recall}/state.json"
if grep -q '"last_error": *"[^"]' "$state_file" 2>/dev/null; then
  echo "recall: 上次上传存在失败记录，数据可能缺失——运行 recall doctor 查看" >&2
fi

# Stage the transcript NOW, while the hook is still alive and the temp file
# still exists. On any failure fall back to the original payload (the
# background upload will simply no-op or fail silently).
staged=$(printf '%s' "$input" | "$RECALL" hook-prep 2>/dev/null) || staged="$input"
[ -n "$staged" ] || staged="$input"

# Stop fires on every turn, not session end → no --final.
nohup "$RECALL" collect zcode --hook-json \
  <<<"$staged" >/dev/null 2>&1 &

exit 0
