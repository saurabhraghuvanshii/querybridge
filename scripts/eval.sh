#!/usr/bin/env bash
# Evaluation against a DISPOSABLE database (docs/evaluation.md).
#
# Starts only the fixture database in its own compose project, loads the
# larger synthetic schema, then runs: the offline measurements and their
# baseline, every gold query and wrong answer, the database tests of the
# evaluation, and the live harness with scripted answers. No model is called.
# The report also shows the answers of a real model that a journal keeps.
# The environment is removed on exit unless QB_KEEP_ENV=1.
#
# Usage: scripts/eval.sh [--write]
#   --write  also write eval/results/ and its report
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"

WRITE=0
for arg in "$@"; do
  case "$arg" in
    --write) WRITE=1 ;;
    *) fail "unknown argument: $arg" ;;
  esac
done

require docker
require go

PROJECT="${QB_EVAL_PROJECT:-querybridge-eval}"
export QB_FIXTURE_DB_PORT="${QB_EVAL_DB_PORT:-55435}"
RO_PW="${QB_DEV_READONLY_PASSWORD:-qb_dev_only_readonly}"
export QB_EVAL_DSN="postgres://qb_readonly:$RO_PW@127.0.0.1:$QB_FIXTURE_DB_PORT/shop_fixture?sslmode=disable"
COMPOSE=(docker compose -p "$PROJECT" -f compose.yaml)
TMP="$(mktemp -d)"
# The paid run of 2026-12-22. A new dataset or new prompts need a new run.
LIVE_JOURNAL=eval/results/live-dev-40.jsonl

cleanup() {
  local code=$?
  rm -rf "$TMP"
  if [ "${QB_KEEP_ENV:-0}" = "1" ]; then
    echo "QB_KEEP_ENV=1: leaving compose project '$PROJECT' running; QB_EVAL_DSN=$QB_EVAL_DSN"
  else
    log "teardown (removing containers and volumes of '$PROJECT')"
    "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  exit "$code"
}
trap cleanup EXIT

log "fixture database with the larger schema"
"${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
"${COMPOSE[@]}" up -d --wait fixture-db
fixture_psql "$PROJECT" shop_fixture < eval/dataset/company.sql >/dev/null

go build -o "$TMP/qbeval" ./cmd/qbeval

log "offline: retrieval, graph, policy, prompt size, compared with the baseline"
"$TMP/qbeval" offline -check -out "$TMP/offline.json"

log "database: gold queries against their SQL, wrong answers"
"$TMP/qbeval" database -out "$TMP/database.json"

log "database tests: what SQL written by a model can do, the judge"
go test -race -count=1 -tags integration -run 'TestModelSQLIsContained|TestOpenRefusesAWritingRole|TestNormalizedValues|TestGoldAnswersAreJudgedRight' ./internal/eval

log "live harness with scripted answers (no model)"
cat > "$TMP/script.json" <<'JSON'
{"rules": [{"match": "", "reply": "{\"kind\":\"query\",\"sql\":\"SELECT id FROM shop.orders\",\"question\":\"\",\"options\":[],\"reason\":\"\"}"}]}
JSON
live=("$TMP/qbeval" live -provider fake -script "$TMP/script.json" -journal "$TMP/run.jsonl" -limit 10
  -max-tokens 100000000 -max-cost 1000 -price-input 1 -price-output 1 -price-cache-read 1 -price-cache-write 1)
if "${live[@]}" -max-calls 20 2>"$TMP/err"; then fail "the run went over its budget of calls"; fi
grep -q "budget is used up" "$TMP/err" || { cat "$TMP/err"; fail "expected the run to stop at its budget"; }
"${live[@]}" -max-calls 1000 -resume >/dev/null
[ "$(grep -c '^{"record"' "$TMP/run.jsonl")" = 50 ] || fail "expected 10 questions with 5 answers each"
mkdir -p "$TMP/eval/results"
cp -r eval/dataset "$TMP/eval/"
cp "$TMP/offline.json" "$TMP/database.json" "$TMP/eval/results/"
if "$TMP/qbeval" report -dir "$TMP/eval" -journal "$TMP/run.jsonl" -out "$TMP/r.md" 2>"$TMP/err"; then
  fail "scripted answers were reported as a model's"
fi
grep -q "did not come from a live model" "$TMP/err" || { cat "$TMP/err"; fail "unexpected failure of the report"; }

log "report"
if [ "$WRITE" = 1 ]; then
  mkdir -p eval/results
  cp "$TMP/offline.json" "$TMP/database.json" eval/results/
  "$TMP/qbeval" report -journal "$LIVE_JOURNAL" -out eval/results/REPORT.md
  node scripts/charts.mjs
  echo "wrote eval/results/"
else
  "$TMP/qbeval" report -dir "$TMP/eval" -journal "$LIVE_JOURNAL" >/dev/null
fi

log "eval.sh: ALL EVALUATION CHECKS PASSED"
