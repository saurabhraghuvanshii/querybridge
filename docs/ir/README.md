# qb.ir/v1 — typed query IR

`qb.ir/v1` is the typed intermediate representation of a read query. A
model (from phase 06) or a person editing filters produces IR; the gateway
parses it strictly, validates it against the datasource's **effective
schema** (the schema registry snapshot with overrides applied and hidden
objects removed) and only then compiles it to a parameterized query with
the adapter for the datasource's kind ([docs/adapters](../adapters/README.md)). The IR never carries SQL, expressions, function calls, tenant or
identity.

- Go implementation: `internal/ir` (parser, validator, semantics helpers).
- JSON schema: `IRv1Query` and related `IRv1*` components in
  [`api/openapi.yaml`](../../api/openapi.yaml). The schema checks shape only;
  name resolution, types and capabilities need the registry.
- Offline check: `querybridge ir validate -schema snapshot.json plan.json`.
- Design rationale: [ADR 0012](../adr/0012-typed-query-ir.md).

Status: specified, validated and compiled. `/v1/queries/generate`,
`validate` and `execute` take and return `qb.ir/v1` (API 1.0.0-draft.4);
the provisional `qb.ir/v0-draft` is gone.

## Example

"Monthly revenue per currency this year, excluding cancelled orders, for
months above 1000":

```json
{
  "version": "qb.ir/v1",
  "resource": "shop.orders",
  "where": {"op": "and", "args": [
    {"op": "ne", "field": {"column": "status"}, "value": "cancelled"},
    {"op": "gte", "field": {"column": "placed_at"}, "value": {"relative": {"unit": "year", "amount": 0}}}
  ]},
  "group_by": [
    {"field": {"column": "placed_at"}, "bucket": "month", "as": "month"},
    {"field": {"column": "currency"}}
  ],
  "aggregates": [
    {"fn": "count", "as": "orders"},
    {"fn": "sum", "field": {"column": "total_amount"}, "as": "revenue"}
  ],
  "having": {"op": "gt", "ref": "revenue", "value": "1000.00"},
  "order_by": [{"ref": "month"}, {"ref": "revenue", "direction": "desc"}],
  "limit": 120,
  "timezone": "Europe/Berlin"
}
```

More examples: `internal/ir/testdata/valid/` (inputs) and
`internal/ir/testdata/canonical/` (their canonical forms).

## Document

| Key | Required | Meaning |
|---|---|---|
| `version` | yes | Always `"qb.ir/v1"`. Checked first; other versions are rejected with `unsupported_version`. |
| `resource` | yes | Resource ID (`schema.name`) from the registry. |
| `select` | row queries | 1–100 items `{"field": Field, "as"?: alias}`. |
| `where` | no | Predicate over fields. |
| `group_by` | no | 1–10 items `{"field": Field, "bucket"?: unit, "as"?: alias}`. |
| `aggregates` | no | 1–20 items `{"fn", "field"?, "as"}`. |
| `having` | no | Predicate over output names (`ref`); aggregate queries only. |
| `order_by` | no | 1–10 items `{"field" \| "ref", "direction"?: asc\|desc, "nulls"?: first\|last}`. |
| `limit` | yes | 1–1000. |
| `offset` | no | 0–10000; requires `order_by`. |
| `timezone` | no | IANA name, default `UTC`; `Local` is rejected. |
| `extensions` | no | Reserved for namespaced extensions (`vendor.name`); the core gateway supports none and rejects each with `unsupported_extension`. |

A **row query** has `select`; an **aggregate query** has `group_by` and/or
`aggregates` and returns exactly those outputs (no `select`). Output names
are `as`, or the column name, and must be unique.

**Field**: `{"column": name, "via"?: [Step]}`. **Step**:
`{"relationship": id, "direction"?: "forward"|"reverse"}`. Relationship IDs
come from the registry (`<from resource>.<constraint name>`). `forward`
follows the foreign key from the referencing resource to the referenced one
and is always to-one; `reverse` goes back and is to-one only for
`one_to_one` relationships. Fields (in select, group_by, aggregates, where,
order_by) may only follow to-one steps, at most 3, so a field has at most one
value per row and joins can never multiply rows. To filter through to-many
relationships use `exists`.

**Aliases** (`as`) match `^[a-z_][a-z0-9_]{0,62}$`.

## Predicates

