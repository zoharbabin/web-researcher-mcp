#!/usr/bin/env bash
# conformance.sh — run the official MCP conformance suite against the real
# binary over HTTP, with the known-failures baseline.
#
#   scripts/conformance.sh                 # defaults below
#   CONFORMANCE_VERSION=0.2.0-alpha.13 scripts/conformance.sh
#
# Needs: go, node (npx), python3, curl. Network is needed once to fetch the
# pinned npm package. The package runs from an empty temp directory, never from
# the repo tree.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# Pin the exact version: this package is code we execute in CI (supply chain).
VERSION="${CONFORMANCE_VERSION:-0.2.0-alpha.12}"
REQUIREMENTS="${CONFORMANCE_REQUIREMENTS:-2026-07-28}"
BASELINE="${CONFORMANCE_BASELINE:-$ROOT/conformance-baseline.yml}"

WORK="$(mktemp -d)"
SERVER_PID=""
cleanup() {
  [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

PORT="${CONFORMANCE_PORT:-$(python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')}"

echo "=== build"
(cd "$ROOT" && go build -o "$WORK/web-researcher-mcp" ./cmd/web-researcher-mcp)

echo "=== start server on :$PORT"
PORT="$PORT" CHROME_PATH=disabled "$WORK/web-researcher-mcp" >"$WORK/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 50); do
  if curl -fsS "http://127.0.0.1:$PORT/health/ready" >/dev/null 2>&1; then break; fi
  kill -0 "$SERVER_PID" 2>/dev/null || { echo "server exited early:"; cat "$WORK/server.log"; exit 1; }
  sleep 0.2
done

echo "=== conformance@$VERSION --requirements $REQUIREMENTS"
mkdir -p "$WORK/run"
status=0
(cd "$WORK/run" && npx --yes "@modelcontextprotocol/conformance@$VERSION" server \
  --url "http://127.0.0.1:$PORT/mcp" \
  --requirements "$REQUIREMENTS" \
  --expected-failures "$BASELINE" \
  --output-dir "$WORK/results") || status=$?

echo "=== check that baselined failures are only missing fixtures"
python3 -I "$ROOT/scripts/conformance_check.py" "$WORK/results" || status=$?

if [ "$status" -ne 0 ]; then
  echo "conformance FAILED (exit $status)"
  exit "$status"
fi
echo "conformance OK"
