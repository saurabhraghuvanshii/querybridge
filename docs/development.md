# Development guide

## Prerequisites
- Go ≥ 1.26.4 on PATH with `GOTOOLCHAIN=auto` (default); the pinned `go1.26.12` toolchain is downloaded automatically.
- Node ≥ 22.18 (26.7.0 pinned in `.nvmrc`) and npm. The SDK alone needs ≥ 22.12.
- For the playground's browser tests: Playwright's Chromium, once `npx playwright install chromium` in `playground/`.
- Docker with Compose v2 (`docker compose`).
- `curl` (integration script only). `psql` on the host is **not** required.

## Layout
```
cmd/querybridge/          gateway entry point (serve | migrate | keygen, -healthcheck, -version)
cmd/querybridge-mcp/      MCP server over stdio (docs/mcp.md)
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
internal/embed/           embedder interface: offline hashing embedder, OpenAI-compatible client
internal/vocab/           registered vocabulary, canonical IDs (Postgres + memory)
internal/graph/           relationship graph: join paths, cardinality, ranking
internal/retrieval/       chunking, exact + BM25 + pgvector search, index refresh, graph expansion, recall fixtures
internal/intent/          model engine: intent/v4 prompt, schema selection, join routes, answer envelope, repair loop, retries, deadlines
internal/agent/           analyses in several steps: agent/v2 prompt, typed tools, limits, checked answers
internal/adapter/         qb.adapter/v1 contract, capability negotiation, registry (docs/adapters)
internal/adapter/builtin/      the adapters compiled into the gateway; add your own here
internal/adapter/conformance/  conformance suite, shared query corpus and fixtures
internal/policy/          qb.policy/v1 access policies: parser, schema cut, authorization, row conditions, store (docs/policy)
internal/pgguard/         PostgreSQL second barrier: read-only tenant transactions, role check, RLS generator
internal/pgsql/           deterministic IR -> parameterized PostgreSQL compiler (golden SQL in testdata/golden)
internal/mongodb/         IR -> MongoDB aggregation pipeline, parameter binding (goldens in testdata/golden)
internal/efl/             Enterprise Filter Language: grammar, parser, checker, compiler
examples/adapters/        the tutorial's adapter; a Kubernetes prototype with a stand-in for the API server
examples/domains/         demo: PostgreSQL, EFL and Kubernetes through the MCP server
internal/pgexec/          runs compiled queries on PostgreSQL: pools per tenant credential, limits, cancellation, value encoding
internal/audit/           append-only record of execution attempts (Postgres + memory)
internal/gateway/         builds a gateway from its configuration; used by cmd/querybridge and pkg/querybridge
pkg/querybridge/          public Go package: the gateway as an http.Handler inside a host program
examples/embedded/        a host application with an embedded gateway
internal/telemetry/       OpenTelemetry spans and metrics, log handler (docs/operations/observability.md)
internal/mcpserver/       its tools: a client of the gateway's API
internal/limits/          rate limit and concurrency gate per tenant
internal/breaker/         circuit breaker for the model provider and the embedder
internal/buildinfo/       version stamping
test/integration/         DB-backed tests (build tag `integration`)
test/bench/               benchmarks and failure tests (scripts/bench.sh)
sdk/typescript/           ESM SDK (@querybridge/sdk, private)
playground/               Next.js playground: IR editor, server routes on the SDK, browser tests (docs/playground.md)
pkg/adapter/              public adapter contract for other Go modules (aliases of internal types)
pkg/adapter/conformance/  public conformance suite
examples/external-adapter/  an adapter in its own Go module
internal/eval/            evaluation: dataset loader, five architectures, metrics, live runs with a budget (docs/evaluation.md)
cmd/qbeval/               its command; runs SQL written by a model on the fixture only, never part of the gateway
eval/                     labeled dataset, baseline of the offline metrics, results
internal/compat/          tests that notice breaking changes (docs/compatibility.md)
deploy/                   compose file and settings for self-hosting (docs/operations/self-hosting.md)
fixtures/mongo/           users for the MongoDB test container
fixtures/postgres/        initdb script, schema/seed SQL, seed assertions
scripts/                  check.sh, integration.sh, eval.sh, rehearsal.sh, bench.sh, licenses.sh, charts.mjs, seed.sh, dev-keys.sh, lib.sh
docs/                     see the table in the README
.local/                   git-ignored dev secrets (API key file + token)
```

