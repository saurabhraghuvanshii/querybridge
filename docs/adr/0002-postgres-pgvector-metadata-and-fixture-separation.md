# ADR 0002 — PostgreSQL + pgvector metadata store, separate from datasources

Status: proposed (phase 01)

## Context
QueryBridge needs a control-plane store for schema snapshots, relationship graphs, vocabulary and embeddings. It also needs to talk to customer datasources. Mixing the two would put customer data and control metadata under the same credentials and blast radius.

## Decision
- Control-plane metadata lives in its own database (`querybridge_meta`, role `qb_meta`, schema `qb_meta`) with the `vector` extension (pgvector 0.8.1, PostgreSQL 18).
- Datasources are separate databases with separate credentials. The local fixture datasource is `shop_fixture`, owned by NOLOGIN `shop_owner`; the gateway's future execution role `qb_readonly` has `SELECT` only, `default_transaction_read_only=on`, `statement_timeout=5s`, `idle_in_transaction_session_timeout=10s`, a connection limit, and no `CONNECT` on the metadata DB.
- `PUBLIC` has no `CONNECT` on either database.
- Locally both databases share one container for convenience; that is a dev-only shortcut, not a deployment recommendation.
- Gateway readiness depends on the metadata store only (connectivity + pgvector installed). Datasources are not readiness dependencies: one tenant's unreachable datasource must not take the gateway out of rotation.

## Consequences
- Metadata migrations and datasource access evolve independently; registry tables arrive in phase 03 via versioned migrations (none are invented now).
- Row-level security, connection-pool tenant reset and per-tenant policies are phase 10/11 work; phase 01 enforces tenant consistency structurally via composite foreign keys only.

## Alternatives
- Dedicated vector DB — rejected until measurements show pgvector is insufficient (architecture: "Redis/extra stores only after measurement").
- SQLite for metadata — rejected: no pgvector, diverges from production target.
