#!/usr/bin/env bash
# recall-hook.sh — kimi-code SessionEnd hook for recordaisys.
#
# Install (see adapters/README.md):
#   chmod +x recall-hook.sh && cp recall-hook.sh ~/.local/bin/recall-kimi-hook.sh
#   ~/.kimi-code/config.toml:
#     [[hooks]]
#     event = "SessionEnd"
#     matcher = "exit|archive"
#     command = "~/.local/bin/recall-kimi-hook.sh"
#     timeout = 10
#
# kimi-code passes the hook payload (session_id, cwd, ...) as JSON on stdin.
# This script reads it fully, then uploads in the background so the agent
# never waits for us. It is fail-safe: any problem exits 0 silently.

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

# Consume stdin synchronously before backgrounding.
input=$(cat)
[ -n "$input" ] || exit 0

# Surface pending upload failures once (best-effort grep of state.json;
# never blocks the upload). recall doctor shows details.
state_file="${RECALL_HOME:-$HOME/.recall}/state.json"
if grep -q '"last_error": *"[^"]' "$state_file" 2>/dev/null; then
  echo "recall: 上次上传存在失败记录，数据可能缺失——运行 recall doctor 查看" >&2
fi

# SessionEnd means the session is over → --final.
nohup "$RECALL" collect kimi-code --hook-json --final \
  <<<"$input" >/dev/null 2>&1 &

exit 0
