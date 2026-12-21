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
