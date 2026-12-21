#!/usr/bin/env bash
# Browser tests of the playground, against a stub gateway and against the real
# gateway (fake engine) in a DISPOSABLE Compose environment, once as it is by
# default and once with execution enabled. Everything that is started is removed
# on exit.
#
# Usage: scripts/playground-e2e.sh [playwright arguments, e.g. --project stub]
#   QB_PG_PROJECT       compose project      (default querybridge-pg-e2e)
#   QB_PG_DB_PORT       database port        (default 55434)
#   QB_PG_GATEWAY_PORT  gateway port         (default 18081)
#   QB_PG_E2E_PORT      first of 5 ports: the stub, three playgrounds, and the
#                       gateway that executes (default 3914)
#
# Needs Playwright's Chromium: `npx playwright install chromium` in playground/.
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"

require docker
require go
require node
require curl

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

RUN_GW_PID=""
cleanup() {
  local code=$?
  [ -n "$RUN_GW_PID" ] && kill "$RUN_GW_PID" 2>/dev/null || true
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
  -scope datasources:read -scope datasources:write -scope query:generate -scope query:execute \
  -scope schema:read -scope schema:write -scope policy:read -scope policy:write 2>/dev/null)"
chmod 644 "$QB_API_KEYS_FILE_HOST"
"${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
"${COMPOSE[@]}" up -d --build --wait --wait-timeout 180

log "a second gateway on the same metadata store, with execution enabled"
RUN_PORT=$((QB_PG_E2E_PORT + 4))
RUN_GATEWAY="http://127.0.0.1:${RUN_PORT}"
DB="127.0.0.1:${QB_FIXTURE_DB_PORT}"
SHOP_DSN="postgres://qb_readonly:${QB_DEV_READONLY_PASSWORD:-qb_dev_only_readonly}@${DB}/shop_fixture?sslmode=disable"
go build -o "$RUN_DIR/querybridge" ./cmd/querybridge
QB_HTTP_ADDR="127.0.0.1:${RUN_PORT}" QB_API_KEYS_FILE="$QB_API_KEYS_FILE_HOST" QB_EXECUTION=enabled \
  QB_METADATA_DATABASE_URL="postgres://qb_meta:${QB_DEV_META_PASSWORD:-qb_dev_only_meta}@${DB}/querybridge_meta?sslmode=disable" \
  QB_DSN_ALPHA_OUTFITTERS__SHOP="$SHOP_DSN" QB_DSN_BETA_BOOKS__SHOP="$SHOP_DSN" \
  "$RUN_DIR/querybridge" serve > "$RUN_DIR/run-gateway.log" 2>&1 &
RUN_GW_PID=$!
for _ in $(seq 1 50); do curl -fsS "$RUN_GATEWAY/readyz" >/dev/null 2>&1 && break; sleep 0.2; done
curl -fsS "$RUN_GATEWAY/readyz" >/dev/null || fail "gateway not ready: $(cat "$RUN_DIR/run-gateway.log")"

GATEWAY="http://127.0.0.1:${QB_GATEWAY_PORT}"
log "demo data (twice: the second run must change nothing)"
setup() { (cd playground && QB_GATEWAY_URL="$1" QB_API_KEY="$API_KEY" npm run --silent setup); }
for url in "$GATEWAY" "$RUN_GATEWAY"; do
  first="$(setup "$url")"
  echo "$first"
  [ "$(setup "$url")" = "$first" ] || fail "setup is not repeatable"
done

log "browser tests"
(cd playground && QB_PG_GATEWAY_URL="$GATEWAY" QB_PG_RUN_GATEWAY_URL="$RUN_GATEWAY" QB_PG_API_KEY="$API_KEY" npx playwright test "$@")

log "PLAYGROUND E2E PASSED"
