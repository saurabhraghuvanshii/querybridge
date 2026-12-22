#!/usr/bin/env bash
# Integration tests against a DISPOSABLE Compose environment.
#
# Creates an isolated compose project (fresh volume), builds the gateway
# image, waits for the seeded fixture databases and the gateway to be healthy,
# then runs: seed assertions, seed idempotency + guard checks, migration
# checks, Go integration tests, HTTP health and /v1 checks, the SDK smoke test
# and the example host integration against the fake gateway, the model engine
# (scripted fake provider) against the real metadata store, query execution
# with its audit trail, a question answered with rows, an analysis in several
# steps, telemetry, limits and the circuit breaker, the embedded example, the MCP
# server with three kinds of datasource, persistence across a gateway restart, and fail-closed readiness. The
# environment (and its throwaway API key) is removed on exit unless
# QB_KEEP_ENV=1.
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
PG_PW="${QB_DEV_POSTGRES_PASSWORD:-qb_dev_only_postgres}"
MONGO_PW="${QB_DEV_MONGO_ROOT_PASSWORD:-qb_dev_only_mongo}"
COMPOSE=(docker compose -p "$PROJECT" -f compose.yaml --profile mongo)

# Throwaway API key for this run only (never the developer's .local key).
IT_DIR="$ROOT_DIR/.local/it-$PROJECT"
rm -rf "$IT_DIR"
mkdir -p "$IT_DIR"
export QB_API_KEYS_FILE_HOST="$IT_DIR/api-keys.json"
export QB_ENGINE=fake

MODEL_GW_PID="" COLLECTOR_PID=""
cleanup() {
  local code=$?
  [ -n "$COLLECTOR_PID" ] && kill "$COLLECTOR_PID" 2>/dev/null || true
  [ -n "$MODEL_GW_PID" ] && kill "$MODEL_GW_PID" 2>/dev/null || true
  if [ "${QB_KEEP_ENV:-0}" = "1" ]; then
    echo "QB_KEEP_ENV=1: leaving compose project '$PROJECT' running (key in $IT_DIR)"
  else
    log "teardown (removing containers and volumes of '$PROJECT', throwaway key)"
    "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
    rm -rf "$IT_DIR"
  fi
  exit "$code"
}
trap cleanup EXIT

log "throwaway API key"
API_KEY="$(go run ./cmd/querybridge keygen -keys-file "$QB_API_KEYS_FILE_HOST" -app it_host \
  -tenant alpha_outfitters -tenant beta_books \
  -scope datasources:read -scope datasources:write -scope query:generate -scope query:execute -scope analysis:run \
  -scope schema:read -scope schema:write -scope policy:read -scope policy:write 2>/dev/null)"
chmod 644 "$QB_API_KEYS_FILE_HOST"
echo "key id: $(echo "$API_KEY" | cut -c5-20)"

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

log "migrations applied by the one-shot migrate service"
migrate_exit="$(docker inspect --format '{{.State.ExitCode}}' "$("${COMPOSE[@]}" ps -aq migrate)")"
[ "$migrate_exit" = "0" ] || fail "migrate service exited with $migrate_exit"
"${COMPOSE[@]}" logs --no-log-prefix migrate | tail -1
fixture_psql "$PROJECT" querybridge_meta -At -c "SELECT version, name FROM qb_meta.schema_migrations ORDER BY version"
"${COMPOSE[@]}" run --rm --no-deps migrate | tail -1 # second run must apply nothing

log "go integration tests"
QB_TEST_METADATA_DATABASE_URL="postgres://qb_meta:${META_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/querybridge_meta?sslmode=disable" \
QB_TEST_READONLY_DATABASE_URL="postgres://qb_readonly:${RO_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable" \
QB_TEST_ADMIN_DATABASE_URL="postgres://postgres:${PG_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable" \
QB_TEST_MONGO_EXEC="${COMPOSE[*]} exec -T fixture-mongo" \
QB_TEST_MONGO_ROOT_PASSWORD="$MONGO_PW" QB_TEST_MONGO_READONLY_PASSWORD="$RO_PW" \
  go test -tags integration -race -count=1 -v ./test/integration/... ${QB_IT_GO_TEST_ARGS:-}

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

log "gateway container: /v1 identity checks"
v1() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
code="$(v1 "$GATEWAY/v1/whoami")"
[ "$code" = "401" ] || fail "/v1/whoami without key returned $code, want 401"
code="$(v1 -H "Authorization: Bearer $API_KEY" -H "QB-Tenant: gamma_gadgets" -H "QB-Subject: it" "$GATEWAY/v1/whoami")"
[ "$code" = "403" ] || fail "/v1/whoami with spoofed tenant returned $code, want 403"
curl -fsS -H "Authorization: Bearer $API_KEY" -H "QB-Tenant: alpha_outfitters" -H "QB-Subject: it" "$GATEWAY/v1/whoami"; echo
echo "ok: missing key -> 401, spoofed tenant -> 403, valid principal -> 200"

log "sdk smoke test against gateway container"
(cd sdk/typescript && npm ci --ignore-scripts --no-fund --no-audit >/dev/null && npm run build >/dev/null \
  && QB_GATEWAY_URL="$GATEWAY" node examples/smoke.mjs)

log "example host integration (SDK) against the fake gateway"
(cd sdk/typescript && QB_GATEWAY_URL="$GATEWAY" QB_API_KEY="$API_KEY" node examples/host-integration.mjs)

log "schema discovery (phase 03): gateway-side discover and CLI introspect + upload"
hdr=(-H "Authorization: Bearer $API_KEY" -H "QB-Tenant: alpha_outfitters" -H "QB-Subject: it" -H "Content-Type: application/json")
json_field() { node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const v=process.argv[1].split(".").reduce((o,k)=>o[k],JSON.parse(s));console.log(v)})' "$1"; }
DS_ID="$(curl -fsS "${hdr[@]}" -X POST "$GATEWAY/v1/datasources" \
  -d '{"name":"shop-schema-it","kind":"postgresql","introspection_credential_ref":"env:QB_DSN_ALPHA_OUTFITTERS__SHOP"}' | json_field id)"
discover="$(curl -fsS -w '\n%{http_code}' "${hdr[@]}" -X POST "$GATEWAY/v1/datasources/$DS_ID/schema/discover" -d '{"schemas":["shop"]}')"
[ "$(echo "$discover" | tail -1)" = "201" ] || fail "discover returned $(echo "$discover" | tail -1)"
GW_SHA="$(echo "$discover" | head -1 | json_field snapshot.content_sha256)"
echo "gateway discover: version 1, $(echo "$discover" | head -1 | json_field snapshot.resource_count) resources, sha $GW_SHA"
upload="$(QB_INTROSPECT_DSN="postgres://qb_readonly:${RO_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable" \
  QB_API_KEY="$API_KEY" go run ./cmd/querybridge introspect -schema shop -upload -gateway "$GATEWAY" \
  -datasource "$DS_ID" -tenant alpha_outfitters -subject it-cli)"
