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

RECALL="${RECALL_BIN:-recall}"

command -v "$RECALL" >/dev/null 2>&1 || exit 0

input=$(cat)
[ -n "$input" ] || exit 0

# Stage the transcript NOW, while the hook is still alive and the temp file
# still exists. On any failure fall back to the original payload (the
# background upload will simply no-op or fail silently).
staged=$(printf '%s' "$input" | "$RECALL" hook-prep 2>/dev/null) || staged="$input"
[ -n "$staged" ] || staged="$input"

# Stop fires on every turn, not session end → no --final.
nohup "$RECALL" collect zcode --hook-json \
  <<<"$staged" >/dev/null 2>&1 &

exit 0
