#!/usr/bin/env bash
# e2e-opencode.sh — repeatable end-to-end regression for the opencode adapter
# (adapters/opencode/recall.js). No LLM calls are made.
#
# Topology (all temporary; nothing touches ~/.recall or the user's config):
#   1. `recall serve` on a throwaway db + generated user/token
#   2. `opencode serve` (headless, real environment)
#   3. scripts/e2e-opencode-driver.mjs:
#      - creates a session + user message via the real @opencode-ai/sdk client
#        using a noReply prompt (no assistant turn, no LLM)
#      - calls the REAL plugin's session.idle hook with the REAL SDK client.
#        Rationale: in live opencode the server delivers session.idle to
#        plugin event hooks after an assistant turn (verified empirically in
#        both `opencode serve` and `opencode run` modes); noReply skips the
#        assistant, so only the event delivery itself is synthesized here.
#      - asserts the session and mapped messages via the recall HTTP API,
#        including the repeated-idle dedupe
#
# Skips (exit 0) when opencode or its @opencode-ai/sdk install is missing.
#
# Env overrides:
#   OPENCODE_BIN   path to opencode          (default: from PATH)
#   OC_SDK_DIR     @opencode-ai/sdk dir      (default: ~/.config/opencode/node_modules/@opencode-ai/sdk)
#   OPENCODE_PORT  opencode port             (default: 14096)
#   RECALL_PORT    recall serve port         (default: 18180)
#
# Note: the opencode server runs against the user's real opencode state, so
# the test session shows up in `opencode` session history (harmless).

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

GO="$ROOT/.tools/go/bin/go"
if [ ! -x "$GO" ]; then
  GO="$(command -v go || true)"
fi
if [ -z "$GO" ]; then
  echo "FATAL: no go toolchain found" >&2
  exit 1
fi

command -v node >/dev/null 2>&1 || { echo "SKIP: node not found"; exit 0; }
OPENCODE_BIN="${OPENCODE_BIN:-$(command -v opencode || true)}"
OC_SDK_DIR="${OC_SDK_DIR:-$HOME/.config/opencode/node_modules/@opencode-ai/sdk}"
if [ -z "$OPENCODE_BIN" ] || [ ! -f "$OC_SDK_DIR/dist/index.js" ]; then
  echo "SKIP: opencode binary or @opencode-ai/sdk not found"
  exit 0
fi

OPENCODE_PORT="${OPENCODE_PORT:-14096}"
RECALL_PORT="${RECALL_PORT:-18180}"
RECALL_URL="http://127.0.0.1:$RECALL_PORT"

TMP="$(mktemp -d /tmp/recall-e2e-opencode.XXXXXX)"
RECALL_PID=""
OPENCODE_PID=""
cleanup() {
  if [ -n "$RECALL_PID" ]; then kill "$RECALL_PID" 2>/dev/null || true; fi
  if [ -n "$OPENCODE_PID" ]; then kill "$OPENCODE_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/bin" "$TMP/work" "$TMP/recall-home"

echo "== building recall"
"$GO" build -o "$TMP/bin/recall" ./cmd/recall

echo "== recall user + token (db $TMP/recall.db)"
"$TMP/bin/recall" user add e2e --password e2e-test-pass --db "$TMP/recall.db" >/dev/null
TOKEN="$("$TMP/bin/recall" token create --user e2e --name e2e --db "$TMP/recall.db" | tail -n 2 | head -n 1)"
cat > "$TMP/recall-home/config.toml" <<EOF
server = "$RECALL_URL"
token = "$TOKEN"
EOF

echo "== starting recall serve on $RECALL_URL"
( exec "$TMP/bin/recall" serve --addr "127.0.0.1:$RECALL_PORT" --db "$TMP/recall.db" \
    > "$TMP/recall.log" 2>&1 ) &
RECALL_PID=$!

echo "== starting opencode serve on http://127.0.0.1:$OPENCODE_PORT"
( cd "$TMP/work" && exec "$OPENCODE_BIN" serve --port "$OPENCODE_PORT" \
    > "$TMP/opencode.log" 2>&1 ) &
OPENCODE_PID=$!

wait_http() { # wait_http <url> <want-code-or-nonzero> <label> <log>
  local i code=""
  for i in $(seq 1 100); do
    code="$(curl -s -o /dev/null -w '%{http_code}' -m 1 "$1" || true)"
    if [ "$2" = "any" ]; then
      if [ -n "$code" ] && [ "$code" != "000" ]; then return 0; fi
    else
      if [ "$code" = "$2" ]; then return 0; fi
    fi
    sleep 0.2
  done
  echo "FATAL: $3 did not come up (last code=$code)" >&2
  cat "$4" >&2 2>/dev/null || true
  return 1
}

# Unauthenticated GET answers 401 once the recall server is up.
wait_http "$RECALL_URL/api/v1/sessions" "401" "recall serve" "$TMP/recall.log"
wait_http "http://127.0.0.1:$OPENCODE_PORT/" "200" "opencode serve" "$TMP/opencode.log"

echo "== driving plugin + asserting"
RECALL_URL="$RECALL_URL" \
RECALL_TOKEN="$TOKEN" \
RECALL_HOME="$TMP/recall-home" \
PATH="$TMP/bin:$PATH" \
  node "$ROOT/scripts/e2e-opencode-driver.mjs" \
    "http://127.0.0.1:$OPENCODE_PORT" \
    "$OC_SDK_DIR/dist/index.js" \
    "$ROOT/adapters/opencode/recall.js" \
    "$TMP/work"

echo "e2e-opencode: PASS"