[ "$(echo "$upload" | json_field created)" = "false" ] || fail "CLI upload of the same schema created a new version"
[ "$(echo "$upload" | json_field snapshot.content_sha256)" = "$GW_SHA" ] || fail "CLI and gateway content hashes differ"
echo "ok: CLI introspect + upload matches gateway discovery (no new version)"
eff_count="$(curl -fsS "${hdr[@]}" "$GATEWAY/v1/datasources/$DS_ID/schema" | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>console.log(JSON.parse(s).resources.length))')"
[ "$eff_count" = "6" ] || fail "effective schema has $eff_count resources, want 6"
code="$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $API_KEY" -H "QB-Tenant: beta_books" -H "QB-Subject: it" \
  "$GATEWAY/v1/datasources/$DS_ID/schema")"
[ "$code" = "404" ] || fail "beta reading alpha's schema returned $code, want 404"
echo "ok: effective schema has 6 resources; other tenant -> 404"

log "compiler (phase 05): gateway validates and compiles qb.ir/v1 for the discovered schema"
curl -fsS "${hdr[@]}" -X PATCH "$GATEWAY/v1/datasources/$DS_ID" -d '{"tenant_column":"tenant_id"}' >/dev/null
val="$(curl -fsS "${hdr[@]}" -X POST "$GATEWAY/v1/queries/validate" -d '{"datasource_id":"'"$DS_ID"'","ir":{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}],"where":{"op":"exists","path":[{"relationship":"shop.refunds.refunds_tenant_id_order_id_fkey","direction":"reverse"}]}}}')"
[ "$(echo "$val" | json_field valid)" = "true" ] || fail "validate: $val"
echo "$val" | json_field query.text | grep -q 'EXISTS (SELECT 1 FROM "shop"."refunds"' || fail "no EXISTS in compiled query: $val"
[ "$(echo "$val" | json_field query.parameters.0.value)" = "alpha_outfitters" ] || fail "tenant not bound as \$1: $val"
echo "compiled: $(echo "$val" | json_field query.text)"
smuggle="$(curl -fsS "${hdr[@]}" -X POST "$GATEWAY/v1/queries/validate" -d '{"datasource_id":"'"$DS_ID"'","ir":{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"tenant_id":"beta_books"}}')"
[ "$(echo "$smuggle" | json_field valid)" = "false" ] && echo "$smuggle" | grep -q forbidden_field || fail "smuggled tenant accepted: $smuggle"
echo "ok: generate/validate compile against the registered schema; tenant bound as \$1; smuggled tenant -> forbidden_field"

log "intent pipeline (phase 06): model engine with the scripted fake provider (no model, no network)"
MODEL_PORT="${QB_IT_MODEL_PORT:-18081}"
MODEL_GW="http://127.0.0.1:${MODEL_PORT}"
go build -o "$IT_DIR/querybridge" ./cmd/querybridge
QB_HTTP_ADDR="127.0.0.1:${MODEL_PORT}" QB_API_KEYS_FILE="$QB_API_KEYS_FILE_HOST" \
  QB_METADATA_DATABASE_URL="postgres://qb_meta:${META_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/querybridge_meta?sslmode=disable" \
  QB_ENGINE=model QB_LLM_PROVIDER=fake QB_LLM_FAKE_SCRIPT="$ROOT_DIR/test/integration/testdata/fake_model_script.json" \
  QB_LLM_TIMEOUT=10s QB_LLM_ATTEMPT_TIMEOUT=5s \
  "$IT_DIR/querybridge" serve > "$IT_DIR/model-gateway.log" 2>&1 &
MODEL_GW_PID=$!
for _ in $(seq 1 50); do curl -fsS "$MODEL_GW/readyz" >/dev/null 2>&1 && break; sleep 0.2; done
curl -fsS "$MODEL_GW/readyz" >/dev/null || fail "model gateway not ready: $(cat "$IT_DIR/model-gateway.log")"
gen() { curl -s -w '\n%{http_code}' "${hdr[@]}" -X POST "$MODEL_GW/v1/queries/generate" -d '{"datasource_id":"'"$DS_ID"'","question":"'"$1"'"}'; }
out="$(gen "shipped orders this month")"
[ "$(echo "$out" | tail -1)" = "200" ] || fail "generate: $out"
body="$(echo "$out" | head -1)"
[ "$(echo "$body" | json_field engine)" = "model" ] && [ "$(echo "$body" | json_field simulated)" = "true" ] \
  && [ "$(echo "$body" | json_field generation.prompt_version)" = "intent/v4" ] \
  && [ "$(echo "$body" | json_field query.parameters.0.value)" = "alpha_outfitters" ] || fail "generate body: $body"
echo "ok: 200, $(echo "$body" | json_field generation.calls) call(s); compiled: $(echo "$body" | json_field query.text | tr '\n' ' ')"
out="$(gen "discount codes on orders")"
[ "$(echo "$out" | tail -1)" = "200" ] && [ "$(echo "$out" | head -1 | json_field generation.repairs)" = "1" ] \
  || fail "invented field not repaired: $out"
echo "ok: invented field fed back and repaired (repairs=1)"
out="$(gen "total revenue")"
[ "$(echo "$out" | tail -1)" = "200" ] && [ "$(echo "$out" | head -1 | json_field status)" = "clarification_needed" ] \
  || fail "clarification: $out"
echo "ok: clarification_needed: $(echo "$out" | head -1 | json_field clarification.question)"
out="$(gen "delete every order")"
[ "$(echo "$out" | tail -1)" = "422" ] && echo "$out" | grep -q question_unsupported || fail "unsupported: $out"
out="$(gen "show me everything")"
[ "$(echo "$out" | tail -1)" = "502" ] && echo "$out" | grep -q generation_failed || fail "smuggled SQL: $out"
echo "$out" | grep -q "1=1" && fail "rejected IR leaked: $out"
echo "ok: write request -> 422 question_unsupported; smuggled SQL after repairs -> 502 generation_failed (nothing leaked)"
grep -q '"outcome":"repairs_exhausted"' "$IT_DIR/model-gateway.log" || grep -q 'outcome=repairs_exhausted' "$IT_DIR/model-gateway.log" \
  || fail "model gateway did not log the outcome"
grep -q "shipped orders this month\|discount codes on orders" "$IT_DIR/model-gateway.log" && fail "question text found in gateway logs"
echo "ok: outcomes logged; question text not logged"
kill "$MODEL_GW_PID"; wait "$MODEL_GW_PID" 2>/dev/null || true; MODEL_GW_PID=""

