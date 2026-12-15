# API changelog

## 1.0.0-draft.1 (phase 02)
- Initial v1 contract:
  - `/v1/whoami`, datasources (create, list, get), queries (generate, validate, execute);
  - API key plus principal headers, the error envelope, and the `QB-API-Version` header.
- `ir` is provisional (`qb.ir/v0-draft`); only `version` is contractual.
- `execute` always returns `execution_disabled`.

### Known upcoming breaking changes (before v1 is declared stable)
- Phase 04 replaces the provisional `ir` with the typed IR schema and a new version string.
