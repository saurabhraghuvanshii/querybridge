# Access policies (`qb.policy/v1`)

A policy says who may read what in one datasource: which tables, which columns, and which rows. The gateway applies it to every query, whether a person, an application or a model wrote it. Why it works this way: [ADR 0018](../adr/0018-policy-engine.md).

## Example
```json
{
  "format": "qb.policy/v1",
  "limits": { "max_rows": 200, "require_filter": { "shop.orders": ["placed_at", "id"] } },
  "rules": [
    {
      "id": "analysts",
      "roles": ["analyst"],
      "resources": {
        "shop.orders":    { "columns": ["*"], "except": ["total_amount"] },
        "shop.customers": { "columns": ["id", "tier"] }
      }
    },
    {
      "id": "support-sees-pending",
      "roles": ["support"],
      "resources": {
        "shop.orders": {
          "columns": ["id", "status", "placed_at"],
          "rows": { "op": "eq", "field": { "column": "status" }, "value": "pending" }
        }
      }
    }
  ]
}
```
With this policy:

| Who | Asks for | Gets |
|---|---|---|
| analyst | order IDs and status since Monday | all orders of their tenant since Monday |
| analyst | the total of an order | `unknown_column`, the same answer as for a column that does not exist |
| analyst | customers' email through a join | `unknown_column` |
| support | order IDs since Monday | only pending ones; `AND status = $n` is added to the query |
| anyone else | anything | `unknown_resource`; `generate` returns 422 `question_unsupported` without asking the model |

## Storing it
```ts
const cur = await qb.getPolicy(ds.id);                      // revision 0, policy null: none yet
const res = await qb.putPolicy(ds.id, { revision: cur.revision, policy });
console.log(res.issues);                                    // what does not fit the schema
```
- Reading needs the scope `policy:read`, writing `policy:write`. Do not give them to the keys your application uses for end users.
- A change applies to the next request. A `generate` that was still running returns 409 `plan_changed`.
- Always look at `issues`. A rule that does not fit the schema is stored but grants nothing.
- A policy cannot be deleted, only replaced. `"rules": []` refuses everything. To allow everything, write it down: `{"id": "all", "roles": ["*"], "resources": {"*": {"columns": ["*"]}}}`.
- Old revisions stay in the table `qb_meta.policies`. No endpoint returns them.

## Rules
Rules only grant. What no rule grants is refused, and the order of rules does not matter.

| Field | Meaning |
|---|---|
| `roles` | One of these roles from `QB-Roles`. `["*"]` is every caller, also without a role |
| `applications` | Optional: only through API keys of these applications |
| `resources` | Table ID (`schema.name`), or `"*"` for every table, to a grant |
| `columns` | Names, or `["*"]` for all. `["*"]` also covers columns that are added later; list names for tables with sensitive data |
| `except` | Not these, together with `["*"]` |
| `rows` | Optional: only rows that meet this condition |

**Row conditions** are [`qb.ir/v1` predicates](../ir/README.md) on the table's own columns, without relationships and relative times. They may use columns the caller cannot read. A value can be the caller:
```json
{ "op": "eq", "field": { "column": "assigned_to" }, "value": { "principal": "subject" } }
```
`subject` is `QB-Subject` and `tenant` is `QB-Tenant`. If the subject does not fit the column's type, the grant gives nothing.

**Several grants for one table are not mixed.** Suppose one rule gives you the amount of your own orders, and another the ID of all orders:
- IDs only: all orders.
- Amounts, or amounts and IDs: your own orders.
- Two columns that no single grant contains: refused with `policy_denied`.

Otherwise you could combine them and read the amount of everybody's orders.

**A table counts wherever it appears**: as the queried table, in a join, and inside `exists`. A joined row the policy hides looks like a missing one, so its fields are null.

**The tenant column** (`tenant_column` of the datasource) needs no grant. The gateway sets its value.

## Limits
Queries over a limit are refused, never cut. Limits apply to every caller. A missing one means the [limit of `qb.ir/v1`](../ir/README.md).

| Limit | Applies to | Issue |
|---|---|---|
| `max_rows` | `limit`. `generate` is told the lower number | `policy_limit_exceeded` |
| `max_offset` | `offset` | `policy_limit_exceeded` |
| `max_resources` | the queried table plus every relationship step | `policy_limit_exceeded` |
| `max_conditions` | conditions written in the query, not those of the policy | `policy_limit_exceeded` |
| `require_filter` | a query on this table must restrict one of these columns, for example an indexed date | `filter_required` |

`require_filter` stops accidental scans, not deliberate ones: `placed_at > 1970-01-01` satisfies it.

## Without a policy
Queries are restricted to the tenant only, and every answer has the warning `no_policy`. With `QB_REQUIRE_POLICY=true` they are refused with 403 `policy_required`. **Turn it on in production.** Executing a query always needs a policy.

A datasource with a policy also needs a `tenant_column`; otherwise the answer is 409 `tenant_scope_required`. If the database holds only one tenant's data, set `"allow_unscoped": true`.

## What a caller can still see
- `GET .../schema` shows only what the caller's roles may query.
- Snapshots, diffs, overrides and vocabulary show everything. Once there is a policy they need `policy:read`.
- **Descriptions are free text.** "Revenue is the sum of total_amount" names a column even if the policy hides it, and the model gets this text too. Check them, and replace them in the overrides.
- **Enum values and vocabulary** of a readable column are visible to every caller who may read it, whatever `rows` says.

## Reviewing and running a plan
`generate` and `validate` return a `plan_id`. It stands for this query, for this caller, under this schema and policy. Send it back when you act on the plan. If anything has changed, the answer is 409 `plan_changed`: validate again and show the new plan.

`POST /v1/queries/execute` makes all these checks again and runs the query, if the operator has enabled execution ([guide](../api/README.md#6-running-queries)). If your application runs the SQL itself, call `validate` immediately before, for the same user.

## PostgreSQL: the second barrier
The policy is applied by the gateway. Configure the database so that a mistake there does not expose data:

**1. Check the role** that runs the queries. It needs `SELECT` and nothing else.
```bash
export QB_INTROSPECT_DSN='postgres://readonly_role:…@db:5432/app?sslmode=require'
querybridge pg check-role -schema shop            # exit status 1 if it can write or bypass security
querybridge pg check-role -schema shop -strict    # also if a table has no tenant policy
```
It finds superuser and similar attributes, dangerous memberships, ownership, write privileges in any schema, missing row-level security, and views that bypass it. It cannot judge `SECURITY DEFINER` functions.

**2. Turn on row-level security**, so that PostgreSQL itself hides other tenants' rows.
```bash
querybridge pg rls -snapshot shop.schema.json -tenant-column tenant_id -role readonly_role > rls.sql
```
This only prints SQL. Read it, try it on a copy, and let an administrator run it. Row-level security affects **every** role that is not the table's owner, so other applications see no rows until they have a policy of their own.

Every transaction then has to set the tenant; without it no row is visible. The gateway does this when it runs queries, and with `QB_EXECUTION_REQUIRE_RLS=true` it refuses a role that is not restricted this way. In your own code:
```sql
BEGIN READ ONLY;
SELECT set_config('qb.tenant', $1, true);   -- true: only for this transaction
```
A role that may run any SQL can also set this value. Row-level security protects against mistakes in queries, not against somebody who has the role's password.

There is no such generator for MongoDB and EFL. There the conditions exist only in the query.