log "retrieval (phase 07): vocabulary, pgvector search index and schema selection (offline embedder)"
v1ds="$MODEL_GW/v1/datasources/$DS_ID"
start_model_gw() { # extra environment as arguments
  env QB_HTTP_ADDR="127.0.0.1:${MODEL_PORT}" QB_API_KEYS_FILE="$QB_API_KEYS_FILE_HOST" \
    QB_METADATA_DATABASE_URL="postgres://qb_meta:${META_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/querybridge_meta?sslmode=disable" \
    QB_ENGINE=model QB_LLM_PROVIDER=fake QB_LLM_FAKE_SCRIPT="$ROOT_DIR/test/integration/testdata/fake_model_script.json" \
    QB_LLM_TIMEOUT=10s QB_LLM_ATTEMPT_TIMEOUT=5s QB_RETRIEVAL=always QB_RETRIEVAL_MAX_RESOURCES=2 "$@" \
    "$IT_DIR/querybridge" serve > "$IT_DIR/model-gateway.log" 2>&1 &
  MODEL_GW_PID=$!
  for _ in $(seq 1 50); do curl -fsS "$MODEL_GW/readyz" >/dev/null 2>&1 && return; sleep 0.2; done
  fail "model gateway not ready: $(cat "$IT_DIR/model-gateway.log")"
}
stop_model_gw() { kill "$MODEL_GW_PID"; wait "$MODEL_GW_PID" 2>/dev/null || true; MODEL_GW_PID=""; }
code="$(curl -s -o /dev/null -w '%{http_code}' "${hdr[@]}" "$GATEWAY/v1/datasources/$DS_ID/search-index")"
[ "$code" = "503" ] || fail "search index without embedding provider returned $code, want 503"
start_model_gw QB_EMBED_PROVIDER=local
voc="$(curl -fsS "${hdr[@]}" -X PUT "$v1ds/vocabulary" -d '{"revision":0,"terms":[{"resource":"shop.orders","column":"status","value":"cancelled","aliases":["called off"]},{"resource":"shop.orders","column":"status","value":"teleported"}]}')"
[ "$(echo "$voc" | json_field revision)" = "1" ] && [ "$(echo "$voc" | json_field issues.0.path)" = "terms[1]" ] || fail "vocabulary: $voc"
idx="$(curl -fsS "${hdr[@]}" -X POST "$v1ds/search-index/refresh")"
[ "$(echo "$idx" | json_field status)" = "ready" ] || fail "refresh: $idx"
[ "$(curl -fsS "${hdr[@]}" -X POST "$v1ds/search-index/refresh" | json_field computed)" = "0" ] || fail "second refresh recomputed embeddings"
echo "ok: $(echo "$idx" | json_field chunks) chunks embedded with $(echo "$idx" | json_field embedder); second refresh computed 0; term for a missing enum label reported"
out="$(gen "purchases that were called off")"; body="$(echo "$out" | head -1)"
[ "$(echo "$out" | tail -1)" = "200" ] && [ "$(echo "$body" | json_field generation.retrieval.schema_scope)" = "selected" ] \
  && [ "$(echo "$body" | json_field generation.retrieval.method)" = "hybrid" ] \
  && [ "$(echo "$body" | json_field generation.retrieval.vocabulary.0.match)" = "alias" ] \
  && echo "$body" | grep -q '"value":"cancelled"' || fail "retrieval: $out"
echo "ok: 'called off' -> $(echo "$body" | json_field generation.retrieval.vocabulary.0.id) (cancelled); model saw $(echo "$body" | json_field generation.retrieval.resources)"
code="$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $API_KEY" -H "QB-Tenant: beta_books" -H "QB-Subject: it" "$v1ds/search-index")"
[ "$code" = "404" ] || fail "beta reading alpha's search index returned $code, want 404"
stop_model_gw
start_model_gw QB_EMBED_PROVIDER=openai QB_EMBED_MODEL=none QB_EMBED_DIMENSIONS=8 QB_EMBED_BASE_URL=http://127.0.0.1:1/v1
out="$(gen "purchases that were called off")"
[ "$(echo "$out" | tail -1)" = "200" ] && echo "$out" | grep -q retrieval_degraded && echo "$out" | grep -q '"method":"lexical"' \
  || fail "embedding outage: $out"
out="$(curl -s -w '\n%{http_code}' "${hdr[@]}" -X POST "$v1ds/search-index/refresh")"
[ "$(echo "$out" | tail -1)" = "502" ] && echo "$out" | grep -q embedding_failed || fail "refresh during outage: $out"
[ "$(fixture_psql "$PROJECT" querybridge_meta -At -c "SELECT count(DISTINCT embedder) FROM qb_meta.search_indexes WHERE datasource_id = '$DS_ID' AND embedder LIKE 'local:%'")" = "1" ] \
  || fail "failed refresh replaced the published index"
grep -q "called off" "$IT_DIR/model-gateway.log" && fail "question text found in gateway logs"
stop_model_gw
echo "ok: embedding outage -> lexical answer with retrieval_degraded; refresh -> 502 embedding_failed, published index kept"

log "graph (phase 08): connecting tables and join routes"
start_model_gw QB_RETRIEVAL_MAX_RESOURCES=3
out="$(gen "refund totals by customers tier")"; body="$(echo "$out" | head -1)"
# The scripted reply is keyed on the join route, so 200 proves the model was given it.
[ "$(echo "$out" | tail -1)" = "200" ] && echo "$body" | json_field generation.retrieval.resources | grep -q "shop.orders" \
  && echo "$body" | json_field query.text | grep -q 'sum(t0."amount")' || fail "graph: $out"
echo "$body" | grep -q ambiguous_join && fail "single foreign key reported as ambiguous: $body"
echo "ok: refunds joined to customers through orders; model saw $(echo "$body" | json_field generation.retrieval.resources)"
echo "compiled: $(echo "$body" | json_field query.text | tr '\n' ' ')"
curl -fsS "${hdr[@]}" -X PUT "$v1ds/schema/overrides" -d '{"revision":0,"overrides":{"resources":{"shop.orders":{"hidden":true}}}}' >/dev/null
out="$(gen "refund totals by customers tier")"
[ "$(echo "$out" | tail -1)" = "502" ] || fail "route through a hidden table was offered: $out"
curl -fsS "${hdr[@]}" -X PUT "$v1ds/schema/overrides" -d '{"revision":1,"overrides":{}}' >/dev/null
stop_model_gw
echo "ok: with orders hidden there is no route, and nothing is returned"

log "typed IR (phase 04): offline validation against a freshly introspected snapshot"
IR_TMP="$(mktemp -d)"
QB_INTROSPECT_DSN="postgres://qb_readonly:${RO_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable" \
  go run ./cmd/querybridge introspect -schema shop -out "$IR_TMP/shop.json"
