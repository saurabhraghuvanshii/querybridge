# QueryBridge threat model

Status: v0, last revised in phase 19. Revisit at phases 02, 06, 10, 11, 13 and 15. Method: assets, trust boundaries, STRIDE per boundary, mitigations mapped to the phase that delivers them. "Implemented" means code and tests exist in this repository today.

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
| S1 | Spoofed tenant/principal in request body | 1 | Identity derived server-side: API key (hash-only storage) + `QB-Tenant` checked against the key's tenant allowlist (403 `tenant_not_allowed`); repeated identity headers rejected; identity fields in bodies rejected (`forbidden_field`); strict JSON (unknown fields rejected). Contract test covers every endpoint | 02, 10 | **implemented** (roles are asserted by the host and trusted) |
| S3 | Stolen/guessed API key | 1 | 256-bit secrets; SHA-256 hash only at rest; constant-time compare incl. dummy compare for unknown ids; uniform 401 for every key failure; expiry/disable flags; secrets never logged (tested) | 02 | **implemented** (no hot reload/revocation API yet) |
| S4 | Key used outside its authority | 1 | Per-key scopes enforced per route (403 `insufficient_scope`); empty/absent key file ⇒ everything 401 | 02 | **implemented** |
| S2 | Gateway reachable from untrusted networks | 1 | Default listen `127.0.0.1:8080`; compose binds host ports to loopback | 01 | **implemented** |
| T1 | SQL injection via values | 4 | Values only as typed bind parameters (`$n::type`); the compiler has no code path that writes a value into SQL text. LIKE patterns escaped (`!`, `%`, `_`) with `ESCAPE '!'`. Unit tests prove the SQL text is identical for benign and hostile values; integration tests run hostile values against PostgreSQL; mutation tests (interpolation, dropped escaping) are caught | 05 | **implemented** (compiler) |
| T2 | Injection via identifiers from model/metadata | 2, 4 | Identifiers only from the trusted registry allowlist. Phase 03: registry identifiers validated (1-63 bytes, no dots or control characters). Phase 04: IR identifiers resolved against the registry; aliases match `^[a-z_][a-z0-9_]{0,62}$`. Phase 05: the compiler emits only snapshot identifiers, always double-quoted with `"` doubled (tested with hostile names), and generated table aliases; the compiled SQL is a single SELECT (structure checked in tests) | 03, 04, 05 | **implemented** |
| T3 | Prompt injection in user text or schema comments | 2 | Model output parsed into typed IR; validated, policy-checked; no raw SQL in IR. Phase 04: IR is a closed vocabulary (17 operators, 6 aggregates); unknown keys, SQL/expression keys (`raw_expression_rejected`), identity keys and unsupported extensions rejected; every identifier must resolve in the permission-scoped effective schema; literals typed per column. Phase 06: the question is sent as a JSON string; schema metadata is JSON-encoded inside a `<schema>` fence (`<`, `>`, `&` escaped, so it cannot close the fence); the prompt marks both as untrusted data; answers must be the strict envelope; the model's free-text reason is never returned or logged; tests cover injected markers, smuggled SQL/tenant keys and unknown system tables. Injected text can at most produce a *valid plan over visible data*, which is limited to what the access policy grants the caller. Phase 10: the model gets the schema after the policy was applied, and its IR is authorized like a client's; contract tests use an engine that asks for forbidden columns, joins and rows | 04, 06, 10 | **implemented** |
| T4 | Client returns modified SQL for execution | 1, 4 | Never execute client SQL; execution bound to IR, principal, schema/policy version, expiry. Phase 02: `/v1/queries/execute` always 403 `execution_disabled`; the API accepts IR only, never SQL. Phase 05: validate recompiles the IR server-side on every call and returns `SchemaRef`; SQL text from clients is never accepted. Phase 10: `execute` authorizes the IR against the current schema and policy; `plan_id` binds it to the principal, schema, policy and text that were reviewed (409 `plan_changed`). Phase 11: the executor only accepts what `Planner.Authorize` compiled for this request; unit test with plans that were only validated | 02, 05, 10, 11 | **implemented** |
| T7 | Tampered or forged schema snapshots | 3, 1 | Snapshots immutable (UPDATE trigger), content-hashed and re-verified on every read (fail closed); uploads need `schema:write`; derived fields (capabilities, cardinality, ids) recomputed server-side, never trusted; composite FK binds rows to the datasource's tenant | 03 | **implemented** |
| T8 | Malicious schema metadata (prompt injection in comments/names) | 3 → 2 | Stored and returned as untrusted data; size/charset limits, control characters stripped. Phase 06: rendered as escaped JSON data inside the schema fence and declared untrusted in the prompt; whatever it induces still passes the validator and compiler | 03, 06, 07 | **partial** (a model can still be steered within visible data) |
| T9 | Parser differential on IR (duplicate keys, invalid UTF-8, trailing data) lets two components read different plans | 1, 2 | IR tokenized strictly before typing: duplicate keys, invalid UTF-8, trailing data rejected; canonical re-encoding after validation is a tested fixed point (golden files + fuzzing) so downstream components consume one form | 04 | **implemented** |
| T6 | Metadata schema drift / tampered migrations | 3 | Embedded checksummed migrations under advisory lock; readiness 503 on pending, drifted or unknown versions; DB CHECK constraints backstop validation | 02 | **implemented** |
| T5 | Tampering with fixture/seed in wrong database | dev | Schema/seed scripts guarded to `shop_fixture` | 01 | **implemented** |
| R1 | Unattributable queries | 6 | Request IDs on every response and log line. Phase 11: every execution attempt is recorded in an append-only table before anything runs; if that fails, nothing runs (integration test) | 01 (IDs), 11 (audit) | **implemented** for execution; policy changes are only logged |
| I1 | Cross-tenant data read | 4 | Fixture composite FKs reject cross-tenant references. Phase 05: opt-in `tenant_column`; when set, **every** table in a compiled query (base, every LEFT JOIN `ON`, every table inside `EXISTS`) gets `= $1`, bound from the authenticated principal. A table without the column fails closed (`tenant_scope_unavailable`). IR tenant filters cannot widen the scope (AND-ed). Integration tests: per-tenant results disjoint, unknown tenant sees nothing; a structural test asserts every alias carries the condition. Datasources without `tenant_column` are unscoped and carry `not_tenant_scoped`. Phase 10: a datasource with a policy needs a `tenant_column` (409 otherwise) unless the policy says `allow_unscoped`; `pg rls` writes row-level security policies and `pgguard.ReadTx` sets the tenant for one transaction only. Integration test: a query without a tenant condition sees one tenant's rows, on a pooled connection with changing tenants. Phase 11: the gateway runs queries in such a transaction, and two tenants never share a connection pool (integration test with one role for both) | 01 (structural), 05, 10, 11 | **implemented**; RLS is up to the operator (`QB_EXECUTION_REQUIRE_RLS=true` demands it) |
| I2 | Credentials in logs/errors | 6 | DSNs redacted (password and query params); config errors never echo values; readiness bodies omit error detail; access logs omit query strings; panic values not logged. Phase 16: spans, metrics and logs hold only codes, routes, numbers, settings and IDs; no tenant, subject, question, value, schema name or database message. The log handler drops such fields as a second barrier. `TestNothingPrivateIsObserved` sends marked text through every stage and searches all output; the integration script does it with a real export. Two leaks found and closed: keys of a rejected IR in log lines, and URLs in errors of the embedding client | 01, 16 | **implemented** |
| I3 | Request-ID header used for log injection | 6 | Client IDs restricted to `[A-Za-z0-9._-]{1,64}`, otherwise replaced | 01 | **implemented** |
| I7 | Introspection reveals objects the role cannot read | 4 → 3 | Only schemas with USAGE, relations with any SELECT column privilege, columns with SELECT; keys/indexes/checks/FKs kept only if all referenced columns/targets are visible; omissions reported as counts, missing vs inaccessible schemas indistinguishable; comments of invisible objects never read. Integration test with column-level grants + mutation tests | 03 | **implemented** (comments of *visible* objects may mention hidden ones) |
| I8 | Tenant uses gateway to read another tenant's or the gateway's credentials (SSRF-like) | 1, 4 | `introspection_credential_ref` confined to `env:QB_DSN_<TENANT>__<NAME>` / `file:<tenant>/<name>` under `QB_CREDENTIALS_DIR` (os.Root, no symlink escape); checked at registration and on use; `vault:` refused; DSNs set only by operators; errors redacted to SQLSTATE; secrets never logged or returned | 03 | **implemented** |
| I9 | Cross-tenant registry access | 1 | Every registry query filters tenant; composite FK (tenant_id, datasource_id); another tenant's datasource ⇒ 404 on every schema route (contract + integration tests) | 03 | **implemented** |
| I4 | Metadata/schema leaked to LLM provider | 2 | Phase 06: default engine `unavailable`; the model engine needs `QB_LLM_PROVIDER`, and `anthropic` refuses to start without `QB_LLM_ALLOW_EXTERNAL=true` (startup warning names the provider); only the **effective** schema is sent (hidden objects removed, tenant column omitted), never data rows (since phase 13 analyses can, see I13); provider base URL https-only; tests use the in-process fake or a local mock server. Phase 07: large schemas are narrowed to the matching part (small ones are still sent whole); an embedding endpoint that is not loopback needs its own approval, `QB_EMBED_ALLOW_EXTERNAL=true`, and receives metadata, vocabulary and questions; provider-side retention is governed by the operator's provider agreement | 06, 07 | **partial** |
| I5 | Sensitive results cached cross-tenant | — | There is no cache: policies and schemas are read for every request, answers and rows are never stored. Measured in phase 16 and left so ([ADR 0024](../adr/0024-reliability-and-observability.md)), with the rules a later cache has to follow | 10, 16 | **not applicable** (no cache) |
| I6 | Response sniffing/framing of gateway responses | 1 | `nosniff`, `Cache-Control: no-store`, CSP `default-src 'none'`, `X-Frame-Options: DENY` | 01 | **implemented** |
| D1 | Slowloris / oversized headers | 1 | ReadHeaderTimeout, Read/Write/Idle timeouts, 32 KiB header cap | 01 | **implemented** |
| D2 | Unbounded scans / runaway queries | 4 | Execution role `statement_timeout=5s`, idle-in-tx timeout, connection limit; complexity and row limits. Phase 10: `max_rows`, `max_offset`, `max_resources`, `max_conditions` and `require_filter` per datasource; `pgguard.ReadTx` sets statement, idle and lock timeouts. Phase 11: total deadline, cancellation in the database when the client disconnects, row and byte caps, concurrency limits in total and per tenant (integration tests). Phase 16: requests per tenant and minute are limited | 01 (role), 10, 11, 16 | **partial** (no cost estimate) |
| D3 | Readiness probe hangs | 3 | Per-probe deadline; concurrent checks; panic containment | 01 | **implemented** |
| D5 | Oversized/abusive API input | 1 | 64 KiB body cap (413), content-type check (415), question ≤2000 chars, `max_rows` ≤1000, list limit ≤100, ≤32 roles. Phase 16: 600 requests per tenant and minute by default (429 with `Retry-After`) | 02, 16 | **implemented** (per process; requests without a valid key are not limited) |
| D7 | Pathological IR (deep nesting, huge IN lists, many joins, aggregate inflation) | 2, 4 | IR ≤64 KiB, JSON depth 64 / 5000 values, predicate depth 10 / 200 nodes, ≤100 IN values, ≤3 relationship steps, field paths to-one only, limit ≤1000, offset ≤10000, ≤50 issues reported; fuzzed. Phase 05: to-one joins only on FK or proven-unique targets (`unsafe_join` otherwise); to-many only via EXISTS. Integration tests show no duplication or aggregate inflation on split refunds | 04, 05 | **implemented** (query cost limits in 10, 11) |
| D6 | Introspection abuse (slow/huge catalogs, many requests) | 4 | Max 2 concurrent discoveries (503 when busy), `QB_INTROSPECTION_TIMEOUT` (30s), per-statement timeout 10s, read-only transaction, snapshot limits (2000 resources, 1600 columns, 4 MiB upload) | 03 | **implemented** (per tenant only the general request limit) |
| I10 | Search index returns hidden, deleted or another tenant's metadata | 3 | Vectors are addressed by content hash; each search is limited in SQL to the hashes of the caller's current effective schema before ranking, and to tenant, datasource and embedder. Primary key and foreign key both include the tenant, so an upsert cannot overwrite another tenant's vector (found and fixed by an integration test). The embedded text is not stored. Hidden and missing columns are reported alike in vocabulary `issues`. Unit and integration tests with a deliberately stale index | 07 | **implemented** |
| I11 | Join paths reach or reveal tables, columns or relationships the caller may not see | 3 | The graph is built per request from the effective schema only, with a second check that both ends and all key columns exist. Unit tests hide a bridge table, one column of a composite key and a relationship; integration test hides the bridge and gets no route. Generated IR is still validated separately | 08 | **implemented**; per principal since phase 10 |
| T10 | Join repeats rows, so sums and counts are wrong without an error | 2, 4 | Only routes with a base that reaches every table by to-one steps are offered as joins; others only as `exists`. The validator and compiler enforce the same rule independently. Integration test runs every offered route and compares row counts | 05, 08 | **implemented** |
| D9 | Dense relationship graph exhausts CPU or memory | 1 | At most 6 hops, 64 paths and 20,000 edges per search; edges that cannot reach the target are skipped (test: 40 tables, each referencing all others) | 08 | **implemented** |
| D8 | Embedding service slow, down or returning bad vectors | 2 | One 3 s attempt per question, then lexical search with `retrieval_degraded`; response size, count, dimensions and finite values checked; refresh bounded (deadline, 2 concurrent, 50,000 chunks) and the published index kept on failure. Phase 16: after 5 failed calls in a row the server is not called for 30 s | 07, 16 | **implemented** |
| D4 | LLM cost exhaustion | 2 | Phase 06: per-response `max_tokens`, prompt byte budget (422, no truncation), per-attempt and total deadlines, ≤`MAX_RETRIES` transient retries per call (Retry-After honoured, never past the deadline), ≤`MAX_REPAIRS` repairs, so ≤ (repairs+1)×(retries+1) calls per request; SDK retries disabled; cached system prompt; token usage logged. Phase 13: a token limit per analysis (D11). Phase 16: 60 questions per tenant and minute and 8 at once by default, 32 at once in total; a circuit breaker stops retries against a provider that is down | 06, 13, 16 | **partial** (no budget in tokens or money) |
| E1 | Generated write/DDL statements | 4 | `qb_readonly`: SELECT-only grants and read-only default transactions (tested: writes fail with 25006/42501). IR v1 has no write, DDL or function-call constructs. The compiler emits a single SELECT (no `;` or comments outside quoted identifiers; checked on every golden). Integration tests run compiled SQL in READ ONLY transactions as `qb_readonly`. Phase 11: the gateway only runs queries in read-only transactions that are rolled back, as a role that was checked; integration test with a function that writes | 01 (role), 04, 05, 11 | **implemented** |
| E2 | Execution role reaches control plane | 3, 4 | `qb_readonly` has no CONNECT on `querybridge_meta`; `PUBLIC` CONNECT revoked | 01 | **implemented** |
| E3 | Container escape / privilege | — | Distroless static image, non-root user, read-only rootfs, `cap_drop: ALL`, `no-new-privileges` | 01 | **implemented** (compose) |
| E6 | Fake engine enabled in production | 2 | Default engine is `unavailable` (503); `fake` must be set explicitly, logs a warning, and marks every response `simulated: true` | 02 | **implemented** |
| E7 | Engine (model) output used without validation | 2 | Generate treats engine IR exactly like client IR: strict parse, schema validation, tenant-scoped compilation. Failures return 502 `generation_failed` without the IR; issue codes are only logged. Contract test uses a malicious engine. Phase 06: the model engine validates with the same checker before answering and the handler re-checks; strict envelope parsing (duplicate keys, trailing text, fences rejected); every failure mode (malformed, invented fields, refusal, timeout, outage, retry/repair exhaustion) fails closed with no fallback to another engine or partial IR (unit, contract and integration tests) | 05, 06 | **implemented** |
| E4 | Agent mode tool abuse, also through text in the schema or in rows | 2, 4 | Eight typed tools; none takes SQL, an address, a file or an identity; unknown tools and arguments refused. Each tool runs for the request's caller through the code of `/v1/queries/*`, with schema and policy loaded again; `execute` takes only plans accepted in this analysis, bound to their `plan_id`. Off by default, own scope. Unit, contract and integration tests with a scripted model that obeys injected text | 13 | **implemented** (injected text can still steer which allowed queries run) |
| D11 | An analysis runs on without end | 1, 2, 4 | Maximums for steps, tool calls, queries, rows, tokens (counted at the provider, `generate` included) and time; a request can only lower them. Deadline and disconnect cancel the model call and the database statement; each limit tested. Phase 16: an analysis counts as one question of the generation limits | 13, 16 | **implemented** (no token quota per tenant) |
| I13 | Rows reach an external model or embedding provider | 2 | Separate setting `QB_AGENT_SEND_ROWS`, off; without it an external model gets columns and row counts only. `model.rows_shown` in each response. Unit test searches the prompts for values | 13 | **implemented** |
| T15 | The model states values that nobody observed | 2 | Facts are cells filled in by the gateway; arithmetic is the gateway's; numbers in inferences are looked up and marked if not found | 13 | **partial** (only numbers; not signs, periods, labels or causes) |
| E5 | Malicious third-party adapter | 5 | Adapters are trusted Go code compiled in by the operator; no plugin loading or upload. No isolation exists, so do not host third-party adapters. Adapters from other modules see tenant names, row conditions and hidden columns; a built-in kind cannot be replaced. The conformance suite finds dropped tenant and row conditions but not every wrong meaning (it misses AND turned into OR), so review such code like your own | 09, 18 | **accepted** (documented) |
| W1 | The playground reveals the API key | 1 | The SDK runs in the server; route tests and every browser test search answers for parts of the key; `playground-e2e.sh` searches the bundle | 14 | **implemented** |
| W2 | Another website uses the playground while it runs, also by DNS rebinding | 1 | Each route checks `Host` (loopback only), `Origin`, `Sec-Fetch-Site` and content type; `frame-ancestors 'none'` | 14 | **implemented** (a browser without Fetch Metadata can send reads whose answer the site cannot see) |
| W3 | A playground visitor acts as another tenant | 1 | Users come from a fixed list; other arguments are refused | 14 | **accepted**: everyone on the machine can use its demo users. Never give it a key with real data |
| W4 | Script injection through schema text or results | 1 | Text is escaped; the content security policy allows only scripts with the request's nonce | 14 | **implemented** |
| W5 | Something else runs than what was shown | 1, 4 | Only queries returned by the gateway are shown; running sends the `plan_id`; results of another plan are refused | 11, 14 | **implemented** |
| M1 | An MCP client's model acts as another tenant or user, or runs SQL | 1, 2 | `querybridge-mcp` takes the principal from its environment. No tool has an argument for identity, SQL or an address; others are refused before a request is sent. It has only the API. Tests with the real handlers | 15 | **implemented** |
| M2 | Rows or policy conditions reach the model of an MCP client unnoticed | 2 | `QB_MCP_RETURN_ROWS` and `QB_MCP_RETURN_QUERY` are off by default; without them the tools do not exist or leave the text out | 15 | **implemented** |
| M3 | An MCP client's model runs something nobody saw | 1, 4 | `execute_query` needs the `plan_id` of a returned plan; the gateway refuses another plan under it | 11, 15 | **partial** (clients may run tools without asking the user) |
| M4 | The API key leaks through the MCP server | 1 | Never in results, errors or logs; https or loopback only; redirects are not followed | 15 | **implemented** (whoever reads the client's configuration has it) |
| T11 | Adapter bug or missing capability gives a query with another meaning | 5 | Registry refuses IR outside the declared capabilities before the adapter runs; after it, positions, use of each parameter and the bound tenant are checked. Conformance suite; integration tests compare rows with PostgreSQL, null cases included | 09 | **implemented** (cannot prove a custom adapter right) |
| T12 | Injection through MongoDB variables or patterns (`"$field"`, `{$ne: null}`, regular expressions) | 4, 5 | Values never appear in the pipeline; `mongodb.Bind` and the SDK's `mongoCommand` wrap each in `$literal`; text patterns are escaped; names starting with `$` or `__qb_` are refused; no `$out`, `$merge`, `$function` or `$where`. Live test with hostile values and as a read-only user | 09 | **implemented** (the host must use the helper) |
| T13 | Injection through EFL text | 5 | The language has no literals; names are quoted; the compiler re-parses its output. Parser fuzzed; size and depth limits | 09 | **implemented** |
| E8 | Caller reads tables, columns or rows their role may not see | 1, 2 | `qb.policy/v1`: grants only, everything else refused. The schema is cut per principal before retrieval, prompt and validation (forbidden looks like missing); the query is authorized again afterwards; row conditions are added at every use of a table, joins and `exists` included; grants are not combined across rules. Unit, contract, mutation and integration tests, the last on PostgreSQL, MongoDB and EFL | 10 | **implemented** |
| E9 | Stale or revoked policy still used | 1, 3 | No cache; `generate` compares schema and policy again after the model answered; `plan_id` covers the policy hash. A rule that no longer fits the schema grants nothing | 10 | **implemented** |
| E10 | Policy bypassed through metadata endpoints or by changing settings | 1 | With a policy, snapshots, diff, overrides and vocabulary need `policy:read`; changing `tenant_column` or the policy needs `policy:write`. Policies cannot be deleted | 10 | **implemented** |
| T14 | Tampered policy | 3 | Append-only revisions (UPDATE trigger), hash checked and document parsed strictly on every read; failure refuses the request; tenant in every query and foreign key | 10 | **implemented** (someone who can write to the database can also write a valid row) |
| E11 | Database role has more rights than expected | 4 | `querybridge pg check-role` finds write rights, ownership, dangerous attributes and memberships, and missing row-level security. Integration test with an over-privileged role. Phase 11: the gateway runs the check before it uses a role, and every 5 minutes, and refuses unsafe ones | 10, 11 | **implemented** |
| E12 | Tenant makes the gateway run queries with another tenant's or the gateway's own credentials | 1, 4 | `credential_ref` is confined to the tenant's namespace, at registration and on use, as in I8 | 11 | **implemented** |
| I12 | Database errors or logs reveal values, hosts or credentials | 1, 6 | Callers get a code and a general sentence; the log has the reason and at most the SQLSTATE. The audit has no values, query text or questions. Unit and integration tests | 11 | **implemented** |
| D10 | One tenant uses up execution slots, connections or memory | 1, 4 | Limits per tenant and in total, refused at once; number and size of pools bounded; a value over the byte cap is not loaded | 11 | **implemented** |
| D12 | A dependency that hangs blocks requests until memory or connections run out | 2, 3 | Every use of the metadata store has a deadline (a test covers all routes), slots and places in the pool are given back when a client leaves, limits refuse instead of queueing. Failure tests: provider outage, store frozen, stopped and locked, 200 slow clients ([docs/benchmarks](../benchmarks/README.md)) | 16 | **implemented** |
| R3 | Trace headers of a caller control what is recorded, or carry text into the telemetry | 1, 6 | Only the IDs of `traceparent` are used, its sampled flag is not; `tracestate` and `baggage` are dropped; nothing is passed on to the model provider | 16 | **implemented** |
| R2 | Audit entries changed or removed | 3 | Trigger refuses UPDATE, DELETE and TRUNCATE | 11 | **partial** (the owner of the table, which is the gateway's own role, can disable it) |
| E13 | Asking a question becomes a way around the checks of `execute` | 1, 2, 4 | `options.execute` calls the same function as `POST /v1/queries/execute` with the IR and `plan_id`, and needs `query:execute`; refusals come before the model call. Unit tests compare answers and audit entries of both ways; integration tests change the policy in between | 12 | **implemented** |

## Known gaps after phase 19
- `deploy/` keeps passwords and provider keys in files next to the compose file, readable by their owner, and `docker inspect` shows them. There is no support for a secret store.
- A backup of the metadata database is not encrypted and holds schema names, policies and the audit trail.
- Migrations, gateway and backups are separate roles only for backups: the gateway still owns its tables, the audit table included.
- Dependencies are checked against known vulnerabilities and allowed licences. Images are pinned by digest, so they get security updates only when somebody raises the digest. Nothing is signed, and there is no SBOM.

## Known gaps after phase 15
- Text in schemas and rows can steer the model of an MCP client. QueryBridge bounds what it can read here, not what it does with other tools of the client, such as sending data elsewhere.
- One `querybridge-mcp` process is one user. A client that shares it between people gives them all the same rights.
- `generate_query` spends the gateway's model budget on behalf of another model. Only the limits per tenant bound it.
- The Kubernetes prototype has never met a real API server. It is an example, not something to expose.

## Known gaps after phase 13
- The check of inferences covers numbers only. "Revenue fell by 369.95" passes when it rose by 369.95. Numbers in words are not found. Labels of facts are the model's.
- One request can cause up to `QB_AGENT_MAX_TOKENS` of model use and `QB_AGENT_MAX_QUERIES` queries. An analysis takes one slot and one count of the generation limits (phase 16), however many model calls it makes. There is no token quota. Give `analysis:run` to few keys.
- The token limit can be passed by one call: input is estimated before it is sent, and a provider that does not report usage is estimated.
- With `QB_AGENT_SEND_ROWS=true`, everything the caller may read can reach the provider, up to `QB_AGENT_MAX_ROWS` rows per analysis.
- Without it, an external model still sees row counts and the question, and learns from errors whether a query worked.
- A model server on a loopback address counts as local, even if it forwards to somewhere else.
- The trace returns the model's tool arguments to the caller. They can contain text the model read. They are not logged.
- Only tested with a scripted model. How well a real one analyses or resists injection is unmeasured.

## Known gaps after phase 12
- With `options.execute` nobody reviews the query before it runs. A question, or text in the schema, can steer the model to a different query over data the caller may read. The answer contains the plan.
- `stages` tells the caller how long each step took. This can hint at the size of the schema or the load.

## Known gaps after phase 16
- Limits and circuits live in the memory of one process. Replicas multiply them, a restart resets them.
- Requests without a valid key are not limited. Put a proxy in front of a gateway that others can reach.
- There is no budget in tokens or money. One question may cost up to 9 model calls with the default settings, one analysis `QB_AGENT_MAX_TOKENS`.
- One tenant can open the model's circuit for all: 5 questions in a row that run into the timeout are enough if no other call succeeds in between.
- Traces show timing, error codes and token counts of all tenants, without saying whose. Whoever can read them and knows when a tenant was active may connect the two. Treat the collector like the logs.
- `request_id` is chosen by the caller and goes into logs.
- The metrics cannot say which tenant is refused or slow; the log can, by `datasource_id`.

## Known gaps after phase 11
- Without `QB_EXECUTION_REQUIRE_RLS=true`, only the compiled query keeps tenants apart when the database has no row-level security. The gateway logs a warning.
- Any key with `datasources:write` can use every credential in its tenant's namespace, for introspection and execution. Give the scope to administrators only.
- The role check cannot judge functions with their owner's rights, and rights may change for up to 5 minutes before it runs again.
- There is no cost estimate. A query may use the database up to the statement timeout, on every slot.
- If the outcome of a query cannot be recorded, its rows are still returned. The entry `started` remains, and the log has an error.
- Requests refused for their key, scope or body are only in the request log. A gateway with execution disabled does not audit. Audit entries are kept forever.
- The gateway's database role owns the audit table and could disable its trigger. Copy the entries elsewhere if that matters.
- An embedded gateway shares the host's memory. Code in the host can read datasource credentials and API keys.
- Not tested with connection poolers such as PgBouncer. The DSN's `sslmode` is used as it is.

## Known gaps after phase 10
- Without `QB_REQUIRE_POLICY=true`, a datasource without a policy lets every caller of the tenant query every column. The only sign is the warning `no_policy`.
- Descriptions are free text and may name columns the policy hides. The caller and the model see them. The fixture has such a case: `shop.orders` mentions `total_amount`. Replace the text in the overrides.
- Enum labels and vocabulary of a readable column are shown whatever the row conditions are.
- Conditions such as `not exists` count hidden rows as absent, as row-level security does. "Orders without refunds" may list orders whose refunds are hidden.
- Whoever has `schema:write` can add columns, which `["*"]` grants then cover, or change descriptions and vocabulary. Treat the scope as administrative.
- Limits apply to a datasource, not to a role. `require_filter` accepts weak conditions.
- `pg check-role` cannot judge `SECURITY DEFINER` functions. A role that can run any SQL can set `qb.tenant` itself.
- Old policy revisions can only be read in the database, and changes are only logged; audit events are phase 11.
- `querybridge ir compile` works offline and does not apply policies.
- For MongoDB and EFL the conditions exist only in the query.

## Known gaps after phase 09
- Hosts bind the values. One that fills in MongoDB's `let` without `$literal` lets end users read other fields of the documents a query already reads. The docs and the OpenAPI description say so; the gateway cannot check it.
- MongoDB does not enforce the registered schema. Fields stored with another BSON type compare differently, without an error. A tenant field with another type matches nothing.
- Tenant scoping in MongoDB and EFL is a condition in the query. The host's database user can still read other tenants' data by other means.
- `GET /v1/adapters` shows adapter kinds and versions to every key with `datasources:read`.
- No cost limits for MongoDB: `$lookup` without an index on the join key scans the related collection for each document.

## Known gaps after phase 08
- Relationship descriptions come from developers or database comments and influence which join is preferred. A misleading one can steer a question to another valid join; `ambiguous_join` appears only when the alternatives fit equally well or better.
- `ambiguous_join` names relationships of the effective schema to callers who may not have `schema:read`. The generated IR and SQL already contain such names.

## Known gaps after phase 07
- Vocabulary aliases are written by any key with `schema:write` and shown to the model as untrusted data. A misleading alias can steer a question to another valid value of the same column.
- Aliases and values may themselves be sensitive: they are stored in the metadata store and sent to the model provider, and to the embedding endpoint if one is configured.
- `hidden` curates; it does not authorize. (Per-principal policy since phase 10; retrieval gets the restricted schema.)
- Unkeyed content hashes in `search_embeddings` let someone with database access confirm a guess of a metadata text.
- Selection can miss a resource the question needs. The result is a wrong or refused answer, not extra access.

## Known gaps after phase 06
- A live model was asked 40 synthetic questions once ([result](../evaluation.md#first-run-with-a-model)). Only a few of them were attacks, so resistance to injection is still not measured.
- The whole effective schema goes to the provider for every request; retrieval (07/08) will narrow it. Hide unneeded objects with overrides meanwhile.
- No per-tenant generation quota, rate limit or circuit breaker; concurrent model calls are bounded only by the HTTP server. (Resolved in phase 16.)
- The model can still be steered (by the question or metadata) into a different valid plan over visible data; since phase 10 the access policy limits that data per principal.
- Clarification text is model-written and returned to the caller (bounded, printable); hosts must render it as plain text.

## Known gaps after phase 05
- Tenant scoping is opt-in. A multi-tenant datasource registered without `tenant_column` compiles unscoped SQL, flagged only by the `not_tenant_scoped` warning. Hosts that run the SQL themselves must not ignore it. Phase 11 execution must refuse or require explicit acknowledgement. (It needs a policy, which needs a tenant column or `allow_unscoped`.)
- One tenant column name applies to every table. Tables shared by all tenants (for example `shop.tenants`) cannot be queried on a scoped datasource; per-resource scoping is future work.
- Scoping is a SQL predicate, not RLS. It protects queries the gateway compiles, not other access paths to the database.
- No query cost limits beyond the IR bounds (no EXPLAIN-based budget); `limit` is capped at 1000 rows.
- `date_trunc(..., time zone)` requires PostgreSQL ≥ 14; older servers would fail at execution.
- The compiled SQL depends on the latest snapshot at request time. A host that stores SQL and runs it after a schema change may run stale SQL; use `schema` (`SchemaRef`) to detect this and revalidate.

## Known gaps after phase 04
- The IR is validated but not yet enforced on the API: `/v1/queries/*` still take `qb.ir/v0-draft` with the fake engine until phase 05. (Resolved in phase 05.)
- A valid IR plan can reference any column visible to the introspecting role; field- and row-level authorization is phase 10. (Resolved.)
- Relative times resolve from the gateway clock at compile time; clock skew or manipulation of the gateway host shifts time windows.
- `contains`/`starts_with`/`ends_with` can be expensive on large text columns (no index guarantee); cost limits arrive with execution (10, 11).

## Known gaps after phase 03
- The execution `credential_ref` (phase 02) is not yet tenant-namespaced; phase 11 must apply the `internal/credentials` rules before execution is enabled. (Resolved.)
- Comments on visible objects may mention hidden objects by name (e.g. the fixture's `orders` comment mentions `total_amount`); comment text is not sanitized semantically.
- `hidden` overrides are curation, not authorization; until phase 10 any `schema:read` key sees the full (visible-to-role) snapshot via `/schema/snapshots/{version}`.
- Introspection connections honour the DSN's `sslmode`; operators must use `require`/`verify-full` outside the private compose network.
- No per-tenant quota on discovery or snapshot storage; snapshots are never pruned.

## Known gaps after phase 02
- API keys are loaded at startup; rotation/revocation requires a restart (no hot reload, no admin API).
- No rate limiting or per-key quotas.
- `QB-Subject`/`QB-Roles` are asserted by the host application and trusted as-is; QueryBridge only bounds tenant authority per key. Access policies (phase 10) decide by these roles.
- Migrations and runtime both use the owner role `qb_meta` (see below).
- TLS termination is out of scope for the gateway; deploy behind a TLS proxy before exposing beyond loopback.

## Known gaps after phase 01
- ~~No authentication on any endpoint yet~~ — resolved in phase 02 for `/v1`; health endpoints remain unauthenticated by design.
- No RLS on fixture tables yet; tenant isolation is only structural (FKs).
- Dev passwords are static defaults in `compose.yaml` (`qb_dev_only_*`) and `sslmode=disable` is used on the private compose network — local use only.
- The metadata pool connects as the schema owner `qb_meta`; a separate least-privilege runtime role for metadata reads/writes is deferred to the migration work in phase 03.
