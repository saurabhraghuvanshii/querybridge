#!/usr/bin/env bash
# First start of the metadata database: its owner, extension and schema.
# For a database of your own, run the same statements as a superuser.
set -euo pipefail
: "${QB_META_PASSWORD:?}"
psql -X -v ON_ERROR_STOP=1 -v pw="$QB_META_PASSWORD" -U postgres -d postgres <<'SQL'
CREATE ROLE qb_meta LOGIN PASSWORD :'pw' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
CREATE DATABASE querybridge_meta OWNER postgres;
REVOKE ALL ON DATABASE querybridge_meta FROM PUBLIC;
GRANT CONNECT ON DATABASE querybridge_meta TO qb_meta;
SQL
psql -X -v ON_ERROR_STOP=1 -U postgres -d querybridge_meta <<'SQL'
CREATE EXTENSION vector;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO qb_meta;
CREATE SCHEMA qb_meta AUTHORIZATION qb_meta;
ALTER ROLE qb_meta IN DATABASE querybridge_meta SET search_path = qb_meta;
SQL
