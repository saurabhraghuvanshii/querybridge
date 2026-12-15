# ADR 0001 — Go modular monolith gateway

Status: proposed (phase 01)

## Context
The gateway will host schema discovery, retrieval, graph expansion, LLM orchestration, validation, policy, compilation and optional execution. These modules share request context (principal, tenant, schema/policy versions, deadlines) and must be revalidated together. There is no evidence yet of independent scaling needs.

## Decision
A single Go binary (`cmd/querybridge`) with modules under `internal/`, each behind small explicit interfaces and constructor-injected dependencies. `internal/` prevents external import, so module APIs can evolve until they are deliberately versioned.

Phase 01 modules: `config` (validated env config, typed errors), `health` (liveness/readiness, fail-closed), `httpserver` (routes and middleware), `metastore` (metadata DB pool and probe), `buildinfo`. Later phases add `registry`, `ir`, `compiler/postgres`, `retrieval`, `graph`, `llm`, `policy`, `execution`, `agent` — created only when they hold real code.

Conventions: `context.Context` first on every I/O call; typed/sentinel errors matched with `errors.Is/As`; table-driven tests; `log/slog` JSON logs with redaction; `net/http` standard library routing (Go 1.22+ method patterns) instead of a router dependency.

## Consequences
- One deployable, one process to secure and observe; in-process calls keep policy enforcement on a single code path.
- Splitting a module out later requires an explicit interface boundary, which `internal/` packages already approximate.
- Module path `github.com/saurabhraghuvanshii/querybridge` is an assumption derived from the local Git user; renaming is a mechanical `go mod edit` + import rewrite.

## Alternatives
- Microservices per stage — rejected: network hops between validation and policy create more places to bypass checks and add operational cost without measured need.
- Third-party HTTP router (chi, gin) — rejected for now: stdlib routing covers method/path matching; revisit if middleware needs grow.
