// Package searchapi is an example of a QueryBridge adapter that lives in its
// own Go module. It compiles queries for a fictional HTTP service with a JSON
// filter language, much like those of many REST and GraphQL services:
//
//	POST /search
//	{"query": {"collection": "shop.orders", "fields": [...], "filter": {...},
//	           "sort": [...], "limit": 20},
//	 "params": [{"type": "string", "value": "paid"}]}
//
// The query part is Output.Text. It never contains a value: where one is
// needed it says {"param": 1}. The host sends Output.Params next to it.
package searchapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

// Adapter serves datasources of kind "searchapi".
type Adapter struct{}

// paramTypes are the column categories the service has, with its names for
// them. Decimals, dates and times travel as text.
var paramTypes = map[adapter.Category]string{
	adapter.CategoryInteger:     "integer",
	adapter.CategoryDecimal:     "decimal",
	adapter.CategoryText:        "string",
	adapter.CategoryEnum:        "string",
	adapter.CategoryBoolean:     "boolean",
	adapter.CategoryDate:        "date",
	adapter.CategoryTimestampTZ: "datetime",
}

// operators are the comparisons the service has. It has no prefix or suffix
// match, so starts_with and ends_with are left out and will be refused.
var operators = []adapter.Op{adapter.OpEq, adapter.OpNe, adapter.OpLt, adapter.OpLte, adapter.OpGt, adapter.OpGte,
	adapter.OpIn, adapter.OpNotIn, adapter.OpContains, adapter.OpIsNull, adapter.OpIsNotNull}

// Manifest declares what the service can do with exactly the IR's meaning.
func (Adapter) Manifest() adapter.Manifest {
	c := adapter.Capabilities{
		TenantScope: true, RowFilters: true,
		Rows: true, OrderBy: true, NullsFirst: true, Offset: true, CaseInsensitive: true,
		Logic: []adapter.Op{adapter.OpAnd, adapter.OpOr, adapter.OpNot},
	}
	for _, cat := range []adapter.Category{adapter.CategoryInteger, adapter.CategoryDecimal, adapter.CategoryText,
		adapter.CategoryEnum, adapter.CategoryBoolean, adapter.CategoryDate, adapter.CategoryTimestampTZ} {
		full := adapter.FullSupport(cat)
		t := adapter.TypeSupport{Category: cat, Sort: full.Sort, RelativeTime: full.RelativeTime}
		for _, op := range full.Operators {
			if slices.Contains(operators, op) {
				t.Operators = append(t.Operators, op)
			}
		}
		c.Types = append(c.Types, t)
	}
	return adapter.Manifest{
		Kind: "searchapi", Version: "1.0.0",
		Interface: adapter.InterfaceVersion, IRVersion: adapter.IRVersion,
		Dialect: "searchapi/1", Placeholder: `{"param":{n}}`, Capabilities: c,
	}
}

// The query document.
type (
	document struct {
		Collection string     `json:"collection"`
		Fields     []field    `json:"fields"`
		Filter     *condition `json:"filter,omitempty"`
		Sort       []sortKey  `json:"sort,omitempty"`
		Limit      int        `json:"limit"`
		Offset     int        `json:"offset,omitempty"`
	}
	field struct {
		Name string `json:"name"`
		As   string `json:"as"`
	}
	sortKey struct {
		Field   string `json:"field"`
		Order   string `json:"order"`   // asc or desc
		Missing string `json:"missing"` // first or last
	}
	// condition is one of all, any, not, or a comparison.
	condition struct {
		All    []*condition `json:"all,omitempty"`
		Any    []*condition `json:"any,omitempty"`
		Not    *condition   `json:"not,omitempty"`
		Field  string       `json:"field,omitempty"`
		Op     string       `json:"op,omitempty"`
		Value  *paramRef    `json:"value,omitempty"`
		Values []paramRef   `json:"values,omitempty"`
	}
	paramRef struct {
		Param int `json:"param"`
	}
)

