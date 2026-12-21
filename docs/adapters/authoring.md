# Writing an adapter in your own repository

For adapters that live outside QueryBridge. The rules of the contract are in [README.md](README.md); read that first. If you work in this repository instead, use the [tutorial](tutorial.md).

You need two packages:

| Package | For |
|---|---|
| [`pkg/adapter`](../../pkg/adapter) | the contract, the query types and the schema types that `Compile` uses |
| [`pkg/adapter/conformance`](../../pkg/adapter/conformance) | the test suite and two synthetic schemas |

Everything under `internal/` is closed to other modules. The types in `pkg/adapter` are aliases of the internal ones, so the gateway treats your adapter like its own. `go doc` on `pkg/adapter` shows only the alias. For the fields, run `go doc github.com/saurabhraghuvanshii/querybridge/internal/ir Query` in your module (reading is allowed, importing is not), or see [`surface.txt`](../../pkg/adapter/testdata/surface.txt).

A complete example is [`examples/external-adapter`](../../examples/external-adapter): its own module, for an HTTP service with a JSON filter language.

## 1. Create the module
```bash
mkdir my-adapter && cd my-adapter
go mod init example.com/my-adapter
go mod edit -replace github.com/saurabhraghuvanshii/querybridge=/path/to/querybridge
go mod edit -require github.com/saurabhraghuvanshii/querybridge@v0.0.0
```
There is no release yet, hence the `replace`. After writing the first file run `go mod tidy`. It also brings in the PostgreSQL driver, which the schema package uses; your adapter does not call it.

## 2. Write down what the target can do
Answer these before you write code:
- What is a resource, and what is a column? A gateway cannot read the schema of an external kind itself. You upload it as a [`qb.schema/v1` snapshot](../api/README.md#4-registering-a-schema).
- Can **every** resource be filtered by tenant? If not, leave `TenantScope` false.
- What does a comparison with a missing value do? The IR says it is false, and `not` makes it true. See [null semantics](../ir/README.md#null-semantics).
- How are values passed next to the text? If the target has no such way, define placeholders and a function that fills them in safely.

Then write the manifest. **List the operators you have tested.** Do not copy `FullSupport(category).Operators` unchanged: if a later version adds an operator, your adapter would claim it. The example keeps its own list and takes the part that `FullSupport` allows.

## 3. Write Compile
```go
func (a Adapter) Compile(ctx context.Context, req adapter.Request) (*adapter.Output, error) {
	if err := adapter.Preflight(ctx, a.Manifest(), req); err != nil {
		return nil, err
	}
	...
```
1. `Preflight` first. Afterwards you only have to handle what the manifest declares.
2. Look up the resource with `req.Schema.Resource`.
3. Add the tenant condition, after `CheckTextTenant` (or `CheckTenant` if the target converts types).
4. Add `req.RowFilters[resource]`, then the query's own `Where`. Join the three with AND at the top, so that no OR can get around the first two.
5. Send every value through one function that appends to `Params`. Names go through the target's quoting, for JSON that is `encoding/json`.
6. For relative times use `adapter.ResolveTime`.

With joins, steps 3 and 4 apply to each resource on the way, and `Hop.Unique` must be true for a step to one row; otherwise return `adapter.UnsafeJoin`.

## 4. Test it
```go
func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }
```
The suite proves that the adapter refuses what it does not declare, never writes a value into the text, and does not drop tenant or row conditions. **It cannot tell whether the text means the right thing.** An adapter that turns every AND into an OR passes it.

So also run queries and compare rows. `conformance.Load` gives you a schema and parses IR for it:

```go
f := conformance.Load(t, "lab")
req := adapter.Request{Query: f.Parse(t, ir), Schema: f.Schema, Now: conformance.Now,
	Tenant: &adapter.TenantScope{Column: "tenant_id", Value: "alpha"}}
```
Test at least: null with `ne`, `not` and sorting; an OR next to the tenant and next to a row condition; values that look like your syntax; decimals; times around midnight. The example does this in `TestRows` with a stand-in service. Use the real one if you can: a stand-in written by the adapter's author repeats the author's misunderstandings.

## 5. Add it to a gateway
Adapters are compiled in. There is no plugin loading, by design: an adapter runs with all rights of the gateway. The gateway's registry accepts extra adapters and refuses to start if

- the contract or IR version differs,
- the manifest is invalid,
- the kind is already taken, also by a built-in one.

A host that embeds the gateway passes its adapters when it builds it. A program with only this is a complete gateway with your adapter:
```go
gw, err := querybridge.New(ctx, querybridge.Options{Adapters: []adapter.Adapter{youradapter.Adapter{}}})
if err != nil { ... }
defer gw.Close()
http.ListenAndServe("127.0.0.1:8080", gw.Handler())
```
`querybridge` is `pkg/querybridge`. Settings and API keys are the same as for the [standalone gateway](../development.md#gateway-configuration).

Afterwards the kind appears in `GET /v1/adapters`, and datasources can be created with it.

## 6. Tell your users
- How to bind the parameters. The SDK knows only the built-in dialects.
- What is refused, and why.
- What differs from other targets, such as text order.
- Your `Version`, which you raise whenever the output changes. Hosts may have stored compiled queries.

## Staying compatible
What may change in the contract, and how you notice, is in [compatibility.md](../compatibility.md#adapter-contract). In short: use field names in struct literals, do not switch over operators without a default that refuses, and run the suite after every update.

## Limits today
- No gateway-side discovery for external adapters. The interface exists internally but needs the gateway's credential handling.
- No execution and no vocabulary lookup in the contract.
- The shared query corpus is used by `Run` but not exported as a list.
- One configuration per gateway, through the adapter's constructor, not per datasource.
