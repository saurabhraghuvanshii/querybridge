# ADR 0013 — Deterministic PostgreSQL compiler and opt-in tenant scoping

Status: proposed (phase 05)

## Context
Validated `qb.ir/v1` (ADR 0012) must become SQL that a host can preview and, later (phase 11), the gateway can execute. Compilation is where most text-to-SQL systems go wrong:
- values interpolated into text;
- identifiers taken from model output;
- joins that multiply rows and inflate aggregates;
- three-valued `NOT` that silently drops NULL rows;
- time-zone drift;
- tenant filters that cover the base table but not joined or correlated ones.

The plan requires compilation to be separate from execution.

The fixture and most multi-tenant SaaS schemas use a shared-table model with a tenant column. Until phase 05 the gateway had no way to know which column that is, and placeholder SQL only pretended to bind the tenant. The owner chose an **opt-in `tenant_column`** per datasource.

## Decision
**A pure compiler.**
- `internal/pgsql` is a pure function: `Compile(query, schema, {Now, Tenant}) → {Text, Params, Columns}`.
- It does no I/O and has no global state; the clock is injected.
- The same inputs always produce byte-identical output, and golden files pin it.
- It takes only a validated `*ir.Query`, and it rechecks against the raw snapshot every reference it emits.

**Identifiers come from the registry only.**
- Schema, table, column, enum-type and output names are taken from the snapshot, then always double-quoted with `"` doubled.
- Aliases are generated (`t0`, `t1` …).
- No text from the IR document reaches SQL except output names. Those are validated as `^[a-z_][a-z0-9_]{0,62}$` and quoted.

**Values are parameters only.**
- Every literal is a positional parameter with an explicit cast (`$n::numeric`, `$n::"shop"."order_status"` …).
- The only string literals in SQL are bucket and unit names from a closed set, plus the LIKE escape character `'!'`.
- Text-match values are escaped (`!`, `%`, `_`) and use `ESCAPE '!'`.
- `limit` and `offset` are parameters too.

**Joins never multiply rows.**
- To-one field paths become `LEFT JOIN`s, one per distinct path prefix.
- A forward step over a database foreign key is trusted. Any other to-one step (declared relationships, reverse `one_to_one`) must target a primary key, unique constraint or non-partial, non-expression unique index. Otherwise compilation fails with `unsafe_join`.
- To-many paths compile only to `EXISTS` semi-joins.
- The fixture's split refunds prove the difference in integration tests: a naive join duplicates orders and inflates `sum`.

**Two-valued null logic is explicit.**
- Leaves already evaluate to false on NULL inside `WHERE`/`HAVING`, except under negation.
- So `not` compiles to `NOT COALESCE(p, false)`, and nothing else is wrapped.
- Ordering always spells out `NULLS FIRST|LAST`.

**Time.**
- Relative values are resolved at compile time with `Relative.Resolve(now, tz)` and bound as UTC timestamps.
- Buckets:
  - `timestamptz` uses `date_trunc(unit, col, $tz)`, which is DST-correct on PostgreSQL ≥ 14;
  - `timestamp` and `date` truncate without a zone.

**Aggregates.**
- `sum`/`avg` of integers are cast to `numeric`, so results are exact.
- GROUP BY and HAVING repeat expressions rather than output names.

**Tenant scoping (opt-in, fail closed).**
- `Datasource.tenant_column`: a nullable column name, validated in the API and by a database CHECK (migration 0003).
- When it is set, the compiler adds `<alias>.<tenant_column> = $1::text` for **every** table it references: the base table, every LEFT JOIN (inside `ON`, so outer-join semantics hold) and every table inside `EXISTS`.
- `$1` is always the server-derived `principal.tenant`, never anything from the IR.
- A referenced table without the column makes the query invalid (`tenant_scope_unavailable`), so it is never silently unscoped.
- When `tenant_column` is unset, queries are unscoped and carry a `not_tenant_scoped` warning. This suits single-tenant databases or databases that enforce RLS.

**API adoption.**
- `/v1/queries/generate` and `/validate` now plan against the datasource's latest snapshot plus overrides (409 `schema_not_registered` if there is none).
- They return the canonical IR, the compiled query with typed parameters and result columns, and the `SchemaRef` used.
- Engine output is treated exactly like client IR. If it fails validation or compilation, the API returns 502 `generation_failed` and logs the issue codes server-side; the IR is never returned.
- `execute` remains disabled.

## Consequences
- Hosts get previews that can be executed as-is: parameter values are typed and positional, and the column list describes the result.
- Opt-in scoping keeps single-tenant and RLS setups working, but a misconfigured multi-tenant datasource without `tenant_column` returns unscoped SQL. Mitigations: the warning on every response, and docs. Phase 11 execution will require scoping or an explicit acknowledgement before running such SQL.
- Tables that are shared across tenants (such as the fixture's `shop.tenants`) cannot be queried on a scoped datasource. That is intentional and fail-closed; per-resource scoping policies are future work.
- `date_trunc` with a time zone needs PostgreSQL ≥ 14. Older servers are out of scope.
- Compiled SQL depends on the snapshot; `SchemaRef` lets hosts detect a plan made against an older schema.

## Alternatives considered
- **Tenant scoping always required:** the safest option, but it breaks single-tenant and RLS deployments. Rejected for now; it can become a gateway policy later.
- **Resolve the tenant column per table from overrides:** more flexible but more configuration. Deferred until a real schema needs it.
- **Subqueries or `DISTINCT` to undo join duplication:** hides the problem and costs performance. EXISTS plus to-one-only joins avoids it by construction.
- **Inline literals with escaping:** rejected outright; parameters only.
- **An SQL builder library:** a small closed grammar does not need one, and handwritten emission keeps output deterministic and reviewable.