// Compile implements adapter.Adapter.
func (a Adapter) Compile(ctx context.Context, req adapter.Request) (*adapter.Output, error) {
	if err := adapter.Preflight(ctx, a.Manifest(), req); err != nil {
		return nil, err
	}
	q := req.Query
	res := req.Schema.Resource(q.Resource)
	if res == nil {
		return nil, &adapter.Error{Path: "/resource", Code: adapter.CodeSchemaMismatch, Message: "not in the schema"}
	}
	c := &compiler{req: req}
	doc := document{Collection: res.ID, Limit: q.Limit, Offset: q.Offset}

	outputs := map[string]string{} // output name to column
	for _, s := range q.Select {
		as := s.As
		if as == "" {
			as = s.Field.Column
		}
		outputs[as] = s.Field.Column
		doc.Fields = append(doc.Fields, field{Name: s.Field.Column, As: as})
	}

	// The tenant and the policy's row conditions come first and are joined to
	// the user's filter with "all", so that no "any" can get around them.
	var all []*condition
	if t := req.Tenant; t != nil {
		if err := req.Schema.CheckTextTenant(t, res.ID, "/resource"); err != nil {
			return nil, err
		}
		all = append(all, &condition{Field: t.Column, Op: "eq", Value: c.bind("string", t.Value)})
	}
	for _, p := range []struct {
		pred *adapter.Predicate
		path string
	}{{req.RowFilters[res.ID], "/resource"}, {q.Where, "/where"}} {
		if p.pred == nil {
			continue
		}
		cond, err := c.condition(p.pred, p.path)
		if err != nil {
			return nil, err
		}
		all = append(all, cond)
	}
	if len(all) > 0 {
		doc.Filter = &condition{All: all}
	}

	for _, o := range q.OrderBy {
		column := outputs[o.Ref]
		if o.Field != nil {
			column = o.Field.Column
		}
		doc.Sort = append(doc.Sort, sortKey{Field: column, Order: string(o.Direction), Missing: string(o.Nulls)})
	}

	// encoding/json quotes every name, so a name cannot change the structure.
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return &adapter.Output{Text: string(bytes.TrimSpace(text.Bytes())), Params: c.params}, nil
}

type compiler struct {
	req    adapter.Request
	params []adapter.Param
}

// bind is the only way a value enters the output.
func (c *compiler) bind(typ string, value any) *paramRef {
	n := len(c.params) + 1
	c.params = append(c.params, adapter.Param{Position: n, Type: typ, Value: value})
	return &paramRef{Param: n}
}

func (c *compiler) condition(p *adapter.Predicate, path string) (*condition, error) {
	switch p.Op {
	case adapter.OpAnd, adapter.OpOr:
		var args []*condition
		for i, arg := range p.Args {
			x, err := c.condition(arg, path+"/args/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			args = append(args, x)
		}
		if p.Op == adapter.OpAnd {
			return &condition{All: args}, nil
		}
		return &condition{Any: args}, nil
	case adapter.OpNot:
		x, err := c.condition(p.Arg, path+"/arg")
		if err != nil {
			return nil, err
		}
		return &condition{Not: x}, nil
	}

	// The service uses the IR's operator names.
	out := &condition{Field: p.Field.Column, Op: string(p.Op)}
	category := p.OperandType().Category
	if p.Value != nil {
		ref, err := c.value(p.Value, category, path+"/value")
		if err != nil {
			return nil, err
		}
		out.Value = ref
	}
	for i := range p.Values {
		ref, err := c.value(&p.Values[i], category, path+"/values/"+strconv.Itoa(i))
		if err != nil {
			return nil, err
		}
		out.Values = append(out.Values, *ref)
	}
	return out, nil
}

// value binds a literal. Validation has checked it against the column's type
// and put its text in canonical form.
func (c *compiler) value(v *adapter.Value, category adapter.Category, path string) (*paramRef, error) {
	typ := paramTypes[category]
	if r := v.Relative(); r != nil {
		at, err := adapter.ResolveTime(r, c.req.Query, c.req.Now)
		if err != nil {
			return nil, err
		}
		if category == adapter.CategoryDate {
			return c.bind(typ, at.Format(time.DateOnly)), nil
		}
		return c.bind(typ, at.UTC().Format(time.RFC3339Nano)), nil
	}
	switch typ {
	case "integer":
		n, err := strconv.ParseInt(v.Text(), 10, 64)
		if err != nil {
			return nil, &adapter.Error{Path: path, Code: adapter.CodeNotValidated, Message: "not an integer"}
		}
		return c.bind(typ, n), nil
	case "boolean":
		return c.bind(typ, v.Bool()), nil
	case "":
		return nil, &adapter.Error{Path: path, Code: adapter.CodeNotValidated, Message: fmt.Sprintf("unexpected %s value", category)}
	}
	return c.bind(typ, v.Text()), nil
}
