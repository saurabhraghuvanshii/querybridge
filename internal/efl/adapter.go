package efl

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

const (
	// Dialect names the language version in compiled queries.
	Dialect = "efl/1"
	// Version is the EFL adapter's version.
	Version = "1.1.0"
)

// Adapter serves "efl" datasources: row queries over one resource.
type Adapter struct{}

// Manifest implements adapter.Adapter.
func (Adapter) Manifest() adapter.Manifest {
	c := adapter.Capabilities{
		TenantScope: true, RowFilters: true, Rows: true, OrderBy: true, NullsFirst: true, Offset: true, CaseInsensitive: true,
		Logic: []ir.Op{ir.OpAnd, ir.OpOr, ir.OpNot},
	}
	for _, cat := range schema.AllCategories() {
		ft, ok := fieldTypes[cat]
		if !ok {
			continue
		}
		t := adapter.FullSupport(cat)
		t.Aggregates, t.Buckets, t.Group, t.Sort = []ir.Func{}, []ir.Unit{}, false, ft.sortable
		c.Types = append(c.Types, t)
	}
	return adapter.Manifest{Kind: "efl", Version: Version, Interface: adapter.InterfaceVersion,
		IRVersion: ir.Version, Dialect: Dialect, Placeholder: ":{n}", Capabilities: c}
}

// Compile implements adapter.Adapter. The statement is parsed and checked
// again before it is returned, so text that EFL would not accept is an
// error here rather than at the service.
func (a Adapter) Compile(ctx context.Context, req adapter.Request) (*adapter.Output, error) {
	if err := adapter.Preflight(ctx, a.Manifest(), req); err != nil {
		return nil, err
	}
	res := req.Schema.Resource(req.Query.Resource)
	if res == nil {
		return nil, &adapter.Error{Path: "/resource", Code: adapter.CodeSchemaMismatch,
			Message: "resource " + req.Query.Resource + " is not in the snapshot"}
	}
	c := &compiler{req: req}
	s, err := c.statement(res)
	if err != nil {
		return nil, err
	}
	out := &adapter.Output{Text: s.String(), Params: c.params}
	types := make([]ParamType, len(c.params))
	for i, p := range c.params {
		types[i] = ParamType(p.Type)
	}
	parsed, err := Parse(out.Text)
	if err != nil {
		return nil, fmt.Errorf("compiled statement does not parse: %w", err)
	}
	if err := Check(parsed, res, types); err != nil {
		return nil, fmt.Errorf("compiled statement is not valid: %w", err)
	}
	return out, nil
}

type compiler struct {
	req    adapter.Request
	params []adapter.Param
}

func (c *compiler) param(t ParamType, v any) int {
	c.params = append(c.params, adapter.Param{Position: len(c.params) + 1, Type: string(t), Value: v})
	return len(c.params)
}

func (c *compiler) statement(res *schema.Resource) (*Statement, error) {
	q := c.req.Query
	s := &Statement{Schema: res.Schema, Resource: res.Name, Limit: q.Limit, Offset: q.Offset}
	outputs := map[string]string{} // output name -> field
	for i := range q.Select {
		it := &q.Select[i]
		o := Output{Field: it.Field.Column, As: it.As}
		if o.As == "" {
			o.As = o.Field
		}
		outputs[o.As] = o.Field
		s.Show = append(s.Show, o)
	}
	var conds []Cond
	if t := c.req.Tenant; t != nil {
		if err := c.req.Schema.CheckTextTenant(t, res.ID, "/resource"); err != nil {
			return nil, err
		}
		conds = append(conds, &Test{Field: t.Column, Op: Eq, Params: []int{c.param(TypeText, t.Value)}})
	}
	if f := c.req.RowFilters[res.ID]; f != nil {
		r, err := c.cond(f, "/resource")
		if err != nil {
			return nil, err
		}
		conds = append(conds, r)
	}
	if q.Where != nil {
		w, err := c.cond(q.Where, "/where")
		if err != nil {
			return nil, err
		}
		conds = append(conds, w)
	}
	switch len(conds) {
	case 0:
	case 1:
		s.Where = conds[0]
	default:
		s.Where = &Logic{Args: conds}
	}
	for i := range q.OrderBy {
		o := &q.OrderBy[i]
		k := Key{Desc: o.Direction == ir.Desc, EmptyFirst: o.Nulls == ir.NullsFirst}
		if o.Field != nil {
			k.Field = o.Field.Column
		} else {
			k.Field = outputs[o.Ref]
		}
		s.OrderBy = append(s.OrderBy, k)
	}
	return s, nil
}