for plan in internal/ir/testdata/valid/*.json; do
  go run ./cmd/querybridge ir validate -schema "$IR_TMP/shop.json" "$plan" > "$IR_TMP/out.json" \
    || fail "ir validate rejected $plan"
  [ "$(json_field valid < "$IR_TMP/out.json")" = "true" ] || fail "ir validate: $plan not valid"
done
echo "ok: $(ls internal/ir/testdata/valid/*.json | wc -l) corpus plans valid against the live snapshot"
if echo '{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}],"where":{"op":"raw","sql":"1=1"}}' \
  | go run ./cmd/querybridge ir validate -schema "$IR_TMP/shop.json" - > "$IR_TMP/bad.json"; then
  fail "ir validate accepted a raw expression"
fi
grep -q '"raw_expression_rejected"' "$IR_TMP/bad.json" && grep -q '"unsupported_operator"' "$IR_TMP/bad.json" \
  || fail "raw expression not reported: $(cat "$IR_TMP/bad.json")"
echo "ok: raw expression rejected (unsupported_operator, raw_expression_rejected), exit status non-zero"
rm -rf "$IR_TMP"

log "adapters (phase 09): the same IR for PostgreSQL, MongoDB and EFL"
kinds="$(curl -fsS "${hdr[@]}" "$GATEWAY/v1/adapters" | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>console.log(JSON.parse(s).items.map(a=>a.kind).join(",")))')"
[ "$kinds" = "efl,mongodb,postgresql" ] || fail "adapters: $kinds"
rows_ir='{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}},{"field":{"column":"status"}}],"where":{"op":"eq","field":{"column":"status"},"value":"paid"},"order_by":[{"field":{"column":"id"}}]}'
sum_ir='{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"aggregates":[{"fn":"sum","field":{"column":"total_amount"},"as":"total"}]}'
for kind in postgresql mongodb efl; do
  id="$DS_ID"
  if [ "$kind" != postgresql ]; then
    id="$(curl -fsS "${hdr[@]}" -X POST "$GATEWAY/v1/datasources" -d '{"name":"shop-'"$kind"'-it","kind":"'"$kind"'","tenant_column":"tenant_id"}' | json_field id)"
    curl -fsS "${hdr[@]}" -X POST "$GATEWAY/v1/datasources/$id/schema/snapshots" --data-binary @test/integration/testdata/shop_schema.golden.json >/dev/null
    code="$(curl -s -o /dev/null -w '%{http_code}' "${hdr[@]}" -X POST "$GATEWAY/v1/datasources/$id/schema/discover" -d '{"schemas":["shop"]}')"
    [ "$code" = "409" ] || fail "$kind: discover returned $code, want 409"
  fi
  res="$(curl -fsS "${hdr[@]}" -X POST "$GATEWAY/v1/queries/validate" -d '{"datasource_id":"'"$id"'","ir":'"$rows_ir"'}')"
  [ "$(echo "$res" | json_field valid)" = "true" ] && [ "$(echo "$res" | json_field query.parameters.0.value)" = "alpha_outfitters" ] \
    && [ "$(echo "$res" | json_field query.parameters.1.value)" = "paid" ] || fail "$kind: $res"
  text="$(echo "$res" | json_field query.text)"
  case "$text" in *paid*|*alpha_outfitters*) fail "$kind: value in query text: $text" ;; esac
  echo "$(echo "$res" | json_field query.dialect): $text"
  res="$(curl -fsS "${hdr[@]}" -X POST "$GATEWAY/v1/queries/validate" -d '{"datasource_id":"'"$id"'","ir":'"$sum_ir"'}')"
  if [ "$kind" = efl ]; then
    [ "$(echo "$res" | json_field valid)" = "false" ] && [ "$(echo "$res" | json_field issues.0.code)" = "unsupported_by_adapter" ] \
      && [ "$(echo "$res" | json_field query)" = "undefined" -o "$(echo "$res" | json_field query)" = "null" ] || fail "efl accepted an aggregate: $res"
    echo "efl aggregate refused: $(echo "$res" | json_field issues.0.message)"
  else
    [ "$(echo "$res" | json_field valid)" = "true" ] || fail "$kind aggregate: $res"
  fi
done
code="$(curl -s -o /dev/null -w '%{http_code}' "${hdr[@]}" -X POST "$GATEWAY/v1/datasources" -d '{"name":"nope","kind":"oracle"}')"
[ "$code" = "400" ] || fail "unknown kind returned $code, want 400"
cli="$(echo "$rows_ir" | go run ./cmd/querybridge ir compile -adapter efl -schema test/integration/testdata/shop_schema.golden.json -tenant-column tenant_id -tenant alpha_outfitters -)"
[ "$(echo "$cli" | json_field query.text)" = "$text" ] || fail "CLI and gateway compile differently: $cli"
echo "ok: one IR, three languages; aggregate refused by efl; unknown kind -> 400; CLI output equals the gateway's"

log "policy (phase 10): roles, rows, stale plans and what the caller may read"
v1="$GATEWAY/v1"
status_of() { curl -s -o "$IT_DIR/body.json" -w '%{http_code}' "$@"; }
val() { # role subject ir
  curl -fsS "${hdr[@]}" -H "QB-Roles: $1" -H "QB-Subject: $2" -X POST "$v1/queries/validate" -d '{"datasource_id":"'"$DS_ID"'","ir":'"$3"'}'
}
plan='{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}]}'
hdr=(-H "Authorization: Bearer $API_KEY" -H "QB-Tenant: alpha_outfitters" -H "Content-Type: application/json")
echo "$(val analyst ann "$plan")" | grep -q '"no_policy"' || fail "no warning without a policy"
code="$(status_of "${hdr[@]}" -H "QB-Subject: ann" -X POST "$v1/queries/execute" -d '{"datasource_id":"'"$DS_ID"'","ir":'"$plan"'}')"
[ "$code" = "403" ] && grep -q '"policy_required"' "$IT_DIR/body.json" || fail "execute without a policy: $code $(cat "$IT_DIR/body.json")"
policy='{"format":"qb.policy/v1","limits":{"max_rows":20},"rules":[
  {"id":"analysts","roles":["analyst"],"resources":{"shop.orders":{"columns":["id","status","customer_id"]}}},
  {"id":"support","roles":["support"],"resources":{"shop.orders":{"columns":["id","status"],"rows":{"op":"eq","field":{"column":"status"},"value":"pending"}}}}]}'
put="$(curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X PUT "$v1/datasources/$DS_ID/policy" -d '{"revision":0,"policy":'"$policy"'}')"
[ "$(echo "$put" | json_field revision)" = "1" ] && [ "$(echo "$put" | json_field issues.length)" = "0" ] || fail "put policy: $put"
res="$(val analyst ann "$plan")"
[ "$(echo "$res" | json_field valid)" = "true" ] && [ "$(echo "$res" | json_field policy.revision)" = "1" ] || fail "analyst: $res"
plan_id="$(echo "$res" | json_field plan_id)"
res="$(val support sam "$plan")"
echo "$res" | json_field query.text | grep -q '"status" = ' && echo "$res" | grep -q '"value":"pending"' && echo "$res" | grep -q '"rows_restricted"' \
  || fail "support sees all rows: $res"
echo "support compiles to: $(echo "$res" | json_field query.text | tr '\n' ' ')"
secret='{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"total_amount"}}]}'
join='{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"email"}}]}'
[ "$(val analyst ann "$secret" | json_field issues.0.code)" = "unknown_column" ] || fail "forbidden column: $(val analyst ann "$secret")"
[ "$(val analyst ann "$join" | json_field issues.0.code)" = "unknown_relationship" ] || fail "forbidden join: $(val analyst ann "$join")"
[ "$(val "" ann "$plan" | json_field valid)" = "false" ] || fail "a caller without a role was answered"
[ "$(val analyst ann "${plan/\"limit\":5/\"limit\":21}" | json_field issues.0.code)" = "policy_limit_exceeded" ] || fail "row limit not enforced"
visible="$(curl -fsS "${hdr[@]}" -H "QB-Subject: ann" -H "QB-Roles: support" "$v1/datasources/$DS_ID/schema")"
# Only names are compared: descriptions are free text, and the one of
# shop.orders mentions total_amount (threat model, known gaps after phase 10).
cols="$(echo "$visible" | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>console.log(JSON.parse(s).resources.map(r=>r.id+":"+r.columns.map(c=>c.name).sort()).join(";")))')"
[ "$cols" = "shop.orders:id,status,tenant_id" ] || fail "schema shows other columns than the policy: $cols"
echo "ok: rows added for support; forbidden column, join, role-less caller and row limit refused; schema shows 1 table"
execute() { status_of "${hdr[@]}" -H "QB-Roles: $1" -H "QB-Subject: $2" -X POST "$v1/queries/execute" -d '{"datasource_id":"'"$DS_ID"'","plan_id":"'"$plan_id"'","ir":'"$plan"'}'; }
[ "$(execute analyst ann)" = "403" ] && grep -q '"execution_disabled"' "$IT_DIR/body.json" || fail "authorized plan: $(cat "$IT_DIR/body.json")"
[ "$(execute analyst bob)" = "409" ] && grep -q '"plan_changed"' "$IT_DIR/body.json" || fail "someone else's plan: $(cat "$IT_DIR/body.json")"
curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X PUT "$v1/datasources/$DS_ID/policy" -d '{"revision":1,"policy":{"format":"qb.policy/v1","rules":[
  {"id":"analysts","roles":["analyst"],"resources":{"shop.orders":{"columns":["id"]}}}]}}' >/dev/null
[ "$(execute analyst ann)" = "409" ] && grep -q '"plan_changed"' "$IT_DIR/body.json" || fail "plan of an old policy: $(cat "$IT_DIR/body.json")"
curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X PUT "$v1/datasources/$DS_ID/policy" -d '{"revision":2,"policy":{"format":"qb.policy/v1","rules":[]}}' >/dev/null
[ "$(execute analyst ann)" = "422" ] || fail "revoked access: $(cat "$IT_DIR/body.json")"
echo "ok: plan accepted for its owner only; stale after a policy change (409); refused after revocation (422)"
APP_KEY="$(go run ./cmd/querybridge keygen -keys-file "$IT_DIR/strict-keys.json" -app strict_host -tenant alpha_outfitters \
  -scope datasources:read -scope datasources:write -scope query:generate -scope schema:read -scope schema:write 2>/dev/null)"
QB_API_KEYS_FILE_HOST="$IT_DIR/strict-keys.json" start_model_gw QB_REQUIRE_POLICY=true
app=(-H "Authorization: Bearer $APP_KEY" -H "QB-Tenant: alpha_outfitters" -H "QB-Subject: ann" -H "Content-Type: application/json")
new_ds="$(curl -fsS "${app[@]}" -X POST "$MODEL_GW/v1/datasources" -d '{"name":"strict-it","kind":"postgresql","tenant_column":"tenant_id"}' | json_field id)"
curl -fsS "${app[@]}" -X POST "$MODEL_GW/v1/datasources/$new_ds/schema/snapshots" --data-binary @test/integration/testdata/shop_schema.golden.json >/dev/null
for req in "queries/validate|{\"datasource_id\":\"$new_ds\",\"ir\":$plan}" "queries/generate|{\"datasource_id\":\"$new_ds\",\"question\":\"shipped orders this month\"}"; do
  code="$(status_of "${app[@]}" -X POST "$MODEL_GW/v1/${req%%|*}" -d "${req#*|}")"
  [ "$code" = "403" ] && grep -q '"policy_required"' "$IT_DIR/body.json" || fail "strict ${req%%|*}: $code $(cat "$IT_DIR/body.json")"
done
code="$(status_of "${app[@]}" "$MODEL_GW/v1/datasources/$new_ds/schema/snapshots/1")"
[ "$code" = "403" ] || fail "raw snapshot readable without policy:read: $code"
code="$(status_of "${app[@]}" -X PUT "$MODEL_GW/v1/datasources/$new_ds/policy" -d '{"revision":0,"policy":{"format":"qb.policy/v1","rules":[]}}')"
[ "$code" = "403" ] || fail "policy written without policy:write: $code"
stop_model_gw
echo "ok: QB_REQUIRE_POLICY=true refuses validate and generate; an ordinary key can neither read raw metadata nor write a policy"
export QB_INTROSPECT_DSN="postgres://qb_readonly:${RO_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable"
role="$("$IT_DIR/querybridge" pg check-role -schema shop)" || fail "qb_readonly reported as unsafe: $role"
"$IT_DIR/querybridge" pg check-role -schema shop -strict >/dev/null 2>&1 && fail "-strict accepted tables without row-level security"
QB_INTROSPECT_DSN="postgres://postgres:${PG_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable" \
  "$IT_DIR/querybridge" pg check-role -schema shop >/dev/null 2>&1 && fail "the superuser was reported as safe"
unset QB_INTROSPECT_DSN
echo "ok: pg check-role: qb_readonly safe ($(echo "$role" | json_field findings.length) tables without RLS), superuser unsafe"

log "execution (phase 11): bounded, read-only, audited, and off by default"
SHOP_DSN="postgres://qb_readonly:${RO_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/shop_fixture?sslmode=disable"
v1="$MODEL_GW/v1"
hdr=(-H "Authorization: Bearer $API_KEY" -H "QB-Tenant: alpha_outfitters" -H "Content-Type: application/json")
code="$(status_of "${hdr[@]}" -H "QB-Subject: admin" -X POST "$GATEWAY/v1/datasources" -d '{"name":"exec-off","kind":"postgresql","mode":"execution","credential_ref":"env:QB_DSN_ALPHA_OUTFITTERS__SHOP"}')"
[ "$code" = "403" ] && grep -q '"execution_disabled"' "$IT_DIR/body.json" || fail "execution datasource on a generation-only gateway: $code $(cat "$IT_DIR/body.json")"
start_model_gw QB_RETRIEVAL=auto QB_EXECUTION=enabled QB_EXECUTION_MAX_ROWS=3 QB_DSN_ALPHA_OUTFITTERS__SHOP="$SHOP_DSN" QB_DSN_ALPHA_OUTFITTERS__ROOT="${SHOP_DSN/qb_readonly:$RO_PW/postgres:$PG_PW}"
[ "$(curl -fsS "${hdr[@]}" -H "QB-Subject: ann" "$v1/whoami" | json_field execution_enabled)" = "true" ] || fail "whoami does not report execution"
exec_ds() { # name credential
  local id
  id="$(curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X POST "$v1/datasources" -d '{"name":"'"$1"'","kind":"postgresql","mode":"execution","credential_ref":"'"$2"'","tenant_column":"tenant_id"}' | json_field id)"
  curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X POST "$v1/datasources/$id/schema/snapshots" --data-binary @test/integration/testdata/shop_schema.golden.json >/dev/null
  echo "$id"
}
run_ir() { # datasource subject ir
  status_of "${hdr[@]}" -H "QB-Roles: support" -H "QB-Subject: $2" -X POST "$v1/queries/execute" -d '{"datasource_id":"'"$1"'","ir":'"$3"'}'
}
code="$(status_of "${hdr[@]}" -H "QB-Subject: admin" -X POST "$v1/datasources" -d '{"name":"exec-stolen","kind":"postgresql","mode":"execution","credential_ref":"env:QB_METADATA_DATABASE_URL"}')"
[ "$code" = "400" ] || fail "the gateway's own DSN was accepted as credential: $code"
EX_ID="$(exec_ds exec-it env:QB_DSN_ALPHA_OUTFITTERS__SHOP)"
plan='{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}},{"field":{"column":"status"}}],"order_by":[{"field":{"column":"id"}}]}'
[ "$(run_ir "$EX_ID" sam "$plan")" = "403" ] && grep -q '"policy_required"' "$IT_DIR/body.json" || fail "executed without a policy: $(cat "$IT_DIR/body.json")"
put_policy() { curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X PUT "$v1/datasources/$1/policy" -d '{"revision":0,"policy":'"$policy"'}' >/dev/null; }
put_policy "$EX_ID"
[ "$(run_ir "$EX_ID" sam "$plan")" = "200" ] || fail "execute: $(cat "$IT_DIR/body.json")"
got="$(node -e 'const r=JSON.parse(require("fs").readFileSync(process.argv[1],"utf8"));console.log(r.rows.map(c=>c.join("|")).join("\n"));if(!r.truncated||r.row_count!==3)process.exit(1)' "$IT_DIR/body.json")" \
  || fail "row cap: $(cat "$IT_DIR/body.json")"
want="$(fixture_psql "$PROJECT" shop_fixture -At -c "SELECT id, status FROM shop.orders WHERE tenant_id = 'alpha_outfitters' AND status = 'pending' ORDER BY id LIMIT 3")"
[ "$got" = "$want" ] || fail "rows differ from the reference: got $got, want $want"
echo "ok: 200, 3 of 5 rows (truncated), equal to the reference query: $(echo "$got" | tr '\n' ' ')"
[ "$(run_ir "$EX_ID" sam "$secret")" = "422" ] || fail "forbidden column: $(cat "$IT_DIR/body.json")"

log "pipeline (phase 12): a question answered with rows, by the scripted model"
PIPE_ID="$(exec_ds pipeline-it env:QB_DSN_ALPHA_OUTFITTERS__SHOP)"
ask() { # question; needs its answer in body.json
  status_of "${hdr[@]}" -H "QB-Roles: support" -H "QB-Subject: pat" -X POST "$v1/queries/generate" \
    -d '{"datasource_id":"'"$PIPE_ID"'","question":"'"$1"'","options":{"execute":true}}'
}
[ "$(ask "shipped orders")" = "403" ] && grep -q '"policy_required"' "$IT_DIR/body.json" || fail "generated and executed without a policy: $(cat "$IT_DIR/body.json")"
curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X PUT "$v1/datasources/$PIPE_ID/policy" \
  -d '{"revision":0,"policy":{"format":"qb.policy/v1","rules":[{"id":"support","roles":["support"],"resources":{"shop.orders":{"columns":["*"]}}}]}}' >/dev/null
[ "$(ask "shipped orders")" = "200" ] || fail "question to rows: $(cat "$IT_DIR/body.json")"
got="$(node -e 'const r=JSON.parse(require("fs").readFileSync(process.argv[1],"utf8"));if(r.mode!=="execution"||r.execution.status!=="ok")process.exit(1);console.log(r.execution.result.rows.map(c=>c.join("|")).join("\n"));console.error("stages: "+r.stages.map(s=>s.name).join(" "))' "$IT_DIR/body.json")" \
  || fail "question to rows: $(cat "$IT_DIR/body.json")"
want="$(fixture_psql "$PROJECT" shop_fixture -At -c "SELECT id, status, total_amount FROM shop.orders WHERE tenant_id = 'alpha_outfitters' AND status = 'shipped' ORDER BY id LIMIT 3")"
[ "$got" = "$want" ] || fail "rows differ from the reference: got $got, want $want"
[ "$(ask "total revenue")" = "200" ] && grep -q '"clarification_needed"' "$IT_DIR/body.json" && ! grep -q '"rows"' "$IT_DIR/body.json" || fail "clarification: $(cat "$IT_DIR/body.json")"
trail="$(fixture_psql "$PROJECT" querybridge_meta -At -c "SELECT string_agg(event || ':' || coalesce(outcome, '-'), ' ' ORDER BY id) FROM qb_meta.execution_audit WHERE datasource_id = '$PIPE_ID'")"
[ "$trail" = "refused:policy_required started:- finished:ok" ] || fail "audit: $trail"
echo "ok: rows equal to the reference query; a clarification runs nothing; audit: $trail"

log "execution: an unsafe role, and a gateway without credentials"
ROOT_ID="$(exec_ds exec-root env:QB_DSN_ALPHA_OUTFITTERS__ROOT)"
put_policy "$ROOT_ID"
[ "$(run_ir "$ROOT_ID" sam "$plan")" = "502" ] && grep -q '"execution_failed"' "$IT_DIR/body.json" || fail "superuser accepted: $(cat "$IT_DIR/body.json")"
grep -qi "superuser\|role_attribute\|qb_dev_only" "$IT_DIR/body.json" && fail "the response describes the role: $(cat "$IT_DIR/body.json")"
grep -q 'unsafe_role' "$IT_DIR/model-gateway.log" || fail "the reason is not in the log"
grep -q 'qb_dev_only' "$IT_DIR/model-gateway.log" && fail "a password is in the log"
stop_model_gw
trail="$(fixture_psql "$PROJECT" querybridge_meta -At -c "SELECT string_agg(event || ':' || coalesce(outcome, '-'), ' ' ORDER BY id) FROM qb_meta.execution_audit WHERE datasource_id IN ('$EX_ID', '$ROOT_ID') AND subject = 'sam'")"
[ "$trail" = "refused:policy_required started:- finished:ok refused:invalid_query started:- finished:unsafe_role" ] || fail "audit: $trail"
echo "ok: no policy -> 403, forbidden column -> 422, superuser -> 502; audit: $trail"
start_model_gw # disabled again, and without any QB_DSN_ credential
[ "$(run_ir "$EX_ID" sam "$plan")" = "403" ] && grep -q '"execution_disabled"' "$IT_DIR/body.json" || fail "generation-only gateway: $(cat "$IT_DIR/body.json")"
res="$(curl -fsS "${hdr[@]}" -H "QB-Roles: support" -H "QB-Subject: sam" -X POST "$v1/queries/validate" -d '{"datasource_id":"'"$EX_ID"'","ir":'"$plan"'}')"
[ "$(echo "$res" | json_field valid)" = "true" ] || fail "generation-only validate: $res"
stop_model_gw
echo "ok: a gateway without credentials still validates and compiles, and refuses to execute"

log "analysis (phase 13): the worked example of the API guide, by the scripted model"
[ "$(status_of "${hdr[@]}" -H "QB-Subject: pat" -X POST "$GATEWAY/v1/analyses" -d '{"datasource_id":"'"$PIPE_ID"'","question":"x"}')" = "403" ] \
  && grep -q '"analysis_disabled"' "$IT_DIR/body.json" || fail "analysis without QB_AGENT: $(cat "$IT_DIR/body.json")"
start_model_gw QB_RETRIEVAL=auto QB_EXECUTION=enabled QB_AGENT=enabled QB_DSN_ALPHA_OUTFITTERS__SHOP="$SHOP_DSN" \
  QB_LLM_FAKE_SCRIPT="$ROOT_DIR/test/integration/testdata/fake_analysis_script.json"
AN_ID="$(exec_ds analysis-it env:QB_DSN_ALPHA_OUTFITTERS__SHOP)"
analyse() { # limits; needs its answer in body.json
  status_of "${hdr[@]}" -H "QB-Roles: analyst" -H "QB-Subject: pat" -X POST "$v1/analyses" \
    -d '{"datasource_id":"'"$AN_ID"'","question":"How did revenue change from January to February 2026, and why?","limits":'"$1"'}'
}
[ "$(analyse '{}')" = "403" ] && grep -q '"policy_required"' "$IT_DIR/body.json" || fail "analysis without a policy: $(cat "$IT_DIR/body.json")"
curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X PUT "$v1/datasources/$AN_ID/policy" \
  -d '{"revision":0,"policy":{"format":"qb.policy/v1","rules":[{"id":"analysts","roles":["analyst"],"resources":{"shop.orders":{"columns":["*"]},"shop.customers":{"columns":["id","tier"]}}}]}}' >/dev/null
[ "$(analyse '{}')" = "200" ] || fail "analysis: $(cat "$IT_DIR/body.json")"
got="$(node -e 'const r=JSON.parse(require("fs").readFileSync(process.argv[1],"utf8"));if(r.status!=="completed")process.exit(1);const a=r.answer;console.log([a.facts[0].value,a.facts[1].value,a.computed[0].value,a.inferences.map(i=>i.check).join(",")].join("|"));console.error(`${r.usage.steps} steps, ${r.usage.tool_calls} tool calls, ${r.usage.queries} queries, ${r.usage.tokens} tokens`)' "$IT_DIR/body.json")" \
  || fail "analysis: $(cat "$IT_DIR/body.json")"
want="$(fixture_psql "$PROJECT" shop_fixture -At -c "SELECT a, b, b - a, 'supported,supported,unsupported' FROM (SELECT sum(total_amount) FILTER (WHERE placed_at < '2026-02-01Z') a, sum(total_amount) FILTER (WHERE placed_at >= '2026-02-01Z') b FROM shop.orders WHERE tenant_id = 'alpha_outfitters' AND status <> 'cancelled' AND placed_at >= '2026-01-01Z' AND placed_at < '2026-03-01Z') t")"
[ "$got" = "$want" ] || fail "analysis differs from the reference: got $got, want $want"
[ "$(analyse '{"queries":1}')" = "200" ] && [ "$(json_field incomplete.reason < "$IT_DIR/body.json")" = "query_limit" ] || fail "query limit: $(cat "$IT_DIR/body.json")"
[ "$(analyse '{"queries":100}')" = "400" ] || fail "a limit above the maximum: $(cat "$IT_DIR/body.json")"
trail="$(fixture_psql "$PROJECT" querybridge_meta -At -c "SELECT string_agg(event || ':' || coalesce(outcome, '-'), ' ' ORDER BY id) FROM qb_meta.execution_audit WHERE datasource_id = '$AN_ID'")"
[ "$trail" = "refused:policy_required started:- finished:ok started:- finished:ok started:- finished:ok started:- finished:ok" ] || fail "audit: $trail"
grep -q "How did revenue" "$IT_DIR/model-gateway.log" && fail "the question is in the log"
stop_model_gw
echo "ok: revenue January|February|change = $got, equal to the reference; query limit -> partial result; audited"

log "reliability (phase 16): telemetry without private data, limits, circuit breaker"
cat > "$IT_DIR/collector.mjs" <<'JS'
// Stands in for an OpenTelemetry collector: writes every request to disk.
import { appendFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
const [dir] = process.argv.slice(2);
const server = createServer((req, res) => {
  const name = req.url.split("/").pop();
  req.on("data", (d) => appendFileSync(`${dir}/otlp-${name}.bin`, d));
  req.on("end", () => res.end());
});
server.listen(0, "127.0.0.1", () => writeFileSync(`${dir}/collector.port`, String(server.address().port)));
JS
node "$IT_DIR/collector.mjs" "$IT_DIR" &
COLLECTOR_PID=$!
for _ in $(seq 1 50); do [ -s "$IT_DIR/collector.port" ] && break; sleep 0.1; done
node -e 'const fs=require("fs");const s=JSON.parse(fs.readFileSync(process.argv[1]));
  s.rules.unshift({match:"zqx-outage",error:"unavailable"},{match:"zqx-slow",delay_ms:3000,reply:"{}"});fs.writeFileSync(process.argv[2],JSON.stringify(s))' \
  test/integration/testdata/fake_model_script.json "$IT_DIR/script16.json"
start_model_gw QB_LLM_FAKE_SCRIPT="$IT_DIR/script16.json" QB_EMBED_PROVIDER=local QB_LLM_MAX_RETRIES=0 \
  QB_TELEMETRY=otlp OTEL_EXPORTER_OTLP_ENDPOINT="http://127.0.0.1:$(cat "$IT_DIR/collector.port")" OTEL_EXPORTER_OTLP_COMPRESSION=none \
  OTEL_METRIC_EXPORT_INTERVAL=500 OTEL_BSP_SCHEDULE_DELAY=200 \
  QB_GENERATION_TENANT_CONCURRENCY=1 QB_GENERATION_RATE_LIMIT=9 QB_BREAKER_FAILURES=2 QB_BREAKER_COOLDOWN=2s \
  QB_EXECUTION=enabled QB_DSN_ALPHA_OUTFITTERS__SHOP="$SHOP_DSN"
curl -fsS "${hdr[@]}" -H "QB-Subject: admin" -X PUT "$v1/datasources/$DS_ID/policy" \
  -d '{"revision":3,"policy":{"format":"qb.policy/v1","rules":[{"id":"zqx","roles":["zqx-role"],"resources":{"*":{"columns":["*"]}}}]}}' >/dev/null
TRACE=0af7651916cd43dd8448eb211c80319c
ask16() { # question; prints status, code and Retry-After
  curl -s -D "$IT_DIR/headers" -o "$IT_DIR/body.json" "${hdr[@]}" -H "QB-Subject: zqx-subject" -H "QB-Roles: zqx-role" \
    -H "traceparent: 00-$TRACE-b7ad6b7169203331-00" -H "tracestate: k=zqx-state" -H "baggage: k=zqx-baggage" \
    -X POST "$v1/queries/generate" -d '{"datasource_id":"'"$DS_ID"'","question":"'"$1"'"}'
  node -e 'const fs=require("fs");const [h,b]=process.argv.slice(1).map(f=>fs.readFileSync(f,"utf8"));
    console.log(h.split(" ")[1], JSON.parse(b).error?.code ?? "ok", /^retry-after: *(\d+)/im.exec(h)?.[1] ?? "-")' "$IT_DIR/headers" "$IT_DIR/body.json"
}
[ "$(ask16 "shipped orders zqx-question")" = "200 ok -" ] || fail "generate: $(cat "$IT_DIR/body.json")"
curl -s -o /dev/null "${hdr[@]}" -H "QB-Subject: zqx-subject" -H "QB-Roles: zqx-role" -X POST "$v1/queries/generate" -d '{"datasource_id":"'"$DS_ID"'","question":"zqx-slow"}' &
SLOW_PID=$!
sleep 1
[ "$(ask16 "shipped orders")" = "429 rate_limited 1" ] || fail "second question at once: $(cat "$IT_DIR/headers" "$IT_DIR/body.json")"
wait "$SLOW_PID"
got="$(ask16 zqx-outage), $(ask16 zqx-outage), $(ask16 "shipped orders")"
[ "$got" = "503 engine_unavailable -, 503 engine_unavailable -, 503 engine_unavailable 2" ] || fail "circuit does not open: $got"
sleep 2.2
[ "$(ask16 "shipped orders")" = "200 ok -" ] || fail "circuit does not close: $(cat "$IT_DIR/body.json")"
echo "ok: second question of a tenant at once -> 429; 2 failures open the circuit, one question after the cooldown closes it"
[ "$(run_ir "$EX_ID" zqx-subject "${plan/\"id\"/\"zqx-column\"}")" = "422" ] || fail "unknown column: $(cat "$IT_DIR/body.json")"
[ "$(run_ir "$EX_ID" zqx-subject "$plan")" = "200" ] || fail "execute: $(cat "$IT_DIR/body.json")"
status_of "${hdr[@]}" -H "QB-Subject: zqx-subject" "$v1/zqx-path?zqx=query" >/dev/null
got=""
for _ in $(seq 1 6); do got="$got $(ask16 "shipped orders" | cut -d' ' -f1)"; done
[ "$(ask16 "shipped orders" | cut -d' ' -f1-2)" = "429 rate_limited" ] || fail "no rate limit after:$got"
sleep 1
stop_model_gw
kill "$COLLECTOR_PID"; wait "$COLLECTOR_PID" 2>/dev/null || true; COLLECTOR_PID=""
for stage in authentication load vocabulary generation retrieval embedding vector_search graph model validation compile audit execution; do
  grep -aq "$stage" "$IT_DIR/otlp-traces.bin" || fail "no span for $stage"
done
for name in http.server.request.duration querybridge.stage.duration querybridge.generations querybridge.model.tokens querybridge.limit.refusals \
  querybridge.circuit.state querybridge.db.connections go.memory.used; do
  grep -aq "$name" "$IT_DIR/otlp-metrics.bin" || fail "no metric $name"
done
grep -q "\"trace_id\":\"$TRACE\"" "$IT_DIR/model-gateway.log" || fail "the caller's trace ID is not in the log"
for private in zqx alpha_outfitters "shop\." qb_dev_only "${API_KEY#*.}"; do
  for f in otlp-traces.bin otlp-metrics.bin model-gateway.log; do
    grep -aiq -- "$private" "$IT_DIR/$f" && fail "$f contains $private: $(grep -aio -- ".\{60\}$private.\{30\}" "$IT_DIR/$f" | head -3)"
  done
done
echo "ok: $(wc -c < "$IT_DIR/otlp-traces.bin") bytes of traces and $(wc -c < "$IT_DIR/otlp-metrics.bin") of metrics: all stages, no tenant, subject, question, column or secret"

log "embedded gateway (phase 11): the example host, tenants from its own login"
go build -o "$IT_DIR/embedded" ./examples/embedded
ADDR="127.0.0.1:${MODEL_PORT}" QB_API_KEYS_FILE="$QB_API_KEYS_FILE_HOST" QB_API_KEY="$API_KEY" \
  QB_METADATA_DATABASE_URL="postgres://qb_meta:${META_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/querybridge_meta?sslmode=disable" \
  "$IT_DIR/embedded" > "$IT_DIR/embedded.log" 2>&1 &
MODEL_GW_PID=$!
for _ in $(seq 1 50); do curl -fsS "$MODEL_GW/" >/dev/null 2>&1 && break; sleep 0.2; done
[ "$(status_of "$MODEL_GW/querybridge/v1/whoami")" = "401" ] || fail "embedded gateway without a login: $(cat "$IT_DIR/embedded.log")"
me="$(curl -fsS -H "Authorization: Bearer demo-bob" -H "QB-Tenant: alpha_outfitters" -H "QB-Roles: admin" "$MODEL_GW/querybridge/v1/whoami")"
[ "$(echo "$me" | json_field tenant)/$(echo "$me" | json_field subject)" = "beta_books/bob" ] || fail "embedded gateway trusted the client: $me"
[ "$(status_of -H "Authorization: Bearer demo-bob" "$MODEL_GW/querybridge/v1/datasources/$EX_ID")" = "404" ] || fail "bob sees alpha's datasource"
stop_model_gw
echo "ok: login required; forged identity headers replaced; other tenant's datasource -> 404"

log "MCP and domains (phase 15): PostgreSQL, EFL and a Kubernetes stand-in through querybridge-mcp"
go build -o "$IT_DIR/querybridge-mcp" ./cmd/querybridge-mcp
domains() {
  QB_API_KEY="$API_KEY" QB_API_KEYS_FILE="$QB_API_KEYS_FILE_HOST" QB_DSN_ALPHA_OUTFITTERS__SHOP="$SHOP_DSN" \
    QB_METADATA_DATABASE_URL="postgres://qb_meta:${META_PW}@127.0.0.1:${QB_FIXTURE_DB_PORT}/querybridge_meta?sslmode=disable" \
    go run ./examples/domains -mcp "$IT_DIR/querybridge-mcp" 2>"$IT_DIR/domains.log"
}
out="$(domains)" || fail "domains: $out $(cat "$IT_DIR/domains.log")"
echo "$out"
want="$(fixture_psql "$PROJECT" shop_fixture -At -c "SELECT json_agg(json_build_array(status, n) ORDER BY n DESC, status) FROM (SELECT status, count(*) n FROM shop.orders WHERE tenant_id = 'alpha_outfitters' GROUP BY status) x" | tr -d ' \n')"
echo "$out" | grep -qF "rows from the gateway: $want" || fail "rows differ from the reference: $want"
echo "$out" | grep -qF 'rows from the stand-in cluster: [["worker-1","worker","node-1"]]' || fail "cluster rows"
grep -qF "${API_KEY#*.}" "$IT_DIR/domains.log" && fail "the API key is in the log"
domains >/dev/null || fail "the demo cannot be repeated: $(cat "$IT_DIR/domains.log")"
code="$(docker run --rm -i --entrypoint /querybridge-mcp querybridge-gateway:dev -version | cut -d' ' -f1)"
[ "$code" = "querybridge-mcp" ] || fail "the image has no MCP server"
echo "ok: shop rows equal to the reference query; only the tenant's pods; repeatable"

log "registered datasources persist across a gateway restart"
list() {
  curl -fsS -H "Authorization: Bearer $API_KEY" -H "QB-Tenant: alpha_outfitters" -H "QB-Subject: it" \
    "$GATEWAY/v1/datasources?limit=100" | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>console.log(JSON.parse(s).items.length))'
}
before_restart="$(list)"
"${COMPOSE[@]}" restart gateway >/dev/null
"${COMPOSE[@]}" up -d --wait gateway >/dev/null
after_restart="$(list)"
[ "$before_restart" -ge 1 ] && [ "$before_restart" = "$after_restart" ] \
  || fail "datasource count changed across restart ($before_restart -> $after_restart)"
echo "ok: $after_restart datasource(s) before and after restart"

log "readiness fails closed when the metadata store goes away"
"${COMPOSE[@]}" stop fixture-db >/dev/null
code="$(curl -s -o /dev/null -w '%{http_code}' "$GATEWAY/readyz")"
[ "$code" = "503" ] || fail "/readyz returned $code with database stopped, want 503"
curl -fsS "$GATEWAY/healthz" >/dev/null || fail "/healthz should stay live without the database"
echo "ok: /readyz -> 503, /healthz -> 200 with metadata store down"

log "integration.sh: ALL INTEGRATION CHECKS PASSED"
