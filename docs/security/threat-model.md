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
| S1 | Spoofed tenant/principal in request body | 1 | Identity derived server-side: API key (hash-only storage) + `QB-Tenant` checked against the key's tenant allowlist (403 `tenant_not_allowed`); repeated identity headers rejected; identity fields in bodies rejected (`forbidden_field`); strict JSON (unknown fields rejected). Contract test covers every endpoint | 02, 10 | **implemented** (authN/tenant); policy in 10 |
| S3 | Stolen/guessed API key | 1 | 256-bit secrets; SHA-256 hash only at rest; constant-time compare incl. dummy compare for unknown ids; uniform 401 for every key failure; expiry/disable flags; secrets never logged (tested) | 02 | **implemented** (no hot reload/revocation API yet) |
| S4 | Key used outside its authority | 1 | Per-key scopes enforced per route (403 `insufficient_scope`); empty/absent key file ⇒ everything 401 | 02 | **implemented** |
| S2 | Gateway reachable from untrusted networks | 1 | Default listen `127.0.0.1:8080`; compose binds host ports to loopback | 01 | **implemented** |
| T1 | SQL injection via values | 4 | Values only as bind parameters; compiler never interpolates | 05 | planned (pgx parameter use demonstrated in integration test) |
| T2 | Injection via identifiers from model/metadata | 2, 4 | Identifiers only from trusted registry allowlist, always quoted. Phase 03: registry identifiers validated (1-63 bytes, no dots/control chars), resource IDs unambiguous. Phase 04: IR identifiers (resources, columns, relationship IDs) are resolved against the registry, so `lower(email)`, `*` or `x; DROP …` are simply unknown names; aliases restricted to `^[a-z_][a-z0-9_]{0,62}$`; quoting/compilation in 05 | 03, 04, 05 | **partial** (registry + IR) |
| T3 | Prompt injection in user text or schema comments | 2 | Model output parsed into typed IR; validated, policy-checked; no raw SQL in IR. Phase 04: IR is a closed vocabulary (17 operators, 6 aggregates); unknown keys, SQL/expression keys (`raw_expression_rejected`), identity keys and unsupported extensions rejected; every identifier must resolve in the permission-scoped effective schema; literals typed per column. Injected text can at most produce a *valid plan over visible data*, which policy (10) must still authorize | 04, 06, 10 | **partial** (IR boundary) |
| T4 | Client returns modified SQL for execution | 1, 4 | Never execute client SQL; execution bound to IR, principal, schema/policy version, expiry. Phase 02: `/v1/queries/execute` always 403 `execution_disabled`; the API accepts IR only, never SQL | 02 (disabled), 11 | **partial** |
| T7 | Tampered or forged schema snapshots | 3, 1 | Snapshots immutable (UPDATE trigger), content-hashed and re-verified on every read (fail closed); uploads need `schema:write`; derived fields (capabilities, cardinality, ids) recomputed server-side, never trusted; composite FK binds rows to the datasource's tenant | 03 | **implemented** |
| T8 | Malicious schema metadata (prompt injection in comments/names) | 3 → 2 | Stored and returned as untrusted data; size/charset limits, control characters stripped; must be treated as untrusted model input in 06/07 | 03, 06, 07 | **partial** |
| T9 | Parser differential on IR (duplicate keys, invalid UTF-8, trailing data) lets two components read different plans | 1, 2 | IR tokenized strictly before typing: duplicate keys, invalid UTF-8, trailing data rejected; canonical re-encoding after validation is a tested fixed point (golden files + fuzzing) so downstream components consume one form | 04 | **implemented** |
| T6 | Metadata schema drift / tampered migrations | 3 | Embedded checksummed migrations under advisory lock; readiness 503 on pending, drifted or unknown versions; DB CHECK constraints backstop validation | 02 | **implemented** |
| T5 | Tampering with fixture/seed in wrong database | dev | Schema/seed scripts guarded to `shop_fixture` | 01 | **implemented** |
| R1 | Unattributable queries | 6 | Request IDs on every response and log line; audit events | 01 (IDs), 11 (audit) | **partial** |
| I1 | Cross-tenant data read | 4 | Tenant-scoped policy, RLS, pool tenant reset; fixture composite FKs reject cross-tenant references | 01 (structural), 10, 11 | **partial** |
| I2 | Credentials in logs/errors | 6 | DSNs redacted (password and query params); config errors never echo values; readiness bodies omit error detail; access logs omit query strings; panic values not logged | 01 | **implemented** |
| I3 | Request-ID header used for log injection | 6 | Client IDs restricted to `[A-Za-z0-9._-]{1,64}`, otherwise replaced | 01 | **implemented** |
| I7 | Introspection reveals objects the role cannot read | 4 → 3 | Only schemas with USAGE, relations with any SELECT column privilege, columns with SELECT; keys/indexes/checks/FKs kept only if all referenced columns/targets are visible; omissions reported as counts, missing vs inaccessible schemas indistinguishable; comments of invisible objects never read. Integration test with column-level grants + mutation tests | 03 | **implemented** (comments of *visible* objects may mention hidden ones) |
| I8 | Tenant uses gateway to read another tenant's or the gateway's credentials (SSRF-like) | 1, 4 | `introspection_credential_ref` confined to `env:QB_DSN_<TENANT>__<NAME>` / `file:<tenant>/<name>` under `QB_CREDENTIALS_DIR` (os.Root, no symlink escape); checked at registration and on use; `vault:` refused; DSNs set only by operators; errors redacted to SQLSTATE; secrets never logged or returned | 03 | **implemented** |
| I9 | Cross-tenant registry access | 1 | Every registry query filters tenant; composite FK (tenant_id, datasource_id); another tenant's datasource ⇒ 404 on every schema route (contract + integration tests) | 03 | **implemented** |
| I4 | Metadata/schema leaked to LLM provider | 2 | Permission-scoped retrieval; fake provider by default; live providers opt-in | 06, 07 | planned |
| I5 | Sensitive results cached cross-tenant | — | Tenant/schema/policy/model-versioned cache keys; no result caching by default | 16 | planned |
| I6 | Response sniffing/framing of gateway responses | 1 | `nosniff`, `Cache-Control: no-store`, CSP `default-src 'none'`, `X-Frame-Options: DENY` | 01 | **implemented** |
| D1 | Slowloris / oversized headers | 1 | ReadHeaderTimeout, Read/Write/Idle timeouts, 32 KiB header cap | 01 | **implemented** |
| D2 | Unbounded scans / runaway queries | 4 | Execution role `statement_timeout=5s`, idle-in-tx timeout, connection limit; complexity and row limits | 01 (role), 10, 11 | **partial** |
| D3 | Readiness probe hangs | 3 | Per-probe deadline; concurrent checks; panic containment | 01 | **implemented** |
| D5 | Oversized/abusive API input | 1 | 64 KiB body cap (413), content-type check (415), question ≤2000 chars, `max_rows` ≤1000, list limit ≤100, ≤32 roles | 02 | **implemented** (no rate limiting yet) |
| D7 | Pathological IR (deep nesting, huge IN lists, many joins, aggregate inflation) | 2, 4 | IR ≤64 KiB, JSON depth 64 / 5000 values, predicate depth 10 / 200 nodes, ≤100 IN values, ≤3 relationship steps, field paths to-one only (no row multiplication), limit ≤1000, offset ≤10000, ≤50 issues reported; fuzzed | 04 | **implemented** (query cost limits in 10, 11) |
| D6 | Introspection abuse (slow/huge catalogs, many requests) | 4 | Max 2 concurrent discoveries (503 when busy), `QB_INTROSPECTION_TIMEOUT` (30s), per-statement timeout 10s, read-only transaction, snapshot limits (2000 resources, 1600 columns, 4 MiB upload) | 03 | **implemented** (no per-tenant quota) |
| D4 | LLM cost exhaustion | 2 | Token/step/time budgets, retry budgets | 06, 13, 16 | planned |
| E1 | Generated write/DDL statements | 4 | `qb_readonly`: SELECT-only grants and read-only default transactions (tested: writes fail with 25006/42501); IR v1 has no write, DDL or function-call constructs (closed vocabulary, phase 04) | 01 (role), 04 | **partial** (compiler/execution in 05, 11) |
| E2 | Execution role reaches control plane | 3, 4 | `qb_readonly` has no CONNECT on `querybridge_meta`; `PUBLIC` CONNECT revoked | 01 | **implemented** |
| E3 | Container escape / privilege | — | Distroless static image, non-root user, read-only rootfs, `cap_drop: ALL`, `no-new-privileges` | 01 | **implemented** (compose) |
| E6 | Fake engine enabled in production | 2 | Default engine is `unavailable` (503); `fake` must be set explicitly, logs a warning, and marks every response `simulated: true` | 02 | **implemented** |
| E4 | Agent mode tool abuse | 2 | Typed tool registry, no shell/SQL/network tools, same policy engine | 13 | planned |
| E5 | Malicious third-party adapter | 5 | Adapters are trusted developer code; isolate before hosting third-party adapters | 09 | planned |

