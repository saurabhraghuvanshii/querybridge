# QueryBridge

Embeddable developer infrastructure for turning natural language into validated, typed query plans over your own data sources. **Status: phase 12 deterministic query mode** — a Go gateway with an authenticated, tenant-isolated, versioned `/v1` API (datasource registration, permission-scoped PostgreSQL schema discovery via CLI or gateway, versioned snapshots with diffs and developer overrides, generate/validate contracts), a typed query IR (`qb.ir/v1`) with a strict parser and a schema-aware validator ([docs/ir/README.md](docs/ir/README.md)), a deterministic compiler from IR to parameterized PostgreSQL with opt-in per-datasource tenant scoping (`tenant_column`) used by generate/validate, a model-backed intent pipeline (`QB_ENGINE=model`: authorized schema prompt, structured answer envelope, validation-driven repair, bounded retries and deadlines; Anthropic adapter opt-in, scripted fake provider for tests — [ADR 0014](docs/adr/0014-llm-intent-pipeline.md)), schema and vocabulary retrieval for large schemas (exact, BM25 and optional pgvector search, registered value aliases, embedding outages degrade to lexical search — [ADR 0015](docs/adr/0015-schema-and-vocabulary-retrieval.md)), graph expansion that adds connecting tables and offers only joins that cannot inflate aggregates ([ADR 0016](docs/adr/0016-graph-schema-retrieval.md)), an adapter platform that compiles the same IR to PostgreSQL, a MongoDB subset and a custom filter language, refuses what a target cannot express, and takes your own adapters ([docs/adapters](docs/adapters/README.md), [ADR 0017](docs/adr/0017-adapter-platform.md)), access policies per role for tables, columns, rows and limits, applied before the model sees the schema and again to every query ([docs/policy](docs/policy/README.md), [ADR 0018](docs/adr/0018-policy-engine.md)), optional execution on PostgreSQL that is off by default, read-only, bounded and audited ([docs/api](docs/api/README.md#6-running-queries), [ADR 0019](docs/adr/0019-query-execution.md)), one fixed pipeline from question to query and, on request, rows ([ADR 0020](docs/adr/0020-query-pipeline.md)), a Go package to embed the gateway in a host program ([example](examples/embedded/main.go)), public Go packages to embed the gateway and to write adapters in other repositories ([pkg/adapter](pkg/adapter), [guide](docs/adapters/authoring.md)), a browser playground with editable filters ([docs/playground.md](docs/playground.md)), an ESM TypeScript SDK, and a synthetic multi-tenant PostgreSQL + pgvector fixture environment. **No live model or embedding call has been made**: answer quality on real questions is unmeasured until the evaluation phase. API guide: [docs/api/README.md](docs/api/README.md).

## Quick start
```bash
make check        # static analysis, unit tests, builds, vuln scans
make integration  # disposable Docker environment + integration tests
make up           # dev API key + local DB (127.0.0.1:55432) + migrations + gateway (127.0.0.1:8080)
QB_GATEWAY_URL=http://127.0.0.1:8080 QB_API_KEY=$(cat .local/dev-api-key) \
  node sdk/typescript/examples/host-integration.mjs   # after building the SDK (cd sdk/typescript && npm ci && npm run build)
curl -s http://127.0.0.1:8080/readyz
```

Try it in the browser: `make playground`, then open http://127.0.0.1:3000. Ask a question, change the filters and see the query. Answers of the fake engine are marked as simulated.

How it compares with other tools: [docs/product/comparison.md](docs/product/comparison.md). Who it is for and what is still open: [docs/product/positioning.md](docs/product/positioning.md). What may change between versions: [docs/compatibility.md](docs/compatibility.md).

See [docs/development.md](docs/development.md) for prerequisites and commands, [docs/product/charter.md](docs/product/charter.md) for scope and non-goals, [docs/adr/](docs/adr/README.md) for decisions and [docs/security/threat-model.md](docs/security/threat-model.md) for the threat model.

## Working on this repository
`AGENTS.md` is the canonical coding-agent contract; `agent.md` is an identical compatibility copy — keep both synchronized. The phase plan lives in the local, Git-ignored `.plan/` directory; keep a separate backup of it. The owner performs all Git operations.
