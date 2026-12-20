# Development guide

## Prerequisites
- Go ≥ 1.26.4 on PATH with `GOTOOLCHAIN=auto` (default); the pinned `go1.26.12` toolchain is downloaded automatically.
- Node ≥ 22 (26.7.0 pinned in `.nvmrc`) and npm.
- Docker with Compose v2 (`docker compose`).
- `curl` (integration script only). `psql` on the host is **not** required.

## Layout
```
cmd/querybridge/          gateway entry point (serve | migrate | keygen, -healthcheck, -version)
api/openapi.yaml          v1 HTTP contract (validated by internal/api contract tests)
internal/config/          env configuration, validation, DSN redaction
internal/health/          /healthz liveness, /readyz fail-closed readiness
internal/httpserver/      routes + middleware (request ID, recover, security headers, access log)
internal/metastore/       metadata-store pool, embedded migrations, readiness probe
internal/apierror/        typed error envelope and codes
internal/auth/            API keys, key file, principal headers, scopes
internal/datasource/      datasource registration (Postgres + in-memory stores)
internal/query/           generate/validate contracts, planner (schema load + validate + compile), unavailable + fake engines
internal/api/             /v1 handlers, strict JSON decoding, routing
internal/schema/          qb.schema/v1 model, normalization, diff, overrides, registry (Postgres + memory)
internal/introspect/      permission-scoped PostgreSQL introspection, gateway discoverer
internal/credentials/     tenant-namespaced credential references (env:/file:)
internal/ir/              qb.ir/v1 typed IR: strict parser, schema-aware validator, semantics (docs/ir)
internal/llm/             model provider interface, typed failures, scripted fake provider
internal/llm/claude/      Anthropic (Claude) provider on the official Go SDK
internal/intent/          model engine: intent/v1 prompt, answer envelope, repair loop, retries, deadlines
internal/pgsql/           deterministic IR -> parameterized PostgreSQL compiler (golden SQL in testdata/golden)
internal/buildinfo/       version stamping
test/integration/         DB-backed tests (build tag `integration`)
sdk/typescript/           ESM SDK (@querybridge/sdk, private)
fixtures/postgres/        initdb script, schema/seed SQL, seed assertions
scripts/                  check.sh, integration.sh, seed.sh, dev-keys.sh, lib.sh
docs/                     charter, ADRs, threat model, API guide (docs/api), IR spec (docs/ir)
.local/                   git-ignored dev secrets (API key file + token)
```

## Commands
| Command | What it does |
|---|---|
| `make check` / `scripts/check.sh` | tool versions, `go mod tidy -diff`, `go mod verify`, gofmt, go vet, staticcheck, race unit tests, build, SDK `npm ci` + lint + typecheck + tests + build, shell syntax, `docker compose config`, govulncheck, npm audit |
| `scripts/check.sh --skip-vuln` | same, without the networked vulnerability scans (reported as skipped) |
| `make integration` / `scripts/integration.sh` | fresh disposable compose project `querybridge-it` (ports 55433/18080): seed assertions, re-seed determinism, seed guard, Go integration tests, container health, SDK smoke test, migrate service + idempotent re-run, /v1 auth checks, host-integration example, gateway discovery vs CLI introspect+upload (same hash), offline `ir validate` of the IR corpus against a fresh snapshot, compiled-query result equivalence against reference SQL (as `qb_readonly`), gateway validate/compile with `tenant_column`, datasource persistence across restart, readiness fail-closed with DB stopped; tears down volumes on exit (`QB_KEEP_ENV=1` keeps it) |
| `make dev-keys` / `scripts/dev-keys.sh` | create `.local/api-keys.json` and `.local/dev-api-key` once (app `dev_host`, tenants `alpha_outfitters`+`beta_books`, scopes datasources read/write, query:generate, schema read/write); a pre-phase-03 key without schema scopes is replaced automatically; `--force` adds another key |
| `make up` / `make down` | start/stop the local dev environment (DB on 127.0.0.1:55432, one-shot `migrate`, gateway on 127.0.0.1:8080 with the fake engine) |
| `make reset-db` | destroy the local volume and re-initialise from fixtures |
| `make seed` | re-create and re-seed `shop` in the running dev DB, then verify |
| `make migrate` | apply metadata migrations to the dev DB from the host |
| `make run` | dev keys + migrate, then run the gateway on the host (fake engine) |
| `go run ./cmd/querybridge keygen -app A -tenant T -scope S [-keys-file F]` | create an API key; prints the token once |
| `QB_INTROSPECT_DSN=… go run ./cmd/querybridge introspect -schema shop [-out f] [-upload -gateway URL -datasource ID -tenant T]` | introspect a schema with your own credentials; print, save (0600) or upload (API key from `QB_API_KEY`) |
| `go run ./cmd/querybridge ir validate -schema snapshot.json [-overrides o.json] plan.json` | validate a qb.ir/v1 plan offline (`-` reads stdin); prints `{valid, issues, warnings, ir (canonical), snapshot_sha256, effective_sha256}`; exit 1 when invalid |
| `go test ./internal/ir -run '^$' -fuzz FuzzCheck -fuzztime 60s` | fuzz the IR parser/validator (not part of `make check`) |
| `go test ./internal/ir -update` | regenerate `internal/ir/testdata/canonical/` after an intended change to the IR canonical form — review the diff |
| `go test ./internal/pgsql -update` | regenerate `internal/pgsql/testdata/golden/*.sql` (SQL text, parameters, columns) after an intended compiler change — review every diff |
| `QB_IT_GO_TEST_ARGS=-update scripts/integration.sh` | regenerate `test/integration/testdata/shop_schema.golden.json` after an intended fixture change — review the diff |

