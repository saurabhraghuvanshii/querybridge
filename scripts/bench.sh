#!/usr/bin/env bash
# Benchmarks and failure tests on this machine, against a DISPOSABLE database.
#
#   scripts/bench.sh                     all of them, 3 runs each
#   scripts/bench.sh vectors             one of: cost, vectors, pipeline, failures
#   QB_BENCH_RUNS=5 scripts/bench.sh     more runs
#   QB_BENCH_QUICK=1 scripts/bench.sh    small and short, to try the script
#
# Results go to docs/benchmarks/results/*.json (quick runs to .local). The
# compose project, its volume and the gateway processes are removed on exit.
# No model is called: the provider is scripted, the vectors are synthetic.
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"

require docker
require go

PROJECT="${QB_BENCH_PROJECT:-qb-bench}"
export QB_FIXTURE_DB_PORT="${QB_BENCH_DB_PORT:-55716}"
export QB_API_KEYS_FILE_HOST=/dev/null # the compose gateway is not started
PG="postgres:${QB_DEV_POSTGRES_PASSWORD:-qb_dev_only_postgres}"
META="qb_meta:${QB_DEV_META_PASSWORD:-qb_dev_only_meta}"
DB="127.0.0.1:${QB_FIXTURE_DB_PORT}/querybridge_meta?sslmode=disable"
COMPOSE=(docker compose -p "$PROJECT" -f compose.yaml)
DIR="$ROOT_DIR/.local/bench-$PROJECT"

cleanup() {
  local code=$?
  trap - EXIT
  "${COMPOSE[@]}" unpause >/dev/null 2>&1 || true
  "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  rm -rf "$DIR"
  exit "$code"
}
trap cleanup EXIT

args=(-runs "${QB_BENCH_RUNS:-3}")
if [ "${QB_BENCH_QUICK:-0}" = "1" ]; then args+=(-quick -out "$ROOT_DIR/.local/bench-quick"); fi
if [ -n "${QB_BENCH_OUT:-}" ]; then args+=(-out "$QB_BENCH_OUT"); fi

log "build, disposable database and migrations"
rm -rf "$DIR" && mkdir -p "$DIR"
CGO_ENABLED=0 go build -trimpath -o "$DIR/querybridge" ./cmd/querybridge
go build -o "$DIR/bench" ./test/bench
"${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
"${COMPOSE[@]}" up -d --wait --wait-timeout 180 fixture-db
QB_METADATA_DATABASE_URL="postgres://$META@$DB" "$DIR/querybridge" migrate | tail -1

"$DIR/bench" -admin "postgres://$PG@$DB" -meta "postgres://$META@$DB" -gateway "$DIR/querybridge" \
  -compose "${COMPOSE[*]}" "${args[@]}" "$@"
