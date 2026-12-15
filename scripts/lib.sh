# Shared helpers for QueryBridge scripts. Source, do not execute.
# shellcheck shell=bash

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export ROOT_DIR

# Minimum tool versions. Exact pins live in go.mod (go directive + tool
# deps), .nvmrc, sdk/typescript/package-lock.json, compose.yaml and Dockerfile.
MIN_GO_VERSION="1.26.12"
MIN_NODE_MAJOR=22

log()  { printf '\n==> %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

require() {
  command -v "$1" >/dev/null 2>&1 || fail "required tool '$1' not found on PATH (BLOCKED)"
}

version_ge() { # version_ge A B  -> true if A >= B
  [ "$(printf '%s\n%s\n' "$2" "$1" | sort -V | head -n1)" = "$2" ]
}

check_tool_versions() {
  require go
  require node
  require npm
  local gov nodev
  gov="$(go env GOVERSION | sed 's/^go//')"
  version_ge "$gov" "$MIN_GO_VERSION" || fail "go $gov < required $MIN_GO_VERSION"
  nodev="$(node -p 'process.versions.node')"
  [ "${nodev%%.*}" -ge "$MIN_NODE_MAJOR" ] || fail "node $nodev < required major $MIN_NODE_MAJOR"
  echo "go $gov, node $nodev, npm $(npm -v)"
}

# Run psql inside the fixture-db container as the bootstrap superuser.
# Usage: fixture_psql <compose-project> <database> [psql args...] < file.sql
fixture_psql() {
  local project="$1" db="$2"
  shift 2
  docker compose -p "$project" -f "$ROOT_DIR/compose.yaml" exec -T fixture-db \
    psql -X -q -v ON_ERROR_STOP=1 -U postgres -d "$db" "$@"
}