var testOps = map[ir.Op]TestOp{ir.OpEq: Eq, ir.OpNe: Ne, ir.OpLt: Lt, ir.OpLte: Lte, ir.OpGt: Gt, ir.OpGte: Gte,
	ir.OpIn: In, ir.OpNotIn: NotIn, ir.OpContains: Contains, ir.OpStartsWith: StartsWith, ir.OpEndsWith: EndsWith,
	ir.OpIsNull: IsEmpty, ir.OpIsNotNull: IsNotEmpty}

func (c *compiler) cond(p *ir.Predicate, path string) (Cond, error) {
	switch p.Op {
	case ir.OpAnd, ir.OpOr:
		l := &Logic{Or: p.Op == ir.OpOr}
		for i, a := range p.Args {
			x, err := c.cond(a, path+"/args/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			l.Args = append(l.Args, x)
		}
		if len(l.Args) == 1 {
			return l.Args[0], nil
		}
		return l, nil
	case ir.OpNot:
		x, err := c.cond(p.Arg, path+"/arg")
		if err != nil {
			return nil, err
		}
		return &Not{Arg: x}, nil
	}
	op, ok := testOps[p.Op]
	t := p.OperandType()
	if !ok || t == nil || p.Field == nil {
		return nil, &adapter.Error{Path: path, Code: adapter.CodeNotValidated, Message: "predicate was not type-checked by validation"}
	}
	test := &Test{Field: p.Field.Column, Op: op}
	bind := func(v *ir.Value, path string) error {
		n, err := c.value(v, *t, path)
		test.Params = append(test.Params, n)
		return err
	}
	switch op {
	case IsEmpty, IsNotEmpty:
	case In, NotIn:
		for i := range p.Values {
			if err := bind(&p.Values[i], path+"/values/"+strconv.Itoa(i)); err != nil {
				return nil, err
			}
		}
	default:
		if err := bind(p.Value, path+"/value"); err != nil {
			return nil, err
		}
	}
	return test, nil
}

// value binds a literal. Validation put its text in canonical form, which
// is also what EFL expects.
func (c *compiler) value(v *ir.Value, t ir.Type, path string) (int, error) {
	bad := &adapter.Error{Path: path, Code: adapter.CodeNotValidated, Message: "value does not match its operand type"}
	ft, ok := fieldTypes[t.Category]
	if v == nil || !ok {
		return 0, bad
	}
	if r := v.Relative(); r != nil {
		at, err := adapter.ResolveTime(r, c.req.Query, c.req.Now)
		switch {
		case err != nil:
			return 0, err
		case ft.param == TypeDate:
			return c.param(TypeDate, at.Format(time.DateOnly)), nil
		case ft.param == TypeDatetime:
			return c.param(TypeDatetime, at.UTC().Format(time.RFC3339Nano)), nil
		}
		return 0, bad
	}
	switch {
	case ft.param == TypeInteger && v.Kind() == "number":
		n, err := strconv.ParseInt(v.Text(), 10, 64)
		if err != nil {
			return 0, bad
		}
		return c.param(TypeInteger, n), nil
	case ft.param == TypeFloat && v.Kind() == "number":
		f, err := strconv.ParseFloat(v.Text(), 64)
		if err != nil {
			return 0, bad
		}
		return c.param(TypeFloat, f), nil
	case ft.param == TypeBoolean && v.Kind() == "boolean":
		return c.param(TypeBoolean, v.Bool()), nil
	case v.Kind() == "string" && ft.param != TypeInteger && ft.param != TypeFloat && ft.param != TypeBoolean:
		return c.param(ft.param, v.Text()), nil
	}
	return 0, bad
}