## Commands
| Command | What it does |
|---|---|
| `make check` / `scripts/check.sh` | tool versions, `go mod tidy -diff`, `go mod verify`, gofmt, go vet, staticcheck, race unit tests, offline evaluation against its baseline, build, external adapter example (tidy, vet, staticcheck, race tests), SDK and playground `npm ci` + lint + typecheck + tests + build, shell syntax, `docker compose config`, licences, charts, govulncheck, npm audit |
| `scripts/check.sh --skip-vuln` | same, without the networked vulnerability scans (reported as skipped) |
| `make integration` / `scripts/integration.sh` | fresh disposable compose project `querybridge-it` (ports 55433/18080): seed assertions, re-seed determinism, seed guard, Go integration tests, container health, SDK smoke test, migrate service + idempotent re-run, /v1 auth checks, host-integration example, gateway discovery vs CLI introspect+upload (same hash), offline `ir validate` of the IR corpus against a fresh snapshot, compiled-query result equivalence against reference SQL (as `qb_readonly`), the shared query corpus on PostgreSQL, MongoDB and EFL with equal rows, gateway validate/compile with `tenant_column`, access policies (roles, rows, stale plans, `QB_REQUIRE_POLICY`), row-level security and `pg check-role`, query execution (read-only, cancellation, limits, tenant pools, credentials, audit; and without credentials), telemetry sent to a stand-in collector and searched for private data, generation limits and the circuit breaker, questions to rows with the scripted model and a failure at each stage, an analysis in several steps compared with SQL (limits, injected text, cancellation), the embedded example, datasource persistence across restart, readiness fail-closed with DB stopped; tears down volumes on exit (`QB_KEEP_ENV=1` keeps it) |
| `make bench` / `scripts/bench.sh [cost\|vectors\|pipeline\|failures]` | benchmarks and failure tests against a disposable compose project (`qb-bench`, port 55716), about 50 minutes for all; writes `docs/benchmarks/results/*.json`. `QB_BENCH_QUICK=1` tries the script in under two minutes and writes to `.local`; `QB_BENCH_RUNS`, `QB_BENCH_OUT`, `QB_BENCH_PROJECT`, `QB_BENCH_DB_PORT` |
| `make eval` / `scripts/eval.sh` | evaluation on a disposable database (project `querybridge-eval`, port 55435, `QB_EVAL_PROJECT`/`QB_EVAL_DB_PORT` to change): offline metrics, gold queries, wrong answers, the live harness with scripted answers; no model is called. `--write` updates `eval/results/` ([guide](evaluation.md)) |
| `go run ./cmd/qbeval offline -update` | accept the current offline metrics as `eval/baseline.json` — review the diff |
| `make rehearsal` / `scripts/rehearsal.sh [--clean]` | builds the image from a copy of the tree, installs an older commit with `deploy/`, then backup, upgrade, restore and rollback (project `querybridge-rehearsal`, port 18090; `QB_REHEARSAL_*`). `--clean` also runs `check.sh` with empty caches ([release checklist](release.md)) |
| `scripts/licenses.sh` | rewrite [third-party.md](third-party.md) after a change of dependencies; `check.sh` compares it |
| `node scripts/charts.mjs` | redraw the charts of the [engineering report](engineering-report.md) from the results; `check.sh` compares them |
| `make playground` | register the demo shop, build and serve the playground on http://127.0.0.1:3000 (`make up` first) |
| `make playground-setup` | only register the demo shop: datasource, schema and access policy for both demo tenants; repeatable |
| `make playground-e2e` / `scripts/playground-e2e.sh` | browser tests against a stub gateway and a disposable compose project and a second gateway that runs queries (ports 55434, 18081, 3914-3918; `QB_PG_*` to change); removes everything it started |
| `cd examples/external-adapter && go test ./...` | test the external adapter; a module of its own, so `go test ./...` in the root does not include it (`scripts/check.sh` does) |
| `go test ./pkg/adapter -update` | rewrite the list of the public Go surface after an intended change; review the diff |
| `go test ./internal/compat -update` | rewrite the API and SDK baselines after an intended break |
| `make dev-keys` / `scripts/dev-keys.sh` | create `.local/api-keys.json` and `.local/dev-api-key` once (app `dev_host`, tenants `alpha_outfitters`+`beta_books`, scopes datasources read/write, query:generate, query:execute, analysis:run, schema read/write, policy read/write); an older key without `analysis:run` is replaced automatically; `--force` adds another key |
| `make up` / `make down` | start/stop the local dev environment (DB on 127.0.0.1:55432, one-shot `migrate`, gateway on 127.0.0.1:8080 with the fake engine) |
| `QB_EXECUTION=enabled make up` | the same, and the gateway runs queries on the fixture (`credential_ref` `env:QB_DSN_ALPHA_OUTFITTERS__SHOP`, `env:QB_DSN_BETA_BOOKS__SHOP`) |
| `go run ./examples/embedded` | host program with an embedded gateway on 127.0.0.1:8090; needs `make up`, the variables are in the file |
| `make demo-domains` | the [three-domain demo](mcp.md#demo-three-domains) through the MCP server, with a scripted model; needs `make up` |
| `make reset-db` | destroy the local volume and re-initialise from fixtures |
| `make seed` | re-create and re-seed `shop` in the running dev DB, then verify |
| `make migrate` | apply metadata migrations to the dev DB from the host |
| `make run` | dev keys + migrate, then run the gateway on the host (fake engine) |
| `go run ./cmd/querybridge keygen -app A -tenant T -scope S [-keys-file F]` | create an API key; prints the token once |
| `QB_INTROSPECT_DSN=… go run ./cmd/querybridge introspect -schema shop [-out f] [-upload -gateway URL -datasource ID -tenant T]` | introspect a schema with your own credentials; print, save (0600) or upload (API key from `QB_API_KEY`) |
| `go run ./cmd/querybridge ir validate -schema snapshot.json [-overrides o.json] plan.json` | validate a qb.ir/v1 plan offline (`-` reads stdin); prints `{valid, issues, warnings, ir (canonical), snapshot_sha256, effective_sha256}`; exit 1 when invalid |
| `go run ./cmd/querybridge ir compile -adapter K -schema snapshot.json [-overrides o.json] [-tenant-column C -tenant T] [-now RFC3339] plan.json` | compile a plan offline with one adapter; prints `{valid, issues, warnings, query}`; exit 1 when invalid or unsupported |
| `QB_INTROSPECT_DSN=… go run ./cmd/querybridge pg check-role -schema shop [-strict]` | report what the role can do besides reading; exit 1 when it can write or bypass row-level security (`-strict`: also when row-level security is missing) |
| `go run ./cmd/querybridge pg rls -snapshot s.json -tenant-column C -role R` | print row-level security policies for review; never runs them |
| `go test ./internal/policy -run '^$' -fuzz FuzzDecode -fuzztime 60s` | fuzz the policy parser (not part of `make check`) |
| `go test ./internal/pgexec -run '^$' -fuzz FuzzArray -fuzztime 60s` | fuzz the PostgreSQL array parser (not part of `make check`) |
| `go run ./cmd/querybridge adapters` | print the manifests of the adapters in this build |
| `go test ./internal/efl -run '^$' -fuzz FuzzParse -fuzztime 60s` | fuzz the EFL parser (not part of `make check`) |
| `go test ./internal/mongodb -update` | regenerate `internal/mongodb/testdata/golden/` after an intended compiler change — review every diff |
| `go test ./internal/ir -run '^$' -fuzz FuzzCheck -fuzztime 60s` | fuzz the IR parser/validator (not part of `make check`) |
| `go test ./internal/ir -update` | regenerate `internal/ir/testdata/canonical/` after an intended change to the IR canonical form — review the diff |
| `go test ./internal/retrieval -run TestRecall -v` | recall and prompt size of retrieval against the full schema, on the synthetic fixture. Set `QB_TEST_EMBED_BASE_URL` (loopback IP only), `QB_TEST_EMBED_MODEL` and `QB_TEST_EMBED_DIMENSIONS` to also measure a local embedding model |
| `go test ./internal/retrieval -run TestGraphRecall -v` | search alone against search plus graph expansion, on the synthetic fixtures |
| `go test ./internal/retrieval -run '^$' -bench 'Retrieve\|Graph'` | latency of lexical retrieval and of graph expansion by schema size |
| `go test ./internal/retrieval -run '^$' -fuzz FuzzRetrieve -fuzztime 60s` | fuzz tokenizing, chunking and ranking (not part of `make check`) |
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
| `QB_METADATA_TIMEOUT` | `5s` | one use of the metadata store; then 503 `service_unavailable` |
| `QB_METADATA_MAX_CONNS` | `4` | connections to the metadata store, 1–1000 |
| `QB_TELEMETRY` | `disabled` | `otlp` exports traces and metrics; the rest is set with the standard `OTEL_*` variables ([guide](operations/observability.md)) |
| `QB_RATE_LIMIT` | `600` | requests per tenant and minute, 0 for no limit. This and the next three count per process |
| `QB_GENERATION_RATE_LIMIT` | `60` | questions per tenant and minute, 0 for no limit |
| `QB_GENERATION_CONCURRENCY` | `32` | questions answered at once; more get 503 `generation_busy` |
| `QB_GENERATION_TENANT_CONCURRENCY` | `8` | the same per tenant (429 `rate_limited`); ≤ `QB_GENERATION_CONCURRENCY` |
| `QB_BREAKER_FAILURES` | `5` | failed calls in a row after which the model provider, or the embedding server, is not called for a while; 0 switches this off |
| `QB_BREAKER_COOLDOWN` | `30s` | how long |
| `QB_API_KEYS_FILE` | unset | JSON key file (hashes only). Unset ⇒ every `/v1` request is 401; invalid ⇒ startup aborts |
| `QB_ENGINE` | `unavailable` | `unavailable` (503 `engine_unavailable`), `fake` (deterministic, `simulated: true`) or `model` (LLM pipeline, below) |
| `QB_REQUIRE_POLICY` | `false` | `true` refuses queries to datasources without an access policy (403 `policy_required`); recommended in production |
| `QB_EXECUTION` | `disabled` | `enabled` lets the gateway run queries ([guide](api/README.md#6-running-queries)); needs `QB_METADATA_DATABASE_URL`. The other `QB_EXECUTION_*` settings are only read then |
| `QB_EXECUTION_REQUIRE_RLS` | `false` | `true` refuses database roles that row-level security does not restrict to one tenant; recommended in production. Roles that can write are always refused |
| `QB_EXECUTION_TIMEOUT` | `20s` | one execution, connecting included; the response's write deadline is this + 10s |
| `QB_EXECUTION_STATEMENT_TIMEOUT` | `15s` | the statement; ≤ `QB_EXECUTION_TIMEOUT` |
| `QB_EXECUTION_LOCK_TIMEOUT` | `2s` | waiting for a lock; ≤ `QB_EXECUTION_TIMEOUT` |
| `QB_EXECUTION_CONCURRENCY` | `16` | queries at once; more get 503 `execution_busy` |
| `QB_EXECUTION_TENANT_CONCURRENCY` | `4` | the same per tenant; also the connections per tenant credential |
| `QB_EXECUTION_MAX_POOLS` | `32` | connection pools (one per tenant credential) kept open |
| `QB_EXECUTION_MAX_ROWS` | `1000` | rows returned, 1–1000; more are cut (`truncated`) |
| `QB_EXECUTION_MAX_BYTES` | `2097152` | size of the encoded rows, 1 KiB–6 MiB; more is cut |
| `QB_AGENT` | `disabled` | `enabled` allows [analyses](api/README.md#analyses); needs `QB_ENGINE=model` and `QB_EXECUTION=enabled`. The other `QB_AGENT_*` settings are only read then. They are maximums per analysis; a request can ask for less |
| `QB_AGENT_SEND_ROWS` | `false` | `true` **sends rows of query results** to an external model, and values from them to an external embedding provider. Otherwise such a model only sees columns and row counts. No effect if both are on this machine |
| `QB_AGENT_MAX_STEPS` | `12` | calls to the model by the agent, corrections included, 1–100 |
| `QB_AGENT_MAX_TOOL_CALLS` | `24` | 1–200 |
| `QB_AGENT_MAX_QUERIES` | `6` | executed queries, 1–50 |
| `QB_AGENT_MAX_ROWS` | `200` | rows read over all queries, 1–1000 |
| `QB_AGENT_MAX_TOKENS` | `200000` | input and output tokens of all model calls, those of generating queries included, 1000–5000000 |
| `QB_AGENT_TIMEOUT` | `2m` | the whole analysis, ≤ 5m; the response's write deadline is this + 10s |
| `QB_LLM_PROVIDER` | unset | `model` engine only, required: `anthropic` or `fake` |
| `QB_LLM_ALLOW_EXTERNAL` | `false` | must be `true` for `anthropic`: every request sends the question and the effective schema, or the part that matches the question, to Anthropic |
| `QB_LLM_MODEL` | `claude-opus-5-5` | provider model ID |
| `QB_LLM_EFFORT` | `medium` | `low`, `medium`, `high`, `xhigh`, `max` |
| `QB_LLM_MAX_TOKENS` | `16000` | per response, 256–128000 |
| `QB_LLM_TIMEOUT` | `60s` | whole generation (retries and repairs included); generate's write deadline is this + 10s |
| `QB_LLM_ATTEMPT_TIMEOUT` | `45s` | one provider call; ≤ `QB_LLM_TIMEOUT` |
| `QB_LLM_MAX_REPAIRS` | `2` | rejected answers sent back for repair, 0–5 |
| `QB_LLM_MAX_RETRIES` | `2` | retries per call after rate limits, outages or attempt timeouts, 0–5 |
| `QB_LLM_MAX_PROMPT_BYTES` | `262144` | system prompt budget (16 KiB–4 MiB); schemas over it are searched for the relevant part, or get 422 `prompt_budget_exceeded` with `QB_RETRIEVAL=off` |
| `QB_LLM_BASE_URL` | unset | provider endpoint override; https only (http for loopback) |
| `QB_LLM_FAKE_SCRIPT` | unset | absolute path of a scripted reply file for the `fake` provider (example: `test/integration/testdata/fake_model_script.json`) |
| `ANTHROPIC_API_KEY` | unset | read by the Anthropic SDK itself (or use an `ant auth login` profile); never logged |
| `QB_RETRIEVAL` | `auto` | `model` engine: `auto` (whole schema when small, otherwise the matching part), `always` (always select) or `off` (always whole) |
| `QB_RETRIEVAL_FULL_SCHEMA_BYTES` | `65536` | largest rendered schema `auto` sends whole |
| `QB_RETRIEVAL_MAX_RESOURCES` | `8` | tables and views selected per question, connecting tables included |
| `QB_EMBED_PROVIDER` | `none` | `none` (lexical search only), `local` (offline; compares spelling, not meaning; for tests) or `openai` (any OpenAI-compatible `/embeddings` endpoint) |
| `QB_EMBED_BASE_URL` | unset | `openai` only, required; https, or http on loopback |
| `QB_EMBED_ALLOW_EXTERNAL` | `false` | must be `true` for any non-loopback URL: metadata, vocabulary and questions are sent there |
| `QB_EMBED_MODEL`, `QB_EMBED_DIMENSIONS` | unset | `openai` only, required; answers with another vector size are rejected |
| `QB_EMBED_API_KEY` | unset | `openai` only; never logged |
| `QB_EMBED_QUERY_TIMEOUT` | `3s` | embedding and searching one question; on failure the search is lexical |
| `QB_EMBED_REFRESH_TIMEOUT` | `2m` | one index refresh |
| `QB_CREDENTIALS_DIR` | unset | absolute directory for `file:<tenant>/<name>` DSNs |
| `QB_INTROSPECTION_TIMEOUT` | `30s` | bound for one gateway-side discovery (≤ 5m) |
| `QB_DSN_<TENANT>__<NAME>` | unset | operator-provided DSNs for introspection and execution, referenced as `env:QB_DSN_…`; compose sets `QB_DSN_ALPHA_OUTFITTERS__SHOP` and `QB_DSN_BETA_BOOKS__SHOP` (read-only fixture role) |

The settings of `querybridge-mcp` are in [mcp.md](mcp.md#set-up).

Durations must be positive and ≤ 5m. Invalid values abort startup with every error listed.

### pgvector and existing local databases
Migration 0004 stores embeddings in pgvector columns, so the metadata role needs the extension and `USAGE` on its schema. New databases get both from `fixtures/postgres/sql/02_metadata.sql`. For a dev volume created before phase 07, run `make reset-db` (destroys local data), or once as superuser on `querybridge_meta`: `GRANT USAGE ON SCHEMA public TO qb_meta;`.

## HTTP endpoints
`/v1` endpoints, authentication and errors: see [docs/api/README.md](api/README.md) and `api/openapi.yaml`.
Readiness also fails when metadata migrations are pending, drifted or unknown — run `querybridge migrate`.

- `GET|HEAD /healthz` → `200 {"status":"ok","service":"querybridge-gateway","version":"dev"}`
- `GET|HEAD /readyz` → `200 {"status":"ready","checks":{"metadata_store":"ok"}}` or `503 {"status":"not_ready","checks":{"metadata_store":"unavailable|timeout"}}`
- Other methods → 405 with `Allow`; unknown paths → 404.

## Fixture credentials (dev only)
`postgres / qb_dev_only_postgres`, `qb_meta / qb_dev_only_meta`, `qb_readonly / qb_dev_only_readonly` (PostgreSQL, and MongoDB in the integration tests), MongoDB `root / qb_dev_only_mongo`. Override via `.env` (see `.env.example`). Never reuse these anywhere else.
