# API changelog

## 1.0.0-draft.14 (phase 19)
Additive, with one change in behaviour, marked **changed**.
- **Changed:** a question in which no word matches the schema ("What is late?") is no longer refused with 422 `question_unsupported` before the model is asked. The model sees names and descriptions of resources, without columns, and can ask back. `retrieval.schema_scope` is then `overview`, a new value. Such a question now costs a model call.
- New warning `repeated_values`: a `sum` or `avg` takes a value of a referenced row once for every row that refers to it, so it counts several times ([IR](../ir/README.md)).
- `generation.prompt_version` is now `intent/v4`, and that of an analysis `agent/v2`. Both tell the model today's date in UTC.

## 1.0.0-draft.13 (phase 16)
Additive, but the new limits are on by default: clients should handle 429 and `Retry-After`.
- New error code `rate_limited` (429), on every `/v1` endpoint: the tenant sent too many requests, asked too many questions, or has too many of them open ([limits](../operations/observability.md#limits)).
- New error code `generation_busy` (503) on `generate` and `/v1/analyses`: the gateway is answering as many questions as it can.
- 429 always carries `Retry-After` in seconds. So do 503 answers for a busy or unreachable part, and 502 `embedding_failed` while the gateway does not call the embedding provider.
- `generate` answers 503 `engine_unavailable` at once while the model provider keeps failing, instead of trying it for every question.
- A metadata store that does not answer now gives 503 `service_unavailable` after `QB_METADATA_TIMEOUT` (5 s). Before, a store that failed during a request gave 500 `internal_error`, and one that hung gave no answer.
- SDK: `ApiError.retryAfterSeconds` and the new codes.

## 1.0.0-draft.12 (phase 13)
Additive. Without `QB_AGENT=enabled` the new endpoint answers 403 and everything else is unchanged.
- New endpoint `POST /v1/analyses` and scope `analysis:run`: a model answers a question with several queries, within limits ([guide](README.md#analyses)). It also needs `query:generate` and `query:execute`. Existing keys do not have the scope; create a new key.
- New error code `analysis_disabled` (403). `whoami` has `analysis_enabled`.
- SDK: `analyze()` with its own deadline `analyzeTimeoutMs`, and the `Analysis*` types.

## 1.0.0-draft.11 (phase 12)
Additive.
- `generate` takes `options.execute`: it also runs the query and returns `execution` with the rows or the error ([guide](README.md#from-question-to-rows-in-one-request)). It needs `query:execute`. `mode` is then `execution`.
- `generate` answers have `stages`: which steps ran, and for how long.
- SDK: `options.execute`; `generate()` then waits for `generateTimeoutMs` plus `executeTimeoutMs`. New types `Stage`, `Execution`, `ResultSet`.

## 1.0.0-draft.10 (phase 11)
Additive. A gateway without `QB_EXECUTION=enabled` answers as before.
- `execute` can run queries on PostgreSQL ([guide](README.md#6-running-queries)): 200 with `ExecuteResponse` (`columns`, `rows`, `row_count`, `truncated`, `duration_ms`, and the query, schema and policy it ran under).
- `mode: "execution"` can be registered when execution is enabled. `credential_ref` must then be in the tenant's namespace, and the kind must support execution (400 otherwise).
- `Adapter.execution` says whether this gateway runs queries of a kind.
- New error codes: `execution_busy` (503), `execution_timeout` (504), `execution_failed` (502). `execution_disabled` also covers datasources and kinds that are not executed.
- SDK: `execute()` returns `ExecuteResponse` instead of `unknown` and has its own deadline, `executeTimeoutMs`. New type `Cell`.

## 1.0.0-draft.9 (phase 10)
Datasources without a policy behave as before, with one more warning. Exceptions are marked **changed**.
- New endpoints `GET` / `PUT /v1/datasources/{id}/policy` and scopes `policy:read`, `policy:write` ([guide](../policy/README.md)). Existing keys do not have the scopes; create a new key.
- With a policy, `generate`, `validate` and `GET .../schema` only know what the caller may query, and row conditions are added to queries. New issue codes: `policy_denied`, `policy_limit_exceeded`, `filter_required`.
- New warnings: `no_policy` (**changed**: on every answer for a datasource without one) and `rows_restricted`.
- `generate` and `validate` return `policy` (revision and hash) and `plan_id`. `execute` accepts `plan_id`.
- New error codes: `policy_required` (403), `tenant_scope_required` (409), `plan_changed` (409), `invalid_query` (422).
- **Changed:** `execute` now validates and authorizes the query first. `execution_disabled` is only returned for a query that would be allowed; without a policy the answer is `policy_required`.
- **Changed**, once a datasource has a policy: snapshots, diff, overrides and vocabulary need `policy:read` in addition to `schema:read`, and changing `tenant_column` needs `policy:write`.
- `AdapterCapabilities` has `row_filters`.
- Operators can set `QB_REQUIRE_POLICY=true`; datasources without a policy are then refused.
- SDK: `getPolicy`, `putPolicy`, the policy types and the new codes.

## 1.0.0-draft.8 (phase 09)
Additive for PostgreSQL datasources, whose compiled queries are unchanged. Clients that treat `kind` or `dialect` as a closed set need to accept more values.
- `Datasource.kind` can be any kind the gateway has an adapter for: `postgresql`, `mongodb`, `efl` or a custom one. The schema is a pattern instead of an enum. An unknown kind is still 400 `invalid_request`.
- New endpoint `GET /v1/adapters` (`datasources:read`): the kinds, and which parts of `qb.ir/v1` each supports.
- `CompiledQuery.dialect` can be `mongodb`, `efl/1` or a custom adapter's. Check it before you run a query. Parameter types are those of the target system.
- New issue code `unsupported_by_adapter`: the IR is valid but the datasource's kind cannot do this. `generate` returns 422 `question_unsupported` when repairs do not get around it.
- Only `postgresql` can be introspected by the gateway. For other kinds, `introspection_credential_ref` is 400 `invalid_request` and `POST .../schema/discover` is 409 `introspection_not_configured`; upload a snapshot.
- `generate` and `validate` return 503 `service_unavailable` for a datasource whose adapter was removed from the gateway.
- SDK: `listAdapters`, `mongoCommand`, and the types `Adapter`, `AdapterCapabilities`, `AdapterTypeSupport` and `DatasourceKind`.

## 1.0.0-draft.7 (phase 08)
Additive. Existing clients keep working.
- `Retrieval`: new optional `joined`: the members of `resources` that did not match the question themselves but connect the others, or are what those refer to.
- New warning code `ambiguous_join`: the query uses one of several relationships between two resources and the question does not say which one it means. Show it to the user or ask them.
- `generation.prompt_version` is now `intent/v3`.

## 1.0.0-draft.6 (phase 07)
Additive. Existing clients keep working.
- New endpoints:
  - `GET` / `PUT /v1/datasources/{id}/vocabulary`: stored values and the words people use for them (`schema:read` / `schema:write`; `PUT` needs the current `revision`);
  - `GET /v1/datasources/{id}/search-index`: freshness of the embeddings (`schema:read`);
  - `POST /v1/datasources/{id}/search-index/refresh`: embeds what changed (`schema:write`). Both search-index endpoints return 503 when the gateway has no embedding provider.
- `Generation`: new optional `retrieval` (`schema_scope`, `method`, `resources`, `vocabulary`): what the model was shown.
- New error code `embedding_failed` (502). New warning codes `retrieval_degraded` and `search_index_stale`.
- Behaviour: a schema too large for the prompt is now searched for the relevant part, so 422 `prompt_budget_exceeded` is rare unless the operator sets `QB_RETRIEVAL=off`. When nothing in a searched schema matches the question, the answer is 422 `question_unsupported`.
- SDK: `getVocabulary`, `putVocabulary`, `getSearchIndex`, `refreshSearchIndex` (default deadline 135 s).

## 1.0.0-draft.5 (phase 06)
Additive. Existing clients keep working.
- `GenerateResponse`: new optional `generation` (`Generation`: `provider`, `model`, `prompt_version`, `calls`, `repairs`), set by the model engine. `engine` can now be `model`.
- `POST /v1/queries/generate` can return:
  - 422 `question_unsupported`: the question is not answerable as a read query, or the model declined it;
  - 422 `prompt_budget_exceeded`: the effective schema is too large for the prompt;
  - 504 `generation_timeout`: the model did not answer within the gateway's deadline.
- New error codes: `generation_timeout`, `question_unsupported` and `prompt_budget_exceeded`.
- SDK: `generate()` uses its own deadline, `generateTimeoutMs` (default 75 s), and every method accepts a per-request `timeoutMs`.

## 1.0.0-draft.4 (phase 05)
**Breaking** for `/v1/queries/*`, as announced in draft.3.
- `generate`, `validate` and `execute` take `qb.ir/v1` (`IRv1Query`). The provisional `IR` component and `qb.ir/v0-draft` are removed, and v0 documents are now invalid (`unsupported_version`).
- `generate` and `validate` now validate the IR against the datasource's latest registered schema and compile it to parameterized PostgreSQL:
  - with no snapshot they return 409 `schema_not_registered`;
  - `generate` returns 502 `generation_failed` when the engine's output does not validate or compile (the output is never returned).
- `ValidateResponse`:
  - removed `engine` and `simulated`;
  - added `warnings`, `ir` (canonical, only when valid) and `schema`;
  - `issues[].code` uses the IR issue codes plus `tenant_scope_unavailable` and `unsafe_join`.
- `GenerateResponse`: `ir` is the canonical `IRv1Query`; new `schema` (`SchemaRef`).
- `CompiledQuery`: new required `columns` (name, category, array, enum, nullable); `parameters[].type` is the PostgreSQL cast type.
- `Warning`: new optional `path`. New warning code `not_tenant_scoped`.
- `Datasource`: new `tenant_column` (nullable, required in responses). It can be set on create and changed or cleared with `PATCH`.
- New error codes: `schema_not_registered` (409) and `generation_failed` (502).

**Migration for clients**
1. Register or upload a schema snapshot before calling generate or validate.
2. Set `tenant_column` on multi-tenant datasources.
3. Send `qb.ir/v1` documents.
4. Stop reading `ValidateResponse.engine` and `simulated`.

## 1.0.0-draft.3 (phase 04)
Additive. No endpoint, request or response changes.
- New schema components `IRv1Query` and `IRv1*` describe the typed IR `qb.ir/v1` (specification: [docs/ir/README.md](../ir/README.md)).
- `/v1/queries/*` still accept the provisional `qb.ir/v0-draft` body.

### Upcoming breaking change (phase 05)
- `/v1/queries/generate`, `validate` and `execute` will take and return `IRv1Query` instead of the provisional `IR`. `qb.ir/v0-draft` documents will then be rejected with `unsupported_version`.
- `ValidateResponse.issues[].code` will use the IR issue codes listed in docs/ir/README.md.

## 1.0.0-draft.2 (phase 03)
All changes are additive. Existing clients keep working, but existing API keys need the new scopes to use the schema endpoints.
- New scopes: `schema:read` and `schema:write`.
- New error codes: `introspection_not_configured` (409) and `introspection_failed` (502).
- `Datasource` now has `introspection_credential_ref` (nullable). It can be set at creation or with the new `PATCH /v1/datasources/{id}`, which also updates `description`.
- New schema registry endpoints under `/v1/datasources/{id}/schema`:
  - `GET` (effective schema)
  - `POST .../discover`
  - `GET`/`POST .../snapshots`
  - `GET .../snapshots/{version}`
  - `GET .../diff`
  - `GET`/`PUT .../overrides`
- Body limits: snapshot uploads 4 MiB, overrides 1 MiB; everything else is still 64 KiB.

## 1.0.0-draft.1 (phase 02)
- Initial v1 contract:
  - `/v1/whoami`, datasources (create, list, get), queries (generate, validate, execute);
  - API key plus principal headers, the error envelope, and the `QB-API-Version` header.
- `ir` is provisional (`qb.ir/v0-draft`); only `version` is contractual.
- `execute` always returns `execution_disabled`.

### Known upcoming breaking changes (before v1 is declared stable)
- Phase 04 replaces the provisional `ir` with the typed IR schema and a new version string. (Done in draft.3 as a published schema; the endpoints switch in phase 05.)