| `op` | Shape | Meaning |
|---|---|---|
| `and`, `or` | `args`: 1–50 predicates | Conjunction / disjunction. |
| `not` | `arg`: predicate | Negation (two-valued, see nulls). |
| `eq`, `ne`, `lt`, `lte`, `gt`, `gte` | operand + `value` | Comparison. |
| `in`, `not_in` | operand + `values` (1–100 scalars) | Membership; duplicates are removed. |
| `contains`, `starts_with`, `ends_with` | operand + `value` (text) + `case_sensitive`? (default false) | Literal text match: `%` and `_` have no special meaning. |
| `is_null`, `is_not_null` | operand | Null checks; allowed on every column. |
| `exists` | `path` (1–3 steps, any cardinality) + `where`? | True if at least one related row (matching `where`, evaluated on the resource reached) exists. Only in `where`. |

The operand is `field` in `where` and `ref` (an output name) in `having`,
never both. Predicates nest at most 10 levels and 200 nodes.

## Capabilities

Which operators and aggregates apply to a column follows from its type
category and the registry's derived capabilities. Arrays of any type allow
only `is_null`, `is_not_null` and `count`. Text and enum columns can be
sorted but not range-compared: text order depends on collation and enum
order is declaration order.

| Category | Leaf operators | Aggregates |
|---|---|---|
| integer | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max |
| decimal | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max |
| float | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max |
| text | eq ne in not_in contains starts_with ends_with is_null is_not_null | count count_distinct min max |
| boolean | eq ne in not_in is_null is_not_null | count count_distinct |
| date | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max |
| timestamp | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max |
| timestamptz | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max |
| time | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct min max |
| interval | eq ne lt lte gt gte in not_in is_null is_not_null | count count_distinct sum avg min max |
| uuid | eq ne in not_in is_null is_not_null | count count_distinct |
| json | is_null is_not_null | count |
| enum | eq ne in not_in is_null is_not_null | count count_distinct min max |
| binary | is_null is_not_null | count |
| other | is_null is_not_null | count |

Grouping requires equality (not json/binary/other/arrays); sorting requires
the registry's `sort` capability. `bucket` applies to date (`day` … `year`)
and timestamp/timestamptz (`hour` … `year`) fields.

Aggregate result types: `count` and `count_distinct` → integer, never NULL.
`sum`/`avg` of integer or decimal → decimal (exact); of float → float; of
interval → interval. `min`/`max` keep the input type. Everything except
count is NULL when there is no non-NULL input. `count` without a field
counts rows; with a field it counts non-NULL values.

## Values

Literals are typed by their operand; there is no implicit conversion.

| Operand | JSON literal | Canonical form |
|---|---|---|
| integer | number without fraction or exponent, 64-bit | number |
| decimal | string `"-123.45"` (or a plain number without exponent) | string, digits and scale preserved; `-0` → `0` |
| float | number | shortest round-trip number |
| text | string ≤ 1000 characters, no NUL | unchanged |
| boolean | `true` / `false` | unchanged |
| date | `"YYYY-MM-DD"` | unchanged |
| timestamp | `"YYYY-MM-DDTHH:MM:SS[.ffffff]"` without offset | trailing fractional zeros removed |
| timestamptz | RFC 3339 with explicit offset, ≤ microseconds | converted to UTC (`Z`) |
| time | `"HH:MM:SS[.ffffff]"` | trailing fractional zeros removed |
| interval | ISO 8601 duration (`P1Y2M`, `PT1H30M`, `-P3D`) | upper case |
| uuid | canonical 8-4-4-4-12 hex | lower case |
| enum | one of the enum's labels (case-sensitive) | unchanged |
| json, binary, other, arrays | — | not comparable |

**Relative time** `{"relative": {"unit", "amount"}}` (date, timestamp,
timestamptz operands; comparisons only, not `in`): the start of the current
`unit` in the query's `timezone`, plus `amount` units (−10000…10000).
Units: `minute`, `hour`, `day`, `week` (ISO, Monday start), `month`,
`quarter`, `year`; date operands accept `day` and larger. Days and larger
units use calendar arithmetic (local midnight stays midnight across DST);
minutes and hours use elapsed time. "Last 30 days" is
`gte {day,-30}` and `lt {day,0}`. The instant is resolved once per query,
from the gateway clock, when it is compiled.

**Decimals** never pass through binary floating point: the literal text is
kept and emitted as a JSON string. A decimal literal against an integer
column is a `type_mismatch`, never truncated.

**Dates and time zones**: a `timestamptz` literal must state its offset; a
`timestamp` (without time zone) literal must not. A date literal cannot be
compared with a timestamp; use a timestamp literal or a relative value.
`timezone` decides relative values and bucket boundaries of `timestamptz`
fields; `timestamp` fields are bucketed on their stored wall-clock time.

