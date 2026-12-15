# ADR 0010 — Embedded, checksummed metadata migrations

Status: proposed (phase 02; owner chose Postgres-backed storage on 2026-12-16)

## Context
Datasource registration must survive restarts, and phase 03 adds the schema registry. The metadata schema therefore needs a versioned evolution mechanism now.

## Decision
- SQL files `internal/metastore/migrations/NNNN_name.sql` are embedded in the binary with `embed`. Versions must be contiguous from 1; a test enforces this.
- `querybridge migrate` (also run by the one-shot `migrate` Compose service before the gateway starts):
  - takes a session `pg_advisory_lock`, so concurrent migrators serialise;
  - creates `qb_meta.schema_migrations` if missing;
  - verifies every applied migration's SHA-256 against the embedded file, refusing on mismatch (`ErrChecksumMismatch`) or on an unknown newer version (`ErrUnknownMigration`);
  - applies each pending migration in its own transaction.
- The gateway does **not** migrate on startup. Its readiness probe fails (503) when migrations are pending, drifted or unknown. Schema changes are an explicit operator step.
- Migrations are forward-only. Rollback is restore-from-backup or a new corrective migration (documented in phase 19).
- `0001_datasources.sql` creates `qb_meta.datasources`. CHECK constraints mirror API validation (id, tenant, name, kind, mode, credential_ref format, mode ↔ credential consistency, description length) as a backstop. `UNIQUE (tenant_id, name)` and an index on `(tenant_id, id)` back tenant-scoped pagination.

## Consequences
- No new dependency: about 200 lines plus tests, which cover concurrency, idempotency and drift against a real database.
- Migrations still run as the owner role `qb_meta`. Splitting into a migration role and a least-privilege runtime role remains on the phase 03 list.

## Alternatives
golang-migrate or goose: mature, but they add dependencies and drivers for a small need. Revisit if we need down-migrations or multiple databases.
