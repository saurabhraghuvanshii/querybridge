# ADR 0008 — Versioned API contract, typed errors and strict input

Status: proposed (phase 02)

## Context
Integrators need a stable, machine-checkable contract. Later phases replace the engine behind the endpoints without changing their shape.

## Decision
- **Source of truth:** `api/openapi.yaml` (OpenAPI 3.0.3). A Go contract test loads it with kin-openapi (v0.153.0, test-only) and checks:
  - the spec itself is valid;
  - the router serves exactly the spec's `/v1` operations;
  - the `ErrorCode` and `Scope` enums equal the Go constants;
  - every response from the real handlers — status, headers and body — validates against the operation. Undocumented statuses fail.
- **Versioning:** the major version is in the path (`/v1`). Every `/v1` response carries `QB-API-Version: 1`, including 401s. Clients may pin with the same request header; any other value returns 400 `unsupported_api_version`. Inside v1, changes are additive only: new optional fields, endpoints and error codes. Removals or renames require `/v2` or a documented migration. The spec is marked `1.0.0-draft.1`. While it is a draft, breaking changes are allowed but must be recorded in `docs/api/CHANGELOG.md`.
- **IR placeholder:** `ir` objects carry `version: "qb.ir/v0-draft"`, and only that field is contractual. Phase 04 defines the typed IR and its version string.
- **Error envelope:** `{"error":{"code","message","request_id","details":[{"field","reason"}]}}`. There are 16 stable codes (see the spec). Messages are safe for callers and never contain SQL, hostnames, secrets or rejected values. Unknown internal errors become `internal_error` and are logged server-side.
- **Strict input:**
  - `Content-Type: application/json` is required (415 otherwise);
  - bodies are capped at 64 KiB (413);
  - exactly one JSON object, with unknown fields rejected;
  - unknown query parameters are rejected;
  - wrong methods get a JSON 405 with `Allow`, and unknown `/v1` paths a JSON 404.
- **Order of checks:** version → authentication → principal → scope → body → resource lookup → mode. Unauthenticated callers learn nothing, not even whether a path exists.
- **Tenant isolation of resources:** another tenant's datasource and a malformed id both return the same 404.

## Consequences
- The contract test makes spec drift a test failure. A negative control was run: removing a field from the spec failed the suite.
- kin-openapi and its dependencies appear in `go.mod` but are imported only from `_test.go` files, so they are not in the gateway binary.
- Hand-written SDK types must be kept in sync with the spec. The SDK example run against the real gateway in `scripts/integration.sh` catches drift in practice. Code generation can replace this later.
