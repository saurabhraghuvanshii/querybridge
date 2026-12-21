# Tutorial: write an adapter

You will add a new datasource kind, `filterurl`, to the gateway. It serves a REST service that filters with query parameters:

```
/shop/orders?fields=id,status&tenant_id=eq.{1}&status=eq.{2}&limit=20
```

`{1}` and `{2}` are parameters. The application that calls the service puts the **percent-encoded** values in their place.

This adds the adapter to this repository. For one in your own, see the [authoring guide](authoring.md).

You need Go and this repository, but no database. Run all commands from the repository root. The finished code is in [`examples/adapters/filterurl`](../../examples/adapters/filterurl), and a test keeps the listing below identical to it. Read [README.md](README.md) first for the contract.

## 1. Decide what the service can really do
Write the manifest before the compiler. This service

- has one collection per request, so no joins and no aggregates;
- combines all conditions with AND, so no `or` and no `not`;
- compares integers with `eq`, `gte` and `lte`, and text and enums with `eq`;
- can filter by tenant, so `TenantScope` is true. That is only honest if the tenant column can be filtered like any other;
- leaves out rows whose field is null when it compares, as the IR requires. If your service does not, do not declare the operator.

Leave out what you are not sure about. An undeclared feature gives the caller a clear error; a wrongly declared one gives wrong data.

## 2. Write the adapter
Create `examples/adapters/filterurl/filterurl.go`:

```go
// Package filterurl is the adapter built in docs/adapters/tutorial.md. It
// compiles simple row queries to the URL of a REST service that filters
// with query parameters:
//
//	/shop/orders?fields=id,status&tenant_id=eq.{1}&status=eq.{2}&limit=20
package filterurl

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Adapter serves "filterurl" datasources.
type Adapter struct{}

// Manifest declares what the service can do. Everything else is refused
// before Compile is called.
func (Adapter) Manifest() adapter.Manifest {
	return adapter.Manifest{
		Kind: "filterurl", Version: "0.1.0",
		Interface: adapter.InterfaceVersion, IRVersion: ir.Version,
		Dialect: "filterurl", Placeholder: "{{n}}",
		Capabilities: adapter.Capabilities{
			TenantScope: true,
			Rows:        true,
			Logic:       []ir.Op{ir.OpAnd},
			Types: []adapter.TypeSupport{
				{Category: schema.CategoryInteger, Operators: []ir.Op{ir.OpEq, ir.OpGte, ir.OpLte}},
				{Category: schema.CategoryText, Operators: []ir.Op{ir.OpEq}},
				{Category: schema.CategoryEnum, Operators: []ir.Op{ir.OpEq}},
			},
		},
	}
}

// Compile implements adapter.Adapter.
func (a Adapter) Compile(ctx context.Context, req adapter.Request) (*adapter.Output, error) {
	if err := adapter.Preflight(ctx, a.Manifest(), req); err != nil {
		return nil, err
	}
	q, out := req.Query, &adapter.Output{}
	res := req.Schema.Resource(q.Resource)
	if res == nil {
		return nil, &adapter.Error{Path: "/resource", Code: adapter.CodeSchemaMismatch, Message: "not in the snapshot"}
	}

	fields := make([]string, len(q.Select))
	for i, s := range q.Select {
		if s.As != "" && s.As != s.Field.Column {
			return nil, unsupported("/select/"+strconv.Itoa(i)+"/as", "renamed fields")
		}
		fields[i] = url.QueryEscape(s.Field.Column)
	}
	query := []string{"fields=" + strings.Join(fields, ",")}

	// bind adds a value as a parameter and a condition that refers to it.
	bind := func(column, op, typ string, value any) {
		n := len(out.Params) + 1
		out.Params = append(out.Params, adapter.Param{Position: n, Type: typ, Value: value})
		query = append(query, url.QueryEscape(column)+"="+op+".{"+strconv.Itoa(n)+"}")
	}
	if t := req.Tenant; t != nil {
		if err := req.Schema.CheckTextTenant(t, res.ID, "/resource"); err != nil {
			return nil, err
		}
		bind(t.Column, "eq", "string", t.Value)
	}
	if q.Where != nil {
		if err := conditions(q.Where, "/where", bind); err != nil {
			return nil, err
		}
	}
	query = append(query, "limit="+strconv.Itoa(q.Limit))
	out.Text = "/" + url.PathEscape(res.Schema) + "/" + url.PathEscape(res.Name) + "?" + strings.Join(query, "&")
	return out, nil
}

// conditions binds every comparison in an AND tree. The manifest rules out
// all other operators.
func conditions(p *ir.Predicate, path string, bind func(column, op, typ string, value any)) error {
	for i, arg := range p.Args {
		if err := conditions(arg, path+"/args/"+strconv.Itoa(i), bind); err != nil {
			return err
		}
	}
	if p.Op == ir.OpAnd {
		return nil
	}
	if p.OperandType().Category != schema.CategoryInteger {
		bind(p.Field.Column, string(p.Op), "string", p.Value.Text())
		return nil
	}
	n, err := strconv.ParseInt(p.Value.Text(), 10, 64)
	if err != nil {
		return &adapter.Error{Path: path + "/value", Code: adapter.CodeNotValidated, Message: "not an integer"}
	}
	bind(p.Field.Column, string(p.Op), "integer", n)
	return nil
}

func unsupported(path, what string) error {
	return &adapter.Error{Path: path, Code: adapter.CodeUnsupported, Message: "filterurl datasources do not support " + what}
}
```

