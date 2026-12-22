# Architecture decision records

Format: context, decision, consequences, alternatives. Status values: proposed, accepted, superseded.
All records are marked **proposed**. A decision counts as accepted once the owner approves its phase; changing the status here is up to the owner. By topic: foundations 0001–0006, API 0007–0010, schema and plans 0011–0013, model and search 0014–0016, adapters 0017 and 0026, access and execution 0018–0021, ways in 0022–0023, operation and measurement 0024–0025. How they fit together: [engineering report](../engineering-report.md).

| ADR | Title | Status |
|---|---|---|
| [0001](0001-modular-monolith-go-gateway.md) | Go modular monolith gateway | proposed |
| [0002](0002-postgres-pgvector-metadata-and-fixture-separation.md) | PostgreSQL + pgvector metadata store, separate from datasources | proposed |
| [0003](0003-esm-typescript-sdk-zero-runtime-deps.md) | ESM TypeScript SDK with zero runtime dependencies | proposed |
| [0004](0004-generation-only-default-fail-closed.md) | Generation-only default and fail-closed posture | proposed |
| [0005](0005-tool-pinning-and-local-ci.md) | Pinned toolchain and local CI scripts | proposed |
| [0006](0006-deterministic-synthetic-multitenant-fixtures.md) | Deterministic synthetic multi-tenant fixtures | proposed |
| [0007](0007-api-key-and-principal-headers.md) | API keys plus server-asserted principal headers | proposed |
| [0008](0008-versioned-api-contract-and-typed-errors.md) | Versioned API contract and typed errors | proposed |
| [0009](0009-deployment-modes-and-engines.md) | Deployment modes and query engines | proposed |
| [0010](0010-embedded-metadata-migrations.md) | Embedded, checksummed metadata migrations | proposed |
| [0011](0011-schema-registry-and-introspection.md) | Schema registry, permission-scoped introspection, two discovery paths | proposed |
| [0012](0012-typed-query-ir.md) | Typed query IR (qb.ir/v1): closed operators, explicit relationships, typed literals, two-valued nulls | proposed |
| [0013](0013-deterministic-postgresql-compiler.md) | Deterministic PostgreSQL compiler; opt-in tenant_column scoping on every table | proposed |
| [0014](0014-llm-intent-pipeline.md) | LLM intent pipeline: provider abstraction, structured envelope, validation-driven repair, bounded retries | proposed |
| [0015](0015-schema-and-vocabulary-retrieval.md) | Schema and vocabulary retrieval: content-addressed embeddings, exact, lexical and vector search | proposed |
| [0016](0016-graph-schema-retrieval.md) | Graph-based schema retrieval: connecting tables, safe join routes, ambiguity | proposed |
| [0017](0017-adapter-platform.md) | Adapter platform: one contract, declared capabilities, a custom DSL and MongoDB | proposed |
| [0018](0018-policy-engine.md) | Policy engine: grants per role, schema cut before use, row conditions in every adapter, plan IDs, PostgreSQL as second barrier | proposed |
| [0019](0019-query-execution.md) | Query execution: off by default, only freshly authorized plans, tenant pools, deadlines, caps, audit; embedded gateway | proposed |
| [0020](0020-query-pipeline.md) | One pipeline from question to rows: fixed stages, `execute` option on generate, provenance per stage | proposed |
| [0021](0021-bounded-analysis.md) | Bounded agent for questions that take several queries: typed tools, hard limits, facts apart from inferences | proposed |
| [0022](0022-playground.md) | Playground: SDK in the server, fixed list of users, an editor that keeps what it does not understand | proposed |
| [0023](0023-mcp-server.md) | MCP server as a client of the API, rows off by default; Kubernetes prototype | proposed |
| [0024](0024-reliability-and-observability.md) | Reliability and observability: telemetry without private data, limits per tenant, circuit breakers, no cache, exact vector search | proposed |
| [0025](0025-evaluation.md) | Evaluation: labeled questions, five architectures, a strict offline gate, budgeted live runs | proposed |
| [0026](0026-public-adapter-surface-and-compatibility.md) | Public adapter packages and guarded compatibility | proposed |
