#!/usr/bin/env bash
# Browser tests of the playground, against a stub gateway and against the real
# gateway (fake engine) in a DISPOSABLE Compose environment. Everything that is
# started is removed on exit.
#
# Usage: scripts/playground-e2e.sh [playwright arguments, e.g. --project stub]
#   QB_PG_PROJECT       compose project      (default querybridge-pg-e2e)
#   QB_PG_DB_PORT       database port        (default 55434)
#   QB_PG_GATEWAY_PORT  gateway port         (default 18081)
#   QB_PG_E2E_PORT      first of 3 ports for the stub and two playgrounds (default 3914)
#
# Needs Playwright's Chromium: `npx playwright install chromium` in playground/.
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"

require docker
require go
require node

PROJECT="${QB_PG_PROJECT:-querybridge-pg-e2e}"
export QB_FIXTURE_DB_PORT="${QB_PG_DB_PORT:-55434}"
export QB_GATEWAY_PORT="${QB_PG_GATEWAY_PORT:-18081}"
export QB_PG_E2E_PORT="${QB_PG_E2E_PORT:-3914}"
export QB_ENGINE=fake

RUN_DIR="$ROOT_DIR/.local/$PROJECT"
rm -rf "$RUN_DIR"
mkdir -p "$RUN_DIR"
export QB_API_KEYS_FILE_HOST="$RUN_DIR/api-keys.json"

# An image of its own: `querybridge-gateway:dev` may be in use or being rebuilt.
IMAGE="querybridge-gateway:$PROJECT"
cat > "$RUN_DIR/image.yaml" <<EOF
services:
  migrate: { image: "$IMAGE", pull_policy: build }
  gateway: { image: "$IMAGE" }
EOF
COMPOSE=(docker compose -p "$PROJECT" -f compose.yaml -f "$RUN_DIR/image.yaml")

cleanup() {
  local code=$?
  log "teardown (removing containers, volumes and image of '$PROJECT', throwaway key)"
  "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  docker image rm "$IMAGE" >/dev/null 2>&1 || true
  rm -rf "$RUN_DIR"
  exit "$code"
}
trap cleanup EXIT

log "playground: install and build"
(cd sdk/typescript && npm ci --ignore-scripts --no-fund --no-audit && npm run build)
(cd playground && npm ci --ignore-scripts --no-fund --no-audit && npm run build)

log "the client bundle holds no key handling"
if grep -rlE 'qbk_|QB_API_KEY|QB-Tenant' playground/.next/static; then
  fail "server code reached the browser bundle"
fi
echo "ok: no trace of the SDK client or key settings in .next/static"

log "gateway: fresh environment"
API_KEY="$(go run ./cmd/querybridge keygen -keys-file "$QB_API_KEYS_FILE_HOST" -app playground_e2e \
  -tenant alpha_outfitters -tenant beta_books \
  -scope datasources:read -scope datasources:write -scope query:generate \
  -scope schema:read -scope schema:write -scope policy:read -scope policy:write 2>/dev/null)"
chmod 644 "$QB_API_KEYS_FILE_HOST"
"${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
"${COMPOSE[@]}" up -d --build --wait --wait-timeout 180

GATEWAY="http://127.0.0.1:${QB_GATEWAY_PORT}"
log "demo data (twice: the second run must change nothing)"
setup() { (cd playground && QB_GATEWAY_URL="$GATEWAY" QB_API_KEY="$API_KEY" npm run --silent setup); }
first="$(setup)"
echo "$first"
[ "$(setup)" = "$first" ] || fail "setup is not repeatable"

log "browser tests"
(cd playground && QB_PG_GATEWAY_URL="$GATEWAY" QB_PG_API_KEY="$API_KEY" npx playwright test "$@")

log "PLAYGROUND E2E PASSED"
