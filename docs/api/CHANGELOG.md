# API changelog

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
