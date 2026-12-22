# Extension paths

How GraphQL, Elasticsearch, REST/OpenAPI, PromQL and Kubernetes would fit the [adapter contract](README.md). Kubernetes has a [prototype](#kubernetes), and the [tutorial](tutorial.md) is a small REST adapter; **the others are not implemented.** Each section says what maps well, what must be refused, and what the contract does not cover yet. Statements about the target systems come from their public documentation and have not been tested against them here.

The same questions decide every case:

1. **What is a resource and what is a column?** An adapter needs a `qb.schema/v1` snapshot. If the system has its own schema, a converter or a `SchemaDiscoverer` can produce it.
2. **How is the tenant enforced on everything that is read?** If there is no reliable way, `TenantScope` stays false.
3. **How are values kept out of the text?** Placeholders are always possible, but someone has to bind them safely.
4. **Does a comparison with a missing value behave like the IR's?** If not, guard it or do not declare the operator.
5. **Can the system signal an incomplete answer?** Partial results must be an error in the host, not a smaller result.

| Target | Rows | Aggregates | Joins | Tenant scope | Main obstacle |
|---|---|---|---|---|---|
| REST / OpenAPI | yes | rarely | no | if there is a filter for it | every API filters differently |
| GraphQL | yes | rarely | forward, if the API nests | if the root field has an argument for it | filters are not standardized |
| Elasticsearch | yes | some | no | yes (`term` filter) | analysed text, approximate counts |
| PromQL | no | time series only | no | label matcher | data model is not rows |
| Kubernetes | yes, few filters | no | no | namespace, if it equals the tenant | almost no server-side filtering |

## REST / OpenAPI
Start from the [tutorial](tutorial.md), which is a small REST adapter.
- **Schema:** a collection path is a resource; its response properties are columns. An OpenAPI document gives both, but not which parameters filter, or how. That mapping has to be written by hand per API, as data the adapter is constructed with.
- **Supported:** usually `eq`, sometimes ranges and `in`, combined with AND only.
- **Refuse:** `or`, `not`, joins, and any operator whose null behaviour is unknown.
- **Parameters:** placeholders in the query string. The host percent-encodes values.
- **Watch for:** page sizes below the requested `limit`, and unknown filter parameters that many services ignore silently. That would return unfiltered data, so test each filter against the real service.

## GraphQL
- **Schema:** introspection gives object types and scalar fields. A root list field is a resource.
- **Supported:** `select` maps to the selection set, `as` to an alias. Forward steps to one object map to nested fields, but the result is nested too, while the IR promises flat columns. Refuse `via` until the contract can describe result shapes.
- **Filters:** only what the API offers as arguments. There is no standard; a per-API mapping is needed, as for REST.
- **Parameters:** GraphQL variables, for example placeholder `$p{n}`, declared with their types. Never build literals.
- **Watch for:** queries only, never mutations or subscriptions; partial `data` together with `errors` must count as a failure.

## Elasticsearch
- **Schema:** an index or data stream is a resource; the mapping gives the fields.
- **Supported:** `eq`, `in` and ranges on `keyword`, numeric, date and boolean fields as `term`, `terms` and `range` in filter context; `and`, `or`, `not` as `bool`; `is_null` as a missing `exists`. A negated clause also matches documents without the field, so `ne` and `not_in` need an additional `exists`, just as in the MongoDB adapter.
- **Refuse:** joins; `contains` on analysed `text` fields, because it matches words, not substrings; `count_distinct`, because the `cardinality` aggregation is approximate; offsets beyond the index's result window.
- **Aggregates:** `terms` buckets are cut to a size and can be approximate across shards. Use `composite` for exact groups. `having` and sorting by a metric need separate care.
- **Parameters:** as for MongoDB, the text is JSON and the values are bound into it as JSON strings or numbers, never by pasting text.
- **Watch for:** nested objects lose the relation between their fields unless they are mapped as `nested`; timed-out searches return partial results.

## PromQL
- **Schema:** a metric is a resource, its labels are text columns, and there is one float value and one time.
- **Mismatch:** PromQL evaluates over time windows and steps. Counters need `rate` or `increase`, which the IR has no word for, and there is no way to read plain rows. `sum by (label)` of a gauge at one instant fits the IR; most useful questions do not.
- **Path:** first extend the IR with a namespaced, versioned extension for windows and rates. Then write an adapter for that. Do not translate `sum` over a counter: the result would be a number without meaning.
- **Labels:** `=`, `!=`, `=~` match missing labels as empty strings, so null and `""` cannot be told apart.
- **Tenant:** a label matcher on **every** selector, or a multi-tenant backend selected by the host.

## Kubernetes
**Prototype:** [`examples/adapters/kubernetes`](../../examples/adapters/kubernetes/adapter.go), tested with the conformance suite and against a [stand-in](../../examples/adapters/kubernetes/standin/standin.go) for the API server, never against a cluster. It is not part of the standalone gateway. `make demo-domains` shows it ([guide](../mcp.md#demo-three-domains)).

| | Supported | Refused |
|---|---|---|
| Columns | text and enum; integer, boolean and time can only be selected | other types, arrays, columns without a mapping |
| Labels | `eq`, `ne`, `in`, `not_in`, `is_null`, `is_not_null` | substring search |
| Fields | `eq` and `ne`, if the API server supports a selector for the field | the other operators; `ne` on a field that can be missing, and comparisons with `""` |
| Combining | `and` | `or`, `not`, `exists`, joins |
| Shape | rows with a limit | aggregates, sorting, offset |
| Scope | the namespace; a tenant's `_` becomes `-` | resources whose tenant column is not the namespace, Secrets, policies with row conditions |

`Bind` fills in the parameters. It refuses label values that Kubernetes does not allow instead of changing them, so a value cannot add a requirement. A host must treat `metadata.continue` as "there is more" and give its service account only `list` on the mapped resources.

- **Schema:** a resource type is a resource; selected paths such as `metadata.name` and `status.phase` become columns.
- **Supported:** a list request with a label selector (`=`, `!=`, `in`, `notin`, exists) and a few field selectors. `!=` and `notin` also match objects without the label, which is not the IR's `ne`; combine them with an existence check.
- **Refuse:** nearly everything else: ranges, `or`, sorting, aggregates, substring search. Filtering in the host after listing is possible but belongs to query execution, with its own limits.
- **Tenant:** the namespace, only if one namespace is exactly one tenant. Cluster-scoped resources must be refused.
- **Watch for:** read verbs only (`get`, `list`); never expose Secrets as a resource. The host's service account limits what can be read, not the adapter.

## What the contract would need
| Need | For | How it can be added |
|---|---|---|
| Executing a query and paging | all of them | `adapter.Executor` (phase 11) runs queries; there is no paging |
| Description of nested results | GraphQL, Elasticsearch | optional interface or a new manifest field in `v2` |
| Extensions of the IR | PromQL | namespaced extensions, validated by the adapter that declares them; the IR refuses all extensions today |
| Per-datasource settings, such as a filter mapping | REST, GraphQL | today only one per gateway, through the adapter's constructor |
