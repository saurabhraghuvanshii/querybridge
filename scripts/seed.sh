#!/usr/bin/env bash
# Re-create and re-seed the synthetic shop_fixture schema in the running
# local dev environment (compose project "querybridge"), then verify it.
# DESTRUCTIVE for schema "shop" in database shop_fixture only (SQL-guarded).
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"
require docker
PROJECT="${QB_PROJECT:-querybridge}"

log "re-creating schema and seed in shop_fixture ($PROJECT)"
fixture_psql "$PROJECT" shop_fixture < fixtures/postgres/sql/03_shop_schema.sql
fixture_psql "$PROJECT" shop_fixture < fixtures/postgres/sql/04_shop_seed.sql
log "verifying seed"
fixture_psql "$PROJECT" shop_fixture -o /dev/null < fixtures/postgres/checks/seed_checks.sql
log "seed OK"
