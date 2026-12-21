# ADR 0018 — Policy engine and security boundary

Status: proposed (phase 10). Guide: [docs/policy](../policy/README.md).

## Context
Until now every caller of a tenant could query every column that was not hidden for everybody. The plan asks for table, column and row rules per principal, limits, and proof that a stale policy, a forbidden join or a hostile model cannot get around them.

## Decision
**One document per datasource, grants only.** A rule gives roles access to tables, columns and optionally rows. There are no deny rules, so there is no precedence to get wrong. The document is parsed strictly; an unknown key is an error, not an ignored restriction.

**Cut the schema first.** The effective schema is reduced to what the principal may use before anything reads it. Retrieval, join search, the prompt and validation get only the result. A forbidden column therefore gives the same answer as a missing one, and the model never learns its name from the structure.

**Check again after validation.** `Authorize` walks the finished query, applies the limits and determines the row conditions. It does not rely on the first step.

**Grants are not mixed.** For each table, only grants that contain all columns the query uses there count, and their row conditions are combined with OR. Combining columns of one grant with rows of another would give data that neither allows.

**Adapters apply row conditions.** They are part of the request and are added wherever a table is read, next to the tenant condition. An adapter that does not declare `row_filters` is refused. For an outer join the condition is part of the join, so a hidden row looks like a missing one. The conformance suite has 10 cases for this.

**A rule that no longer fits grants nothing.** If the column of a row condition disappears, the grant does too, and `issues` says why.

**Nothing is cached.** Schema and policy are read for every request. `generate` compares them again when the model has answered. `plan_id` is a hash of principal, schema, policy and query; `execute` recomputes it. There is no store of approved plans that could become stale.

**No policy: allow with a warning** (owner's decision). Existing installations keep working. `QB_REQUIRE_POLICY=true` refuses instead. Execution always needs a policy.

**The database as a second barrier.** `internal/pgguard` opens read-only transactions that carry the tenant, checks what a role can do, and writes row-level security policies. An administrator runs the SQL; the gateway never does. Execution uses the transactions ([ADR 0019](0019-query-execution.md)).

## Evidence
- The 10 row cases return the same rows on PostgreSQL as the same condition written into the query, and MongoDB and EFL return the same rows as PostgreSQL for those they support.
- With the generated policies, a query without any tenant condition sees only its tenant's rows, on one shared connection with changing tenants.
- Commands and results are in the phase report.

## Consequences
- Each request reads the policy from the metadata store. If it is down, queries fail.
- Limits are per datasource, not per role.
- Roles come from the host application and are trusted like the tenant and subject.
- Free text in descriptions, and enum values, are not covered by rules.
- `plan_id` changes with every schema or policy change, even when the query is not affected. This costs a repeated validation and is simple to reason about.
- Adapters written for phase 09 keep working, but queries with row conditions are refused until they declare `row_filters`.

## Alternatives considered
| Option | Why not |
|---|---|
| OPA, Cedar or Casbin | A further language and dependency. They answer yes or no; the hard part here is turning row rules into query conditions |
| Deny rules | Need precedence. A forgotten one exposes data; a forgotten grant gives an error |
| Row-level security only | PostgreSQL only, no columns or limits, and it affects other applications |
| Telling callers that a column exists but is forbidden | Easier to debug, but reveals the schema. `issues` and `policy:read` are for administrators |
| Letting the model see everything and filtering afterwards | Names reach the provider, and the model builds plans that must be refused |
| Lowering `limit` silently | The result would look complete |
| Signed plan tokens | Need keys and expiry; recomputing the hash needs neither |
| Refusing datasources without a policy by default | Safer, but breaks existing installations. Available as a setting |
