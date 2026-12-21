# ADR 0011 — Schema registry, permission-scoped introspection, two discovery paths

Status: proposed (phase 03)

## Context
Later phases (retrieval, graph paths, IR validation, compilation) need a trusted, versioned description of each datasource's schema. In Phase 02, generation-only datasources were not allowed to hold credentials. The owner chose to support **both** discovery paths: the host introspects with its own credentials and uploads the result, or the gateway introspects using a credential reference.

## Decision
**Normalized snapshot (`qb.schema/v1`, `internal/schema`).**
- **Contents:** resources (tables, partitioned tables, views, materialized and foreign tables) with columns, keys (including composite ones), checks, indexes, enums and foreign-key relationships.
- **Normalization.** Every snapshot passes `schema.Normalize`, whether it was introspected or uploaded.
  - It validates identifiers: 1–63 bytes, no dots or control characters, which keeps `schema.name` IDs unambiguous.
  - It enforces limits and checks references.
  - It recomputes derived fields: ids, dense positions, capabilities from the type category, cardinality from PK/unique keys, and optionality from nullability. Client-supplied values for these are ignored.
  - It sorts every collection.
- **Content hash.** SHA-256 over the canonical encoding of format, enums, resources and relationships. It excludes `source` and `warnings`, so re-introspecting an unchanged schema always gives the same hash.

**Registry (migration `0002`, `qb_meta.schema_snapshots` and `schema_overrides`).**
- Snapshots are **immutable** (an `UPDATE` trigger rejects changes) and versioned per datasource. Writes are serialized with a row lock on the datasource.
- Uploading content identical to the latest version stores nothing and returns `created: false`.
- Every read recomputes the hash, and a mismatch fails closed (`ErrIntegrity` → 500).
- Rows reference `(tenant_id, datasource_id)` through a composite FK, so a row can never belong to a different tenant than its datasource.

**Overrides.**
- Developer metadata is stored separately: descriptions, synonyms, hidden resources and columns, relationship descriptions, hidden relationships, and declared relationships.
- Writes use optimistic concurrency (`revision`). Overrides survive re-introspection.
- References that no longer resolve are reported as `issues`, never silently dropped.
- The **effective schema** is the latest snapshot merged with the overrides. Hidden objects are removed together with every key, index, check, relationship and enum that references them.
- `hidden` curates what retrieval sees. It is **not** authorization; that is the job of phase 10's policy engine and database grants.

**Permission-scoped introspection (`internal/introspect`).**
- Only `pg_catalog` is read, with parameterized queries in a `READ ONLY` transaction. `statement_timeout` is set and `search_path` is pinned to `pg_catalog`.
- **Schema allowlist:** the caller must name the schemas. `pg_*` and `information_schema` are refused.
- **What is visible:** schemas need `USAGE` (`has_schema_privilege`); relations need SELECT on at least one column (`has_any_column_privilege`); columns need `has_column_privilege(SELECT)`. Partitions are folded into their parent.
- **Dependent objects:** keys, checks, indexes and FKs are kept only when every column they reference, and an FK's target, is visible.
- **What the snapshot never reveals:** omissions appear only as **counts**. A missing schema and an inaccessible one get the same warning. Comments of invisible objects are never read.

**Two discovery paths, one format.**
1. **CLI:** `querybridge introspect -schema … [-upload …]`, run by the host with its own read-only role. The DSN comes from an environment variable or a file, never a flag. The upload goes to `POST /v1/datasources/{id}/schema/snapshots`, with no redirects followed. The gateway never sees customer credentials.
2. **Gateway:** `POST /v1/datasources/{id}/schema/discover`, using the datasource's `introspection_credential_ref` (allowed in any mode). References are confined to the tenant's namespace:
   - `env:QB_DSN_<TENANT>__<NAME>`: the tenant is upper-cased, and NAME is groups of `[A-Z0-9]` joined by single underscores, which makes the split unambiguous.
   - `file:<tenant>/<name>`: resolved under `QB_CREDENTIALS_DIR` through `os.Root`, so symlinks cannot escape the directory.
   
   The namespace is checked at registration and again at use. `vault:` is recognized but refused for now. At most 2 discoveries run at once, each bounded by `QB_INTROSPECTION_TIMEOUT` (default 30 s). Errors are redacted to SQLSTATE or "connection failed".
   
   Both paths produce byte-identical content for the same role and schema, and the integration tests check this.

**API.** Schema operations use new scopes `schema:read` and `schema:write`. Uploading a snapshot decides what the model will later see, so it is separate from `datasources:*`. New error codes: `introspection_not_configured` (409) and `introspection_failed` (502).

## Alternatives considered
- **Gateway-only discovery:** simpler for users, but the gateway would hold credentials for every datasource, contradicting the generation-only posture.
- **CLI-only:** least credential exposure, but worse developer experience. Both are supported, and the CLI path is recommended.
- **Free-form `env:`/`file:` references, as for Phase 02's `credential_ref`:** rejected. A tenant could point the gateway at `QB_METADATA_DATABASE_URL` or at another tenant's DSN.
- **`information_schema`:** it filters by privilege on its own, but it hides some details (enum labels, index methods) and is slower. `pg_catalog` with explicit privilege functions is explicit and testable.
- **Storing snapshots as normalized relational tables:** deferred. A JSONB document plus a hash is simpler and immutable, and phase 08 can build graph tables from it.

## Consequences
- Later phases consume `EffectiveSchema` and must treat names, comments and check expressions as **untrusted text**. A visible table's comment may mention hidden objects; for example, the `orders` comment names `total_amount`.
- Integer id columns advertise `sum`/`avg`, because capabilities are type-level. Semantic restrictions arrive with vocabulary and policy (phases 07 and 10).
- The execution `credential_ref` from Phase 02 is not yet tenant-namespaced. Phase 11 must apply the same rules. (Done.)
