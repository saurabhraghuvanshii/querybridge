# Integrating with the QueryBridge API (v1, draft)

The contract is [`api/openapi.yaml`](../../api/openapi.yaml). This page is the practical guide. Decisions: [ADR 0007](../adr/0007-api-key-and-principal-headers.md) (authentication), [ADR 0008](../adr/0008-versioned-api-contract-and-typed-errors.md) (versioning and errors), [ADR 0009](../adr/0009-deployment-modes-and-engines.md) (modes and engines), [ADR 0011](../adr/0011-schema-registry-and-introspection.md) (schema registry and introspection), [ADR 0014](../adr/0014-llm-intent-pipeline.md) (model engine), [ADR 0015](../adr/0015-schema-and-vocabulary-retrieval.md) (retrieval and vocabulary), [ADR 0016](../adr/0016-graph-schema-retrieval.md) (join paths), [ADR 0017](../adr/0017-adapter-platform.md) (adapters), [ADR 0018](../adr/0018-policy-engine.md) (access policies), [ADR 0019](../adr/0019-query-execution.md) (running queries), [ADR 0020](../adr/0020-query-pipeline.md) (from question to rows).

> **Current capability:** the contract, authentication, tenant isolation, datasource registration and the schema registry (introspection, versioned snapshots, diffs, overrides) are real. Generate and validate plan against the registered schema. They validate `qb.ir/v1` and compile it to a parameterized query for the datasource's kind (PostgreSQL, a subset for MongoDB, or the EFL filter language), scoped to the caller's tenant when the datasource has a `tenant_column`, and restricted to what its [access policy](../policy/README.md) grants the caller. If the operator allows it, the gateway also [runs queries](#6-running-queries) on PostgreSQL. The IR comes from the `unavailable` engine (production default, 503), the deterministic **fake** engine (`QB_ENGINE=fake`, `simulated: true`), or the **model** engine (`QB_ENGINE=model`). The model engine sends the effective schema (complete when small, otherwise the part that matches the question) and the question to a model provider: Anthropic, which needs `QB_LLM_ALLOW_EXTERNAL=true`, or the scripted `fake` provider (`simulated: true`). It repairs invalid answers a bounded number of times and fails closed. Its answers have not yet been evaluated against real questions.

## 1. Get an API key
```bash
go run ./cmd/querybridge keygen -keys-file /etc/querybridge/api-keys.json \
  -app my_admin_console -tenant alpha_outfitters -tenant beta_books \
  -scope datasources:read -scope datasources:write -scope query:generate \
  -scope schema:read -scope schema:write -scope policy:read -scope policy:write
# prints qbk_<id>.<secret> once — store it in your server's secret manager
```
The key file contains only hashes. Point the gateway at it with `QB_API_KEYS_FILE`. Keys that serve end users need only `datasources:read` and `query:generate`, and `query:execute` if the gateway runs queries; keep the write and policy scopes for an administration key. Locally, `make up` creates `.local/dev-api-key` for you.

## 2. Call from your server, never from a browser
Every `/v1` request carries:

| Header | Required | Meaning |
|---|---|---|
| `Authorization: Bearer qbk_…` | yes | Your application's key |
| `QB-Tenant` | yes | Tenant of the end user. Must be one of the key's tenants, otherwise 403 `tenant_not_allowed` |
| `QB-Subject` | yes | Your opaque end-user id |
| `QB-Roles` | no | Comma-separated roles. The [access policy](../policy/README.md) grants access by them |
| `QB-API-Version: 1` | no | Pins the API version |

The SDK is not published yet. Build it once (`cd sdk/typescript && npm ci && npm run build`) and install it from its folder: `npm install <path-to-querybridge>/sdk/typescript`.

Never put identity in request bodies. `tenant_id` and similar fields are rejected with `forbidden_field`.

```ts
import { QueryBridgeClient, isApiError } from "@querybridge/sdk";

const gateway = new QueryBridgeClient({ baseUrl: process.env.QB_URL!, apiKey: process.env.QB_API_KEY! });

// per request, after YOUR app authenticated the user:
const qb = gateway.forPrincipal({ tenant: user.tenantId, subject: user.id, roles: user.roles });
const ds = await qb.createDatasource({ name: "shop", kind: "postgresql" });     // once
const plan = await qb.generate({ datasource_id: ds.id, question: "orders over 100 last week" });
if (plan.status === "clarification_needed") { /* show plan.clarification.options */ }
// user edits filters -> always revalidate before use
const checked = await qb.validate({ datasource_id: ds.id, ir: editedIr });
```
A complete runnable walkthrough, including the rejection cases, is in [`sdk/typescript/examples/host-integration.mjs`](../../sdk/typescript/examples/host-integration.mjs).

The [playground](../playground.md) is a small web application built this way: `playground/src/server/api.ts` holds the key and the principal, and the browser sees neither.

## 3. Endpoints
| Method and path | Scope | Notes |
|---|---|---|
| `GET /v1/whoami` | any | Server-derived principal, engine, `execution_enabled` |
| `GET /v1/adapters` | `datasources:read` | Datasource kinds and what each supports |
| `POST /v1/datasources` | `datasources:write` | `generation_only` (default, no credentials) or `execution` (needs `credential_ref`; 403 `execution_disabled` unless the gateway [runs queries](#6-running-queries)) |
| `GET /v1/datasources?limit=&cursor=` | `datasources:read` | Tenant-scoped, ordered by id; page with `next_cursor` |
| `GET /v1/datasources/{id}` | `datasources:read` | Another tenant's id returns 404 |
| `POST /v1/queries/generate` | `query:generate` | `{datasource_id, question, options.max_rows, options.execute}` returns canonical `qb.ir/v1` plus the compiled query, or a clarification. With `execute` it also [returns the rows](#from-question-to-rows-in-one-request) and needs `query:execute`. Needs a registered schema (409 `schema_not_registered`); engine output that does not validate is 502 `generation_failed`. Model engine: 422 `question_unsupported` (not a read query, or declined), 422 `prompt_budget_exceeded`, 504 `generation_timeout`; responses carry `generation` provenance |
| `POST /v1/queries/validate` | `query:generate` | Revalidates (edited) `qb.ir/v1` and returns `issues`, or the canonical IR, compiled query and `plan_id` |
| `POST /v1/queries/execute` | `query:execute` | Checks the query against the current schema and policy, and `plan_id` if given, then [runs it](#6-running-queries), or answers 403 `execution_disabled` in generation-only mode |
| `PATCH /v1/datasources/{id}` | `datasources:write` | Update `description`, `introspection_credential_ref` and/or `tenant_column` (`null` clears either) |
| `GET /v1/datasources/{id}/schema` | `schema:read` | Effective schema: the latest snapshot with overrides applied, cut down to what the caller may query, plus `issues` |
| `POST /v1/datasources/{id}/schema/discover` | `schema:write` | `{schemas:[…]}`. The gateway introspects using `introspection_credential_ref`. Returns 201 for a new version, 200 if unchanged |
| `GET`/`POST /v1/datasources/{id}/schema/snapshots` | `schema:read` / `schema:write` | List versions (newest first) / upload a snapshot (4 MiB max). Returns 201 for a new version, 200 if unchanged |
| `GET /v1/datasources/{id}/schema/snapshots/{version}` | `schema:read` | One version with its document |
| `GET /v1/datasources/{id}/schema/diff?from=&to=` | `schema:read` | Structural diff; `to` defaults to the latest |
| `GET`/`PUT /v1/datasources/{id}/schema/overrides` | `schema:read` / `schema:write` | Descriptions, synonyms, hidden objects, declared relationships. `PUT` needs the current `revision` (409 on conflict) |
| `GET`/`PUT /v1/datasources/{id}/vocabulary` | `schema:read` / `schema:write` | Stored values and their aliases, with canonical IDs. `PUT` needs the current `revision` (409 on conflict) |
| `GET`/`PUT /v1/datasources/{id}/policy` | `policy:read` / `policy:write` | [Access policy](../policy/README.md). `PUT` needs the current `revision` (409 on conflict) |
| `GET /v1/datasources/{id}/search-index` | `schema:read` | Whether the embeddings match the current schema and vocabulary. 503 without an embedding provider |
| `POST /v1/datasources/{id}/search-index/refresh` | `schema:write` | Embeds new or changed metadata. 502 `embedding_failed` keeps the previous index |

Once a datasource has a policy, reading its snapshots, diff, overrides and vocabulary also needs `policy:read`, and changing `tenant_column` needs `policy:write`.

For `postgresql`, returned SQL is a single `SELECT` with typed positional placeholders only (`$2::numeric`). Values are in `parameters`, and `columns` describes the result. Bind the parameters with your driver; never interpolate them. With `pg`: `db.query(plan.query.text, plan.query.parameters.map((p) => p.value))`, as a read-only role. Every identifier comes from the registry and is quoted.

**Other kinds.** Set `kind` to `mongodb` or `efl`, upload a schema snapshot, and check `query.dialect` before you run a query. Each dialect binds values differently ([docs/adapters](../adapters/README.md#binding-parameters)). For MongoDB always use the SDK's `mongoCommand(query)`: filling in the values by hand allows injection. IR a kind cannot express is refused with the issue `unsupported_by_adapter`.

**Tenant scoping.** Set `tenant_column` (for example `"tenant_id"`) on multi-tenant datasources. Every table a query reads (base table, joins and `EXISTS` subqueries) is then restricted to `<tenant_column> = $1`, and parameter 1 is always the authenticated `QB-Tenant`. A table without that column makes the IR invalid (`tenant_scope_unavailable`). Without `tenant_column`, queries are unscoped and carry a `not_tenant_scoped` warning. That is only appropriate for single-tenant databases or ones that enforce row-level security themselves.

**Access policy.** Without one, each caller can query every column of the tenant's rows, and answers carry the warning `no_policy`. Store a policy to restrict tables, columns, rows and limits per role, and set `QB_REQUIRE_POLICY=true` in production ([guide](../policy/README.md)).

## 4. Registering a schema
There are two ways to get a schema into the registry. Both produce the same normalized `qb.schema/v1` document and the same content hash.

**A. CLI with your own credentials (recommended; the gateway never sees them).** Use a read-only role. Only tables and columns it can `SELECT` appear in the snapshot.
```bash
export QB_INTROSPECT_DSN='postgres://readonly_role:…@db:5432/app?sslmode=require'   # env or -dsn-file, never a flag
querybridge introspect -schema shop > shop.schema.json                              # inspect it first
QB_API_KEY=… querybridge introspect -schema shop -upload \
  -gateway https://qb.internal -datasource ds_… -tenant alpha_outfitters
```

**B. Gateway-side discovery.** The operator provides a DSN in the tenant's namespace: env var `QB_DSN_<TENANT>__<NAME>` (for example `QB_DSN_ALPHA_OUTFITTERS__SHOP`), or the file `$QB_CREDENTIALS_DIR/<tenant>/<name>`. The tenant then references it:
```ts
await qb.updateDatasource(ds.id, { introspection_credential_ref: "env:QB_DSN_ALPHA_OUTFITTERS__SHOP" });
const { created, snapshot, warnings } = await qb.discoverSchema(ds.id, { schemas: ["shop"] });
```
References outside your tenant's namespace (another tenant's, or gateway settings such as `env:QB_METADATA_DATABASE_URL`) are rejected with 400. Unresolvable references and connection failures return 502 `introspection_failed` with no details.

**Curate and read.**
```ts
const cur = await qb.getSchemaOverrides(ds.id);
await qb.putSchemaOverrides(ds.id, { revision: cur.revision, overrides: {
  resources: { "shop.customers": { synonyms: ["shoppers"], columns: { email: { hidden: true } } } },
} });
const schema = await qb.getSchema(ds.id);           // effective view: email removed, synonyms added
const diff = await qb.diffSchema(ds.id, { from: 1 }); // what changed since version 1
```
Schema names, comments and check expressions are **untrusted metadata**. `hidden` curates what retrieval sees; it applies to everybody. For rules per role use the [access policy](../policy/README.md).

**Teach it your vocabulary.** Enum labels are known from the schema. Register the values of other columns, and the words your users say for any value:
```ts
const voc = await qb.getVocabulary(ds.id);
await qb.putVocabulary(ds.id, { revision: voc.revision, terms: [
  { resource: "shop.orders", column: "status", value: "cancelled", aliases: ["called off"] },
] });
await qb.refreshSearchIndex(ds.id);   // only if the gateway has an embedding provider
```
- The gateway never reads your rows, so a value it was not told about is not known.
- Terms for columns that no longer exist are kept, listed in `issues` and not used.
- Run `refreshSearchIndex` after a schema, override or vocabulary change. Until then new metadata is found by its words only, and generate answers carry the `search_index_stale` warning. Hidden or deleted metadata stops matching at once, without a refresh.
- `generation.retrieval` in the answer lists the resources and vocabulary the model was shown.

**Joins.** The gateway follows foreign keys and declared relationships to add the tables a question needs but does not name. If your database has no foreign keys, declare relationships in the overrides. When two tables are linked more than once (`employee_id` and `approved_by`), describe each relationship. If the question still does not say which one it means, the answer may be a clarification, or carry the warning `ambiguous_join`; show that to the user.

## 5. Errors
`{"error":{"code","message","request_id","details":[{"field","reason"}]}}`. Branch on `code`:

| Status | Codes |
|---|---|
| 400 | `invalid_request`, `forbidden_field`, `invalid_principal`, `unsupported_api_version` |
| 401 | `unauthenticated` (all key problems look the same) |
| 403 | `tenant_not_allowed`, `insufficient_scope`, `policy_required`, `execution_disabled` |
| 404 / 405 / 409 | `not_found`, `method_not_allowed`, `conflict`, `introspection_not_configured` (409), `schema_not_registered` (409), `tenant_scope_required` (409), `plan_changed` (409) |
| 413 / 415 | `payload_too_large` (64 KiB; snapshots 4 MiB; overrides and policies 1 MiB), `unsupported_media_type` |
| 422 | `question_unsupported`, `prompt_budget_exceeded` (generate), `invalid_query` (execute; `details` lists the issues) |
| 502 | `introspection_failed`, `generation_failed`, `embedding_failed`, `execution_failed` |
| 503 | `engine_unavailable`, `service_unavailable`, `execution_busy` (retry later) |
| 504 | `generation_timeout`, `execution_timeout` |
| 500 | `internal_error` |

Quote `request_id` (also in the `X-Request-Id` header) when reporting problems.

## 6. Running queries
By default the gateway only returns queries, and your application runs them with its own credentials. It can also run them itself, on PostgreSQL.

**Turn it on (operator).** Set `QB_EXECUTION=enabled` ([all settings](../development.md#gateway-configuration)). Create a role that can only read, check it with `querybridge pg check-role`, turn on row-level security ([guide](../policy/README.md#postgresql-the-second-barrier)) and set `QB_EXECUTION_REQUIRE_RLS=true`. Provide the role's DSN in the tenant's namespace, as for [discovery](#4-registering-a-schema): `QB_DSN_<TENANT>__<NAME>`, or `<tenant>/<name>` in `QB_CREDENTIALS_DIR`. A file can be replaced while the gateway runs.

**Register the datasource** for execution, store its schema, and store an [access policy](../policy/README.md); without a policy nothing runs. The mode of a datasource cannot be changed later.
```ts
const ds = await admin.createDatasource({ name: "shop", kind: "postgresql", mode: "execution",
  credential_ref: "env:QB_DSN_ALPHA_OUTFITTERS__SHOP", tenant_column: "tenant_id" });
```

**Run a reviewed plan.** Send the IR, not the SQL. The gateway checks and compiles it again. With `plan_id` it only runs what the user has seen.
```ts
const plan = await qb.validate({ datasource_id: ds.id, ir: editedIr });
const res = await qb.execute({ datasource_id: ds.id, ir: plan.ir!, plan_id: plan.plan_id });
if (res.truncated) { /* tell the user that rows are missing */ }
```
`res.rows` is a list of rows, each a list of values in the order of `res.columns`. `truncated` is true when the gateway's limit on rows or bytes cut the result. It does not tell whether there are more rows than the query's own `limit`.

### From question to rows in one request
```ts
const res = await qb.generate({ datasource_id: ds.id, question: "open orders", options: { execute: true } });
if (res.execution?.status === "ok") show(res.execution.result.columns, res.execution.result.rows);
else if (res.execution) explain(res.execution.error);   // the plan is still in res.ir and res.query
```
The query runs exactly as through `execute`: same checks, limits and audit. Nobody has reviewed it, so show the plan with the rows. For "review, then run", leave the option out and call `execute` with the `plan_id`. A clarification runs nothing.

`stages` lists what ran, with durations. A failure in a stage is an error response, except in the last one:

| Stage | What it does | Fails with |
|---|---|---|
| `schema` | loads schema, policy and vocabulary for the caller | `schema_not_registered`, `policy_required`, `tenant_scope_required`, `execution_disabled` |
| `retrieval` | selects the part of the schema the model sees (model engine) | `question_unsupported`, `prompt_budget_exceeded` |
| `generation` | model calls and repairs | `engine_unavailable`, `generation_timeout`, `generation_failed`, `question_unsupported` |
| `recheck` | schema and policy are still the same | `plan_changed` |
| `validation`, `policy`, `compilation` | the same as `validate`; the model has already used up its repairs | `generation_failed` |
| `execution` | the same as `execute` | 200 with `execution.error`: `plan_changed`, `execution_busy`, `execution_timeout`, `execution_failed`, `service_unavailable` |

**Values** arrive without loss:

| `category` | JSON |
|---|---|
| `integer` | number; a string beyond ±(2^53 − 1) |
| `decimal` | string, `"10.50"` |
| `float` | number; `"NaN"`, `"Infinity"`, `"-Infinity"` as strings |
| `boolean` | `true` or `false` |
| `timestamptz` | string in UTC, `"2026-03-15T10:30:00.123456Z"` |
| `timestamp` | the same without `Z`, because PostgreSQL does not know the zone |
| `date`, `time`, `interval` | string, ISO 8601: `"2026-03-15"`, `"10:30:00"`, `"P1DT2H"` |
| `text`, `enum`, `uuid` | string |
| `json` | string with the JSON text; parse it yourself, since numbers in it may be large |
| `binary` | string, `"\\x00ff"` |
| `other` | string with PostgreSQL's text, also for arrays |
| arrays | array of the above, nested for more dimensions |

NULL is `null`. `infinity` and years BC stay PostgreSQL text.

**When it does not run:**
- `execution_disabled` (403): the gateway, the datasource or its kind does not execute. `whoami().execution_enabled` and `execution` in `listAdapters()` tell in advance.
- `execution_busy` (503): too many queries at once, in total or for your tenant. Nothing ran; try again later.
- `execution_timeout` (504): stopped at a deadline. Add a filter.
- `execution_failed` (502): the credential is missing, the role has too many rights, or the database reported an error. The operator finds the reason in the log by `request_id`.
- `service_unavailable` (503): among others, the attempt could not be recorded, so nothing ran.

Aborting the request (`signal`) or a timeout in the SDK (`executeTimeoutMs`, 35 s) stops the query in the database.

**Audit.** The table `qb_meta.execution_audit` in the metadata store has every attempt: when, tenant, subject, roles, application, key, datasource, `plan_id`, policy revision, outcome, number of rows and duration. It has no values and no query text. `started` without `finished` means that the outcome is unknown. Requests that are refused before that (wrong key, missing scope, malformed body) are only in the request log.
```sql
SELECT at, tenant_id, subject, datasource_id, event, outcome, row_count, duration_ms
FROM qb_meta.execution_audit WHERE at > now() - interval '1 day' ORDER BY id;
```

**Inside a Go program.** `pkg/querybridge` gives you the same gateway as an `http.Handler`, with the same settings and API. [`examples/embedded`](../../examples/embedded/main.go) mounts it behind the host's login. The host must remove the client's `QB-*` headers and set its own. The gateway then runs in your process and shares its memory; use the separate service if your process should not hold the credentials.

## 7. Compatibility
v1 changes are additive. While the spec is `-draft`, breaking changes are possible and are listed in [CHANGELOG.md](CHANGELOG.md). `/v1/queries/*` use `qb.ir/v1`, specified in [docs/ir/README.md](../ir/README.md) and published as the `IRv1Query` schema. The provisional `qb.ir/v0-draft` was removed in 1.0.0-draft.4. Plans can also be checked offline with `querybridge ir validate`. The rules for all formats, and the tests that guard them, are in [docs/compatibility.md](../compatibility.md).
