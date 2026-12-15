#!/usr/bin/env bash
# First-boot initialisation for the local fixture PostgreSQL container.
# Runs once from /docker-entrypoint-initdb.d as the bootstrap superuser.
# Passwords come from the environment (dev-only defaults in compose.yaml)
# and are passed to psql as variables, never interpolated into files.
set -euo pipefail

: "${QB_META_PASSWORD:?QB_META_PASSWORD must be set}"
: "${QB_READONLY_PASSWORD:?QB_READONLY_PASSWORD must be set}"

SQL_DIR=/qb-sql
PSQL=(psql -v ON_ERROR_STOP=1 --no-psqlrc --username "$POSTGRES_USER")

"${PSQL[@]}" --dbname postgres \
  -v meta_password="$QB_META_PASSWORD" \
  -v readonly_password="$QB_READONLY_PASSWORD" \
  -f "$SQL_DIR/01_roles_databases.sql"

"${PSQL[@]}" --dbname querybridge_meta -f "$SQL_DIR/02_metadata.sql"
"${PSQL[@]}" --dbname shop_fixture -f "$SQL_DIR/03_shop_schema.sql"
"${PSQL[@]}" --dbname shop_fixture -f "$SQL_DIR/04_shop_seed.sql"
