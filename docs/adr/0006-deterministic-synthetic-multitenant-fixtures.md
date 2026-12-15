# ADR 0006 — Deterministic synthetic multi-tenant fixtures

Status: proposed (phase 01)

## Context
Every later phase (introspection, IR, compiler, graph paths, policy, evaluation) needs a database whose contents are known exactly and that exercises multi-tenant edge cases. Real customer data must never be used.

## Decision
`fixtures/postgres/` provides an e-commerce schema `shop` in database `shop_fixture`:
- 3 tenants with distinct regions; one tenant uses EUR (mixed-currency aggregation trap).
- `customers`, `products`, `orders`, `order_items` (bridge table, composite PK), `refunds` (1-to-many from orders).
- Every child→parent FK includes `tenant_id` (composite FKs onto `UNIQUE (tenant_id, id)`), so cross-tenant references are rejected by the database.
- Enums, NULL-able columns, table/column comments (business synonyms for later retrieval), indexes.
- Deliberate edge cases: customers with NULL country (6), customers with no orders (3), never-ordered inactive products (3), orders with two refunds (6), partial refunds with NULL reason.
- Data generated with `generate_series` and modular arithmetic — no `random()`/`now()` — so re-seeding is byte-identical (verified by an MD5 digest in `scripts/integration.sh`).
- Emails use the reserved `.example` TLD; names are "Synthetic Customer N-M".
- `fixtures/postgres/checks/seed_checks.sql` asserts exact counts, sums, invariants, cross-tenant FK rejection and role privileges; any mismatch raises and exits non-zero.
- Schema/seed scripts refuse to run in any database other than `shop_fixture`.

## Consequences
- Expected values in tests are exact and stable; changing the generator requires updating `seed_checks.sql` and the integration test expectations together.
- The dataset is small (150 orders); performance testing needs a separate scaled generator (phase 16).