## Known gaps after phase 04
- The IR is validated but not yet enforced on the API: `/v1/queries/*` still take `qb.ir/v0-draft` with the fake engine until phase 05.
- A valid IR plan can reference any column visible to the introspecting role; field- and row-level authorization is phase 10.
- Relative times resolve from the gateway clock at compile time; clock skew or manipulation of the gateway host shifts time windows.
- `contains`/`starts_with`/`ends_with` can be expensive on large text columns (no index guarantee); cost limits arrive with execution (10, 11).

## Known gaps after phase 03
- The execution `credential_ref` (phase 02) is not yet tenant-namespaced; phase 11 must apply the `internal/credentials` rules before execution is enabled.
- Comments on visible objects may mention hidden objects by name (e.g. the fixture's `orders` comment mentions `total_amount`); comment text is not sanitized semantically.
- `hidden` overrides are curation, not authorization; until phase 10 any `schema:read` key sees the full (visible-to-role) snapshot via `/schema/snapshots/{version}`.
- Introspection connections honour the DSN's `sslmode`; operators must use `require`/`verify-full` outside the private compose network.
- No per-tenant quota on discovery or snapshot storage; snapshots are never pruned.

## Known gaps after phase 02
- API keys are loaded at startup; rotation/revocation requires a restart (no hot reload, no admin API).
- No rate limiting or per-key quotas.
- `QB-Subject`/`QB-Roles` are asserted by the host application and trusted as-is; QueryBridge only bounds tenant authority per key. Role-based policy arrives in phase 10.
- Migrations and runtime both use the owner role `qb_meta` (see below).
- TLS termination is out of scope for the gateway; deploy behind a TLS proxy before exposing beyond loopback.

## Known gaps after phase 01
- ~~No authentication on any endpoint yet~~ — resolved in phase 02 for `/v1`; health endpoints remain unauthenticated by design.
- No RLS on fixture tables yet; tenant isolation is only structural (FKs).
- Dev passwords are static defaults in `compose.yaml` (`qb_dev_only_*`) and `sslmode=disable` is used on the private compose network — local use only.
- The metadata pool connects as the schema owner `qb_meta`; a separate least-privilege runtime role for metadata reads/writes is deferred to the migration work in phase 03.
