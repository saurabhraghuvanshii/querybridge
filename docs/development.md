# Development guide

## Prerequisites
- Go ≥ 1.26.4 on PATH with `GOTOOLCHAIN=auto` (default); the pinned `go1.26.12` toolchain is downloaded automatically.
- Node ≥ 22 (26.7.0 pinned in `.nvmrc`) and npm.
- Docker with Compose v2 (`docker compose`).
- `curl` (integration script only). `psql` on the host is **not** required.

## Layout
```
cmd/querybridge/          gateway entry point (serve, -healthcheck, -version)
internal/config/          env configuration, validation, DSN redaction
internal/health/          /healthz liveness, /readyz fail-closed readiness
internal/httpserver/      routes + middleware (request ID, recover, security headers, access log)
internal/metastore/       metadata-store pool and readiness probe
internal/buildinfo/       version stamping
test/integration/         DB-backed tests (build tag `integration`)
sdk/typescript/           ESM SDK (@querybridge/sdk, private)
fixtures/postgres/        initdb script, schema/seed SQL, seed assertions
scripts/                  check.sh, integration.sh, seed.sh, lib.sh
docs/                     charter, ADRs, threat model
```

## Commands
| Command | What it does |
|---|---|
| `make check` / `scripts/check.sh` | tool versions, `go mod tidy -diff`, `go mod verify`, gofmt, go vet, staticcheck, race unit tests, build, SDK `npm ci` + lint + typecheck + tests + build, shell syntax, `docker compose config`, govulncheck, npm audit |
| `scripts/check.sh --skip-vuln` | same, without the networked vulnerability scans (reported as skipped) |
| `make integration` / `scripts/integration.sh` | fresh disposable compose project `querybridge-it` (ports 55433/18080): seed assertions, re-seed determinism, seed guard, Go integration tests, container health, SDK smoke test, readiness fail-closed with DB stopped; tears down volumes on exit (`QB_KEEP_ENV=1` keeps it) |
| `make up` / `make down` | start/stop the local dev environment (DB on 127.0.0.1:55432, gateway on 127.0.0.1:8080) |
| `make reset-db` | destroy the local volume and re-initialise from fixtures |
| `make seed` | re-create and re-seed `shop` in the running dev DB, then verify |
| `make run` | run the gateway on the host against the dev DB |

## Gateway configuration
| Variable | Default | Notes |
|---|---|---|
| `QB_HTTP_ADDR` | `127.0.0.1:8080` | host:port |
| `QB_METADATA_DATABASE_URL` | unset | `postgres://` URL. Unset ⇒ `/readyz` = 503 |
| `QB_LOG_LEVEL` | `info` | debug, info, warn, error |
| `QB_SHUTDOWN_TIMEOUT` | `10s` | graceful shutdown bound |
| `QB_READINESS_TIMEOUT` | `2s` | whole readiness probe bound |
| `QB_READ_HEADER_TIMEOUT` | `5s` | HTTP header read bound |

Durations must be positive and ≤ 5m. Invalid values abort startup with every error listed.

## HTTP endpoints (phase 01)
- `GET|HEAD /healthz` → `200 {"status":"ok","service":"querybridge-gateway","version":"dev"}`
- `GET|HEAD /readyz` → `200 {"status":"ready","checks":{"metadata_store":"ok"}}` or `503 {"status":"not_ready","checks":{"metadata_store":"unavailable|timeout"}}`
- Other methods → 405 with `Allow`; unknown paths → 404.

## Fixture credentials (dev only)
`postgres / qb_dev_only_postgres`, `qb_meta / qb_dev_only_meta`, `qb_readonly / qb_dev_only_readonly`. Override via `.env` (see `.env.example`). Never reuse these anywhere else.
