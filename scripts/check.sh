#!/usr/bin/env bash
# Local CI entry point: static analysis, unit tests and builds.
# No containers are started (compose is only validated); see
# scripts/integration.sh for database-backed tests. Nothing is published.
#
# Usage: scripts/check.sh [--skip-vuln]
#   --skip-vuln  skip govulncheck/npm audit (they query public vulnerability
#                databases with dependency names/versions only).
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"

SKIP_VULN=0
for arg in "$@"; do
  case "$arg" in
    --skip-vuln) SKIP_VULN=1 ;;
    *) fail "unknown argument: $arg" ;;
  esac
done

log "tool versions"
check_tool_versions

log "go: module tidiness"
go mod tidy -diff || fail "go.mod/go.sum not tidy; run 'go mod tidy'"
go mod verify

log "go: gofmt"
unformatted="$(gofmt -l cmd examples internal pkg test)"
[ -z "$unformatted" ] || fail "gofmt needed for: $unformatted"

log "go: vet (incl. integration build tag)"
go vet ./...
go vet -tags integration ./...

log "go: staticcheck"
go tool staticcheck ./...
go tool staticcheck -tags integration ./...

log "go: unit tests (race detector)"
go test -race -count=1 ./...

log "evaluation: offline metrics against eval/baseline.json (no model, no database)"
go run ./cmd/qbeval offline -check

log "go: build"
mkdir -p bin
go build -trimpath -o bin/ ./cmd/querybridge ./cmd/querybridge-mcp
./bin/querybridge -version
./bin/querybridge-mcp -version

# A module of its own, so "./..." above does not reach it.
log "go: external adapter example (tidy, vet, staticcheck, race tests)"
staticcheck_bin="$(go tool -n staticcheck)"
(
  cd examples/external-adapter
  go mod tidy -diff || fail "examples/external-adapter/go.mod not tidy; run 'go mod tidy' there"
  go vet ./...
  "$staticcheck_bin" ./...
  go test -race -count=1 ./...
)

log "sdk: install (lockfile, no lifecycle scripts)"
(cd sdk/typescript && npm ci --ignore-scripts --no-fund --no-audit)

log "sdk: lint, typecheck, test, build"
(cd sdk/typescript && npm run lint && npm run typecheck && npm test && npm run build)

log "playground: install (lockfile, no lifecycle scripts)"
(cd playground && npm ci --ignore-scripts --no-fund --no-audit)

log "playground: lint, typecheck, test, build"
(cd playground && npm run lint && npm run typecheck && npm test && npm run build)

log "shell: syntax"
for f in scripts/*.sh fixtures/postgres/initdb/*.sh deploy/initdb/*.sh; do bash -n "$f"; done

log "compose: config validation"
if command -v docker >/dev/null 2>&1; then
  docker compose -f compose.yaml config --quiet
  # The settings files of deploy/ are the operator's, so check it with the examples.
  deploy_dir="$(mktemp -d)"
  cp -r deploy/. "$deploy_dir"; cp deploy/gateway.env.example "$deploy_dir/gateway.env"
  QB_IMAGE=x QB_META_PASSWORD=x QB_POSTGRES_PASSWORD=x docker compose -f "$deploy_dir/compose.yaml" config --quiet
  rm -rf "$deploy_dir"
else
  echo "BLOCKED: docker not available; compose config not validated" >&2
  exit 1
fi

log "charts: match the results"
node scripts/charts.mjs --check

log "licences: docs/third-party.md"
scripts/licenses.sh --check

if [ "$SKIP_VULN" -eq 0 ]; then
  log "security: govulncheck"
  go tool govulncheck ./...
  log "security: npm audit"
  (cd sdk/typescript && npm audit --audit-level=low)
  (cd playground && npm audit --audit-level=low)
else
  echo "NOTE: vulnerability scans skipped (--skip-vuln)"
fi

log "check.sh: ALL CHECKS PASSED"
