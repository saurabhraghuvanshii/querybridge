# ADR 0012 — Typed query IR (qb.ir/v1)

Status: proposed (phase 04)

## Context
Natural language becomes a query in two steps: a model proposes a plan (phase 06), and a deterministic compiler turns it into SQL (phase 05). Model output is untrusted, and end users will edit plans as filters (phase 14). The plan format therefore has to:
- be expressive enough for e-commerce and admin search: projection, nested filters, relationships, grouping, ordering and pagination;
- be closed, so it can never carry SQL or expressions;
- be checked against the datasource's schema and type system before anything is compiled.

Phase 02 shipped a placeholder (`qb.ir/v0-draft`). The owner decided that phase 04 delivers the IR as a library plus a published JSON schema. `/v1/queries/*` adopt it together with the compiler in phase 05, so the public contract changes only once.

## Decision
**Document.** A `qb.ir/v1` document names one registry resource and contains:
- `select` (row queries) or `group_by`/`aggregates`/`having` (aggregate queries);
- a recursive `where` predicate;
- `order_by`, a required `limit` (≤1000), an optional `offset` (≤10000, which requires `order_by`), and an IANA `timezone`.

The full specification is [docs/ir/README.md](../ir/README.md). The JSON schema is the `IRv1*` components of `api/openapi.yaml`.

**Closed vocabulary.**
- 17 operators, 6 aggregate functions, 6 bucket units and 7 relative-time units. Everything else is `unsupported_operator`.
- Keys that would smuggle text (`sql`, `expression`, `raw`, `function` …) get their own code, `raw_expression_rejected`.
- Tenant and identity keys get `forbidden_field`.
- Extensions are namespaced and rejected until the gateway supports one, so nothing is silently ignored.

**Relationships are explicit IDs.**
- A field may follow up to 3 registry relationship steps, and only steps that are **to-one** (forward FK, or reverse one_to_one). A field therefore has at most one value per row, and joins cannot multiply rows or inflate aggregates.
- To-many relationships are only reachable through `exists`, which is a semi-join.
- The validator never infers join paths; choosing a path belongs to graph retrieval (phase 08).

**Validation against the effective schema.**
- Every resource, column and relationship must exist in the merged registry view with hidden objects removed. Hidden and nonexistent objects produce identical issues.
- Because introspection is permission-scoped, IR cannot name anything the introspecting role cannot read. An integration test covers this with column-level grants.

**Capabilities.**
- Leaf operators and aggregates are allowed per type category, on top of the registry's derived `filter`/`sort`/aggregation capabilities. Test-pinned matrix: `LeafOperators`, `Aggregates`.
- Range comparisons are excluded for text (collation-dependent) and enums (declaration order).

**Literals are typed by their operand. There is no implicit conversion.**
- Decimals are exact strings and never go through float.
- Integers must fit in 64 bits.
- `timestamptz` literals need an explicit offset and are normalized to UTC; `timestamp` literals must have no offset.
- Dates, times, intervals, UUIDs and enum labels are parsed strictly.
- `null` is never a value: use `is_null` / `is_not_null`.

**Semantics.**
- **Nulls:** two-valued logic. Leaves are false on NULL, and `not` negates that, so `ne` excludes NULLs and `not(eq)` includes them. NULLs sort last in both directions by default.
- **Relative times:** the start of a unit in the query time zone, plus N units. Calendar units use calendar arithmetic; minutes and hours use elapsed time. `Relative.Resolve` is the reference implementation, tested across a DST change.
- **Aggregate result types:** defined by `AggregateType`.
- **Time zones:** zone data is embedded (`time/tzdata`) so results do not depend on the host. `Local` is rejected.

**Strict parsing.**
- Documents are tokenized before typing. Rejected:
  - invalid UTF-8 and trailing data;
  - **duplicate keys**, because Go's `encoding/json` keeps the last one and other parsers may not, so two components could disagree on the same document.
- Bounds: 64 KiB, JSON depth 64, 5000 values, predicate depth 10 and 200 nodes, plus the list limits.
- Every issue carries a JSON pointer, capped at 50 issues.

**Canonical form.**
- After validation, `Marshal` emits defaults explicitly (directions, null order, time zone) and canonical literals. `Check(Marshal(q))` is a fixed point; golden files and a fuzz test guard this.
- The compiler and caches (phase 05, 16) will key on this form.

**One schema, two validators.**
- The Go validator is authoritative. The OpenAPI schema describes the shape for SDKs and model tool definitions.
- A test runs the whole invalid corpus through both. Each case records whether the schema must also reject it ("structural") or must accept it ("needs the registry"), which pins the boundary between them.

## Alternatives considered
- **SQL subset plus a SQL parser:** rejected. Validating arbitrary SQL means dialect parsers, function allowlists and a permanent cat-and-mouse with injection, and it makes plans hard to edit as filters.
- **Free-form expression trees (functions, arithmetic):** rejected for v1. They enlarge the attack and validation surface; namespaced extensions are the path for vetted additions.
- **Three-valued (SQL) null logic:** rejected. "status is not shipped" silently dropping NULL rows surprises end users editing filters. Two-valued logic is explicit, and the compiler can implement it with `COALESCE`.
- **Implicit join inference** (naming a column of another table directly): rejected. Ambiguous with multiple FKs and an invitation to hallucinated joins; explicit IDs keep path choice auditable.
- **Floats for decimals in JSON:** rejected (precision loss); strings are exact.
- **A JSON Schema library in the gateway** (to validate with the published schema at runtime): rejected. It adds a dependency, and the schema cannot express name resolution, types or capabilities anyway. The schema is enforced in tests with the existing test-only kin-openapi dependency.

## Consequences
- Phase 05 compiles validated `Query` values using `FieldRef.Resolved` and `Predicate.OperandType`. It must implement the null semantics, NULLS LAST default, decimal parameters and relative-time resolution exactly as specified. `/v1/queries/*` and the SDK types move to qb.ir/v1 then (a breaking draft change, recorded in the API changelog).
- Phase 06 can use the `IRv1Query` schema as the model's structured-output contract. Model output still goes through `ir.Check`.
- Phase 10 policy runs on validated IR: field references are resolved, so policies can match resource and column IDs.
- Not expressible in v1: arithmetic, computed fields, `DISTINCT` projections, window functions, unions, keyset pagination, full-text search and JSON paths. They are future, explicitly versioned extensions.