## Gateway configuration
| Variable | Default | Notes |
|---|---|---|
| `QB_HTTP_ADDR` | `127.0.0.1:8080` | host:port |
| `QB_METADATA_DATABASE_URL` | unset | `postgres://` URL. Unset ⇒ `/readyz` = 503 |
| `QB_LOG_LEVEL` | `info` | debug, info, warn, error |
| `QB_SHUTDOWN_TIMEOUT` | `10s` | graceful shutdown bound |
| `QB_READINESS_TIMEOUT` | `2s` | whole readiness probe bound |
| `QB_READ_HEADER_TIMEOUT` | `5s` | HTTP header read bound |
| `QB_API_KEYS_FILE` | unset | JSON key file (hashes only). Unset ⇒ every `/v1` request is 401; invalid ⇒ startup aborts |
| `QB_ENGINE` | `unavailable` | `unavailable` (503 `engine_unavailable`), `fake` (deterministic, `simulated: true`) or `model` (LLM pipeline, below) |
| `QB_LLM_PROVIDER` | unset | `model` engine only, required: `anthropic` or `fake` |
| `QB_LLM_ALLOW_EXTERNAL` | `false` | must be `true` for `anthropic`: every request sends the effective schema and the question to Anthropic |
| `QB_LLM_MODEL` | `claude-opus-5-5` | provider model ID |
| `QB_LLM_EFFORT` | `medium` | `low`, `medium`, `high`, `xhigh`, `max` |
| `QB_LLM_MAX_TOKENS` | `16000` | per response, 256–128000 |
| `QB_LLM_TIMEOUT` | `60s` | whole generation (retries and repairs included); generate's write deadline is this + 10s |
| `QB_LLM_ATTEMPT_TIMEOUT` | `45s` | one provider call; ≤ `QB_LLM_TIMEOUT` |
| `QB_LLM_MAX_REPAIRS` | `2` | rejected answers sent back for repair, 0–5 |
| `QB_LLM_MAX_RETRIES` | `2` | retries per call after rate limits, outages or attempt timeouts, 0–5 |
| `QB_LLM_MAX_PROMPT_BYTES` | `262144` | system prompt budget (16 KiB–4 MiB); larger schemas get 422 `prompt_budget_exceeded` |
| `QB_LLM_BASE_URL` | unset | provider endpoint override; https only (http for loopback) |
| `QB_LLM_FAKE_SCRIPT` | unset | absolute path of a scripted reply file for the `fake` provider (example: `test/integration/testdata/fake_model_script.json`) |
| `ANTHROPIC_API_KEY` | unset | read by the Anthropic SDK itself (or use an `ant auth login` profile); never logged |
| `QB_CREDENTIALS_DIR` | unset | absolute directory for `file:<tenant>/<name>` introspection DSNs |
| `QB_INTROSPECTION_TIMEOUT` | `30s` | bound for one gateway-side discovery (≤ 5m) |
| `QB_DSN_<TENANT>__<NAME>` | unset | operator-provided introspection DSNs referenced as `env:QB_DSN_…`; compose sets `QB_DSN_ALPHA_OUTFITTERS__SHOP` (read-only fixture role) |

Durations must be positive and ≤ 5m. Invalid values abort startup with every error listed.

## HTTP endpoints
`/v1` endpoints, authentication and errors: see [docs/api/README.md](api/README.md) and `api/openapi.yaml`.
Readiness also fails when metadata migrations are pending, drifted or unknown — run `querybridge migrate`.

- `GET|HEAD /healthz` → `200 {"status":"ok","service":"querybridge-gateway","version":"dev"}`
- `GET|HEAD /readyz` → `200 {"status":"ready","checks":{"metadata_store":"ok"}}` or `503 {"status":"not_ready","checks":{"metadata_store":"unavailable|timeout"}}`
- Other methods → 405 with `Allow`; unknown paths → 404.

## Fixture credentials (dev only)
`postgres / qb_dev_only_postgres`, `qb_meta / qb_dev_only_meta`, `qb_readonly / qb_dev_only_readonly`. Override via `.env` (see `.env.example`). Never reuse these anywhere else.
