# Adapters

An adapter turns validated `qb.ir/v1` into one query language. The gateway ships with three:

| Datasource kind | Dialect | Placeholders | Schema from | Guide |
|---|---|---|---|---|
| `postgresql` | `postgresql` | `$1` | discovery, CLI or upload | [ADR 0013](../adr/0013-deterministic-postgresql-compiler.md) |
| `mongodb` | `mongodb` | `$$p1` | snapshot upload | [mongodb.md](mongodb.md) |
| `efl` | `efl/1` | `:1` | snapshot upload | [efl.md](efl.md) |

`GET /v1/adapters` and `querybridge adapters` print what each one supports. To write your own, follow the [tutorial](tutorial.md) in this repository, or the [authoring guide](authoring.md) for one in your own. A prototype for [Kubernetes](extension-paths.md#kubernetes) is in `examples/`. For GraphQL, Elasticsearch, REST and PromQL see [extension-paths.md](extension-paths.md). The reasons for this design are in [ADR 0017](../adr/0017-adapter-platform.md).

**Adapters are trusted code.** They are Go packages compiled into the gateway by whoever builds it. There is no plugin loading and no upload. The checks below catch mistakes, not malice: a hostile adapter runs with all of the gateway's rights.

## What happens to a query
1. `ir.Check` parses the IR and validates it against the effective schema, whatever the kind.
2. `Registry.Compile` compares the query with the adapter's manifest. Everything the manifest does not cover is reported at once, as `unsupported_by_adapter` issues with a JSON pointer into the IR. The adapter does not run.
3. The adapter compiles.
4. The registry checks the output: parameters are numbered 1..n, each one is used in the text, and the tenant is bound when the datasource has a tenant column. A violation is an internal error, and no query is returned.

Unsupported parts are never dropped or approximated. With the model engine the issues are sent back for repair. If the question still needs something the adapter lacks, the answer is 422 `question_unsupported`.

## The contract (`qb.adapter/v1`)
The Go definitions, with full comments, are in [`internal/adapter/adapter.go`](../../internal/adapter/adapter.go).

```go
type Adapter interface {
	Manifest() Manifest
	Compile(ctx context.Context, req Request) (*Output, error)
}
```

- **Manifest**: kind, adapter version, contract version, IR version, dialect, placeholder template and capabilities. It never changes while the gateway runs.
- **Request**: the validated query, the schema with every column (hidden ones too, since the tenant column may be hidden), the time for relative values, the tenant scope, and the row conditions of the access policy.
- **Output**: text and parameters. The registry adds the output columns, so they are the same for every adapter.

An adapter must:
- start `Compile` with `adapter.Preflight`, which checks the context, the request and the manifest;
- put every value from the query and the tenant into `Params`, never into `Text`. `limit` and `offset` are numbers and may be written;
- restrict **every** resource it reads to the tenant, including joined ones, or leave `TenantScope` false;
- apply `RowFilters[resource]` to every use of that resource in the same way, or leave `RowFilters` false. A joined row that fails the condition must look like a missing one;
- take names from the schema, and quote or refuse those its language would interpret;
- implement the exact IR semantics of whatever it declares, above all [null handling](../ir/README.md#null-semantics). If the target cannot, do not declare it;
- be deterministic, safe for concurrent use and free of side effects.

Return `*adapter.Error` for problems. `unsupported_by_adapter`, `unsafe_join` and `tenant_scope_unavailable` reach the caller as issues. Other codes mean a bug and become a 500.

`SchemaDiscoverer` is an optional second interface for adapters that can read a schema themselves. Without it, `POST .../schema/discover` returns 409 `introspection_not_configured` and the schema is uploaded as a [`qb.schema/v1` snapshot](../api/README.md#4-registering-a-schema).

## Capabilities
| Field | Meaning |
|---|---|
| `tenant_scope` | can restrict to one tenant; otherwise a datasource with `tenant_column` is refused |
| `row_filters` | can apply row conditions of [access policies](../policy/README.md); otherwise queries they affect are refused |
| `rows`, `aggregates`, `having` | query shapes |
| `order_by`, `nulls_first`, `offset` | sorting and paging |
| `case_insensitive`, `case_sensitive` | text matching modes; the IR default is case-insensitive |
| `logic` | `and`, `or`, `not`, `exists` |
| `field_hops`, `exists_hops` | relationship steps, 0 to 3 |
| `arrays` | array columns |
| `types[]` | per type category: operators, aggregates, `group`, `sort`, time `buckets`, `relative_time`. A category that is not listed cannot be used at all, not even selected |

A capability is all or nothing. An adapter may still refuse a single query with `unsupported_by_adapter` for a reason the manifest cannot express, for example a decimal with too many digits.

## Binding parameters
The host application runs the query, so it also binds the values. Each language has its own rule:

| Dialect | How to bind |
|---|---|
| `postgresql` | pass `parameters` to the driver in order |
| `mongodb` | `mongoCommand(query)` from the SDK, or `mongodb.Bind` in Go. Do **not** fill in `let` by hand: its values are expressions, and `"$email"` would read a field ([details](mongodb.md#binding)) |
| `efl/1` | send the values next to the text; `:n` is the n-th |

## Conformance suite
```go
func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }
```
It needs no database. It checks that the adapter
- compiles or refuses each of the 78 corpus queries exactly as its manifest says;
- handles each declared capability, probed one by one, and refuses each undeclared one;
- never shows a value from the query or the tenant in the text;
- applies row conditions of access policies wherever a table is read;
- binds the tenant, and refuses resources without the tenant column;
- refuses queries that were not validated, honours cancellation, and gives the same output every time, also concurrently.

It **cannot** show that a query returns the right rows. For that, run `conformance.Cases()` against the real system and compare with a reference. [`test/integration/adapters_test.go`](../../test/integration/adapters_test.go) does so for the three adapters: MongoDB runs the pipelines, a small interpreter evaluates the EFL, and both are compared with PostgreSQL.

## Versions and lifecycle
- The registry refuses to start with an adapter built for another contract or IR version, with an invalid manifest, or with a kind that is already taken.
- A new optional ability becomes a new interface next to `Adapter`, as `SchemaDiscoverer` is. Existing adapters are not affected. Changing `Adapter` or the meaning of a manifest field needs `qb.adapter/v2`.
- Raise the adapter's own `Version` when its output changes. Hosts may store compiled queries.
- Changing a dialect in a way that breaks its readers needs a new dialect name, such as `efl/2`.
- Removing an adapter leaves its datasources registered. Generate and validate then return 503 `service_unavailable` for them.
- **Running queries** is the optional interface `adapter.Executor`. Only PostgreSQL implements it. An executor must only read, stop the query when the context ends, limit time, rows and memory, and hide database messages; `internal/pgexec` is the example. Without it `execute` returns 403 `execution_disabled` and the host runs the query.
- **Not part of the contract yet:** resolving vocabulary.

## Same query, different systems
Adapters agree on the IR's semantics, not on everything their systems do. Remaining differences are listed per adapter. The most common one is text order, which follows each system's collation.
