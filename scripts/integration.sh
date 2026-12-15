#!/usr/bin/env bash
# Integration tests against a DISPOSABLE Compose environment.
#
# Creates an isolated compose project (fresh volume), builds the gateway
# image, waits for the seeded fixture database and the gateway to be healthy,
# then runs: seed assertions, seed idempotency + guard checks, Go integration
# tests, HTTP health checks and the SDK smoke test. The environment is torn
# down (including volumes) on exit unless QB_KEEP_ENV=1.
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"

require docker
require go
require node
require curl

PROJECT="${QB_IT_PROJECT:-querybridge-it}"
export QB_FIXTURE_DB_PORT="${QB_IT_DB_PORT:-55433}"
export QB_GATEWAY_PORT="${QB_IT_GATEWAY_PORT:-18080}"
META_PW="${QB_DEV_META_PASSWORD:-qb_dev_only_meta}"
RO_PW="${QB_DEV_READONLY_PASSWORD:-qb_dev_only_readonly}"
COMPOSE=(docker compose -p "$PROJECT" -f compose.yaml)

cleanup() {
  local code=$?
  if [ "${QB_KEEP_ENV:-0}" = "1" ]; then
    echo "QB_KEEP_ENV=1: leaving compose project '$PROJECT' running"
  else
    log "teardown (removing containers and volumes of '$PROJECT')"
    "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  exit "$code"
}
trap cleanup EXIT

log "fresh environment: down -v, then up --build --wait"
"${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
"${COMPOSE[@]}" up -d --build --wait --wait-timeout 180

log "seed assertions"
fixture_psql "$PROJECT" shop_fixture -o /dev/null < fixtures/postgres/checks/seed_checks.sql

log "seed is re-runnable and deterministic"
before="$(fixture_psql "$PROJECT" shop_fixture -At -c \
  "SELECT md5(string_agg(t::text, ',' ORDER BY t::text)) FROM (SELECT * FROM shop.orders) t")"
fixture_psql "$PROJECT" shop_fixture < fixtures/postgres/sql/03_shop_schema.sql
fixture_psql "$PROJECT" shop_fixture < fixtures/postgres/sql/04_shop_seed.sql
after="$(fixture_psql "$PROJECT" shop_fixture -At -c \
  "SELECT md5(string_agg(t::text, ',' ORDER BY t::text)) FROM (SELECT * FROM shop.orders) t")"
[ "$before" = "$after" ] || fail "re-seed changed data ($before != $after)"
fixture_psql "$PROJECT" shop_fixture -o /dev/null < fixtures/postgres/checks/seed_checks.sql
echo "orders digest stable: $after"

log "seed guard refuses non-fixture databases"
if fixture_psql "$PROJECT" querybridge_meta < fixtures/postgres/sql/04_shop_seed.sql 2>/dev/null; then
  fail "seed ran against querybridge_meta"
fi
echo "ok: guard rejected querybridge_meta"

log "go integration tests"
QB_TEST_METADATA_DATABASE_URL="postgres://qb_meta:${META_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/querybridge_meta?sslmode=disable" \
QB_TEST_READONLY_DATABASE_URL="postgres://qb_readonly:${RO_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable" \
  go test -tags integration -race -count=1 -v ./test/integration/...

GATEWAY="http://127.0.0.1:${QB_GATEWAY_PORT}"
log "gateway container: /healthz and /readyz"
curl -fsS "$GATEWAY/healthz"; echo
curl -fsS "$GATEWAY/readyz"; echo
code="$(curl -s -o /dev/null -w '%{http_code}' -X POST "$GATEWAY/healthz")"
[ "$code" = "405" ] || fail "POST /healthz returned $code, want 405"
echo "ok: POST /healthz -> 405"
status="$(docker inspect --format '{{.State.Health.Status}}' "$("${COMPOSE[@]}" ps -q gateway)")"
[ "$status" = "healthy" ] || fail "gateway container health is '$status'"
echo "ok: gateway container HEALTHCHECK reports healthy"

log "sdk smoke test against gateway container"
(cd sdk/typescript && npm ci --ignore-scripts --no-fund --no-audit >/dev/null && npm run build >/dev/null \
  && QB_GATEWAY_URL="$GATEWAY" node examples/smoke.mjs)

log "readiness fails closed when the metadata store goes away"
"${COMPOSE[@]}" stop fixture-db >/dev/null
code="$(curl -s -o /dev/null -w '%{http_code}' "$GATEWAY/readyz")"
[ "$code" = "503" ] || fail "/readyz returned $code with database stopped, want 503"
curl -fsS "$GATEWAY/healthz" >/dev/null || fail "/healthz should stay live without the database"
echo "ok: /readyz -> 503, /healthz -> 200 with metadata store down"

log "integration.sh: ALL INTEGRATION CHECKS PASSED"
