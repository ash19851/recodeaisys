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

RECALL="${RECALL_BIN:-recall}"

# recall missing → nothing to do, never fail the agent.
command -v "$RECALL" >/dev/null 2>&1 || exit 0

# Consume stdin synchronously before backgrounding.
input=$(cat)
[ -n "$input" ] || exit 0

# SessionEnd means the session is over → --final.
nohup "$RECALL" collect kimi-code --hook-json --final \
  <<<"$input" >/dev/null 2>&1 &

exit 0