## Null semantics

The IR uses **two-valued logic**, so editing filters never produces
"unknown":

- Every leaf predicate except `is_null` is **false** when its operand is
  NULL. So `ne`, `not_in` and text matches exclude NULLs.
- `not` negates that result: `not(eq x)` **includes** rows where the field is
  NULL, unlike `ne x`.
- A field reached through a relationship is NULL when the related row is
  missing (nullable foreign key, reverse one_to_one, or a declared
  relationship that the database does not enforce).
- `exists` is false when no related row exists.
- Sorting puts NULLs **last** for both directions unless `nulls` says
  otherwise. Group-by puts all NULLs in one group.

The PostgreSQL compiler implements these exactly: `not p` compiles to
`NOT COALESCE(p, false)`, and every ORDER BY item spells out `NULLS FIRST`
or `NULLS LAST`. Integration tests compare the results with hand-written
reference SQL over the NULL rows in the fixture. The other adapters must
return the same rows for whatever they support.

## Ordering and pagination

Without `order_by` the order is unspecified. `offset` requires `order_by`.
When offsetting a row query whose ordering does not include the resource's
primary key, the result carries the `unstable_pagination` warning: rows with
equal sort keys may repeat or be skipped between pages. Keyset pagination is
future work.

## Validation issues

Validation reports every problem it finds (up to 50) as
`{"path", "code", "message"}`, where `path` is a JSON pointer into the IR.
Unknown and hidden objects produce identical issues, so the IR never reveals
what overrides hide.

Validation runs in two stages. **Structural** problems (JSON shape, unknown
or forbidden keys, operators, limits) are reported first, all together.
**Semantic** problems (names, relationships, capabilities, literal types)
are reported only once the document is structurally valid, because they
need a well-formed tree to resolve against the schema. A model repair loop
may therefore need two rounds.

| Code | Meaning |
|---|---|
| `malformed_ir` | Not a single valid UTF-8 JSON object. |
| `too_large` | Larger than 64 KiB. |
| `too_complex` | Nesting, node or predicate limits exceeded. |
| `duplicate_key` | A key repeats within an object (parsers would disagree on its value). |
| `unknown_field` | Key not defined for this object or operator. |
| `forbidden_field` | Tenant or identity supplied; they are derived from authentication. |
| `raw_expression_rejected` | A key such as `sql`, `expression`, `raw` or `function`: raw query text is never part of the IR. |
| `missing_field` | A required key is absent. |
| `invalid_type` | Wrong JSON type. |
| `invalid_value` | Malformed value (date, alias, enum label, unit, time zone …). |
| `out_of_range` | Number or list length outside its limits. |
| `unsupported_version` | `version` is not `qb.ir/v1`. |
| `unsupported_operator` | `op` or `fn` outside the closed set. |
| `unsupported_extension` | An extension the gateway does not support. |
| `unknown_resource` | Not in the effective schema. |
| `unknown_column` | Not a visible column of the resource reached. |
| `unknown_relationship` | Not in the effective schema. |
| `invalid_relationship_path` | A step does not connect, or a field path is not to-one. |
| `operator_not_supported` | Operator, grouping or sorting not supported for the operand's type. |
| `aggregation_not_supported` | Aggregate not supported for the field's type. |
| `type_mismatch` | Literal of the wrong type for its operand. |
| `null_value_not_allowed` | `null` as a value; use `is_null` / `is_not_null`. |
| `duplicate_output_name` | Two outputs share a name. |
| `unknown_reference` | `ref` does not name an output of the query. |
| `invalid_combination` | Keys that cannot be used together (select with aggregates, having without aggregation, field and ref, offset without order_by, exists in having …). |

The compiler can refuse valid IR with three more codes: `unsupported_by_adapter`
(the datasource's kind cannot do this; see [docs/adapters](../adapters/README.md)),
`tenant_scope_unavailable` and `unsafe_join`.

Warnings (valid IR): `unstable_pagination`, `float_equality` (equality on a
float column is inexact; prefer a range), `repeated_values` (`sum` or `avg` of
a field reached through a `many_to_one` step: a value shared by several rows of
`resource` counts once for each of them, such as the total of an order summed
over its lines).

## Limits

64 KiB per document; JSON nesting 64 and 5000 values; predicates 10 levels
and 200 nodes; 50 args per `and`/`or`; 100 `in` values; 3 relationship
steps; 100 select, 10 group-by, 20 aggregate and 10 order-by items; text
literals 1000 characters; decimals 100 digits; limit 1000; offset 10000.