What to notice:

- `adapter.Preflight` comes first. After it you only have to handle what the manifest declares.
- Every value goes through `bind`. The text gets a number, never the value.
- The tenant condition comes from `req.Tenant`, not from the IR.
- `CheckTextTenant` refuses resources without a text tenant column. Without it such a table would be read across tenants.
- Renamed fields (`as`) cannot be expressed in the manifest, so `Compile` refuses them itself.
- Names are escaped for the target language, here for a URL.

## 3. Test it
Create `examples/adapters/filterurl/conformance_test.go`, or use the test file that is already there:

```go
package filterurl

import (
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
)

func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }
```

```bash
go test ./examples/adapters/filterurl -run TestConformance -v
```

The log says how much of the shared corpus the adapter supports: `supports 0 of 78 corpus queries`. That is expected here, because each of those queries sorts, renames a field or uses an operator this service lacks. The suite still checks every declared capability on its own, and that all 78 are refused.

Try breaking something. Write `p.Value.Text()` into the URL, or remove the tenant block, and run the test again.

## 4. Register it
In [`internal/adapter/builtin/builtin.go`](../../internal/adapter/builtin/builtin.go) import the package and add it to the list:

```go
	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/filterurl"
```
```go
	return adapter.NewRegistry(append([]adapter.Adapter{
		pgsql.With(discover, execute),
		mongodb.Adapter{},
		efl.Adapter{},
		filterurl.Adapter{},
	}, extra...)...)
```

That is the only change to the gateway. No migration is needed.

## 5. Try it
`ir compile` does offline what the gateway does online. Save this as `/tmp/paid.json`:

```json
{"version": "qb.ir/v1", "resource": "shop.orders", "limit": 20,
 "select": [{"field": {"column": "id"}}, {"field": {"column": "status"}}],
 "where": {"op": "eq", "field": {"column": "status"}, "value": "paid"}}
```

```bash
go run ./cmd/querybridge ir compile -adapter filterurl \
  -schema internal/adapter/conformance/testdata/shop_schema.json \
  -tenant-column tenant_id -tenant alpha_outfitters /tmp/paid.json
```

```json
"text": "/shop/orders?fields=id,status&tenant_id=eq.{1}&status=eq.{2}&limit=20",
"parameters": [
  {"position": 1, "type": "string", "value": "alpha_outfitters"},
  {"position": 2, "type": "string", "value": "paid"}
]
```
(shortened; the real output also has `valid`, `dialect` and the result `columns`)

Replace `"eq"` with `"ne"` and run it again. The command exits with status 1 and prints:

```json
{"path": "/where/op", "code": "unsupported_by_adapter",
 "message": "filterurl datasources do not support ne on enum fields"}
```

The same file with `-adapter postgresql`, `-adapter mongodb` or `-adapter efl` compiles to those languages.

## 6. Use it through the API
Rebuild and restart the gateway. `GET /v1/adapters` now lists `filterurl`. Then, as with any other kind:

1. create a datasource with `"kind": "filterurl"` and a `tenant_column`;
2. upload the schema snapshot. Its columns are the fields of the service;
3. call `generate` or `validate`. The model engine repairs answers that use unsupported parts.

## 7. Before you rely on it
- **Compare rows.** The conformance suite does not know what your service returns. Run `conformance.Cases()`, or cases of your own, against a test instance and compare with a reference, as [`test/integration/adapters_test.go`](../../test/integration/adapters_test.go) does.
- **Try the edges**: nulls, values with quotes, `%`, `&` or `$`, upper and lower case, and the largest numbers.
- **Write down** how to bind values and where results differ.
- For a language with a real grammar, look at [`internal/efl`](../../internal/efl). It parses and checks its own output before returning it.
