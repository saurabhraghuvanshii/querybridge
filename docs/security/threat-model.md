# QueryBridge threat model

Status: v0 (phase 01). Revisit at phases 02, 06, 10, 11, 13 and 15. Method: assets, trust boundaries, STRIDE per boundary, mitigations mapped to the phase that delivers them. "Implemented" means code and tests exist in this repository today.

## Assets
- Customer datasource rows (highest value) and datasource credentials.
- Tenant isolation guarantees and per-principal field/row permissions.
- Control-plane metadata: schema snapshots, comments, vocabulary, embeddings (may reveal business structure).
- LLM provider credentials and prompts (contain schema excerpts).
- Audit logs and request logs.

## Actors
Legitimate end user; integrating application (trusted for identity assertions over an authenticated channel); malicious end user (prompt injection, tenant spoofing); malicious tenant; compromised or misbehaving LLM; poisoned schema metadata (comments/column names authored by someone else); network attacker; operator with log access.

## Trust boundaries
1. Host application → gateway HTTP API.
2. Gateway → LLM provider (output untrusted).
3. Gateway → metadata store.
4. Gateway → customer datasource (execution, optional).
5. Adapter code → gateway (trusted developer code; third-party adapters must be isolated before hosting).
6. Gateway → logs/telemetry.

## STRIDE analysis

| # | Threat | Boundary | Mitigation | Phase | State |
|---|---|---|---|---|---|
| S1 | Spoofed tenant/principal in request body | 1 | Identity derived server-side from authenticated context; body tenant fields ignored/rejected | 02, 10 | planned |
| S2 | Gateway reachable from untrusted networks | 1 | Default listen `127.0.0.1:8080`; compose binds host ports to loopback | 01 | **implemented** |
| T1 | SQL injection via values | 4 | Values only as bind parameters; compiler never interpolates | 05 | planned (pgx parameter use demonstrated in integration test) |
| T2 | Injection via identifiers from model/metadata | 2, 4 | Identifiers only from trusted registry allowlist, always quoted | 03, 05 | planned |
| T3 | Prompt injection in user text or schema comments | 2 | Model output parsed into typed IR; validated, policy-checked; no raw SQL in IR | 04, 06, 10 | planned |
| T4 | Client returns modified SQL for execution | 1, 4 | Never execute client SQL; execution bound to IR, principal, schema/policy version, expiry | 11 | planned |
| T5 | Tampering with fixture/seed in wrong database | dev | Schema/seed scripts guarded to `shop_fixture` | 01 | **implemented** |
| R1 | Unattributable queries | 6 | Request IDs on every response and log line; audit events | 01 (IDs), 11 (audit) | **partial** |
| I1 | Cross-tenant data read | 4 | Tenant-scoped policy, RLS, pool tenant reset; fixture composite FKs reject cross-tenant references | 01 (structural), 10, 11 | **partial** |
| I2 | Credentials in logs/errors | 6 | DSNs redacted (password and query params); config errors never echo values; readiness bodies omit error detail; access logs omit query strings; panic values not logged | 01 | **implemented** |
| I3 | Request-ID header used for log injection | 6 | Client IDs restricted to `[A-Za-z0-9._-]{1,64}`, otherwise replaced | 01 | **implemented** |
| I4 | Metadata/schema leaked to LLM provider | 2 | Permission-scoped retrieval; fake provider by default; live providers opt-in | 06, 07 | planned |
| I5 | Sensitive results cached cross-tenant | — | Tenant/schema/policy/model-versioned cache keys; no result caching by default | 16 | planned |
| I6 | Response sniffing/framing of gateway responses | 1 | `nosniff`, `Cache-Control: no-store`, CSP `default-src 'none'`, `X-Frame-Options: DENY` | 01 | **implemented** |
| D1 | Slowloris / oversized headers | 1 | ReadHeaderTimeout, Read/Write/Idle timeouts, 32 KiB header cap | 01 | **implemented** |
| D2 | Unbounded scans / runaway queries | 4 | Execution role `statement_timeout=5s`, idle-in-tx timeout, connection limit; complexity and row limits | 01 (role), 10, 11 | **partial** |
| D3 | Readiness probe hangs | 3 | Per-probe deadline; concurrent checks; panic containment | 01 | **implemented** |
| D4 | LLM cost exhaustion | 2 | Token/step/time budgets, retry budgets | 06, 13, 16 | planned |
| E1 | Generated write/DDL statements | 4 | `qb_readonly`: SELECT-only grants and read-only default transactions (tested: writes fail with 25006/42501); IR has no write operations | 01 (role), 04 | **partial** |
| E2 | Execution role reaches control plane | 3, 4 | `qb_readonly` has no CONNECT on `querybridge_meta`; `PUBLIC` CONNECT revoked | 01 | **implemented** |
| E3 | Container escape / privilege | — | Distroless static image, non-root user, read-only rootfs, `cap_drop: ALL`, `no-new-privileges` | 01 | **implemented** (compose) |
| E4 | Agent mode tool abuse | 2 | Typed tool registry, no shell/SQL/network tools, same policy engine | 13 | planned |
| E5 | Malicious third-party adapter | 5 | Adapters are trusted developer code; isolate before hosting third-party adapters | 09 | planned |

## Known gaps after phase 01
- No authentication on any endpoint yet; only unauthenticated health endpoints exist, which expose service name and version. Acceptable while bound to loopback; revisit in phase 02.
- No RLS on fixture tables yet; tenant isolation is only structural (FKs).
- Dev passwords are static defaults in `compose.yaml` (`qb_dev_only_*`) and `sslmode=disable` is used on the private compose network — local use only.
- The metadata pool connects as the schema owner `qb_meta`; a separate least-privilege runtime role for metadata reads/writes is deferred to the migration work in phase 03.
