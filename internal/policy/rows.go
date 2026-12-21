package policy

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Attributes a row condition can refer to with {"principal": ...}. Both are
// server-derived; nothing from the query or the request body can be used.
const (
	attrSubject = "subject"
	attrTenant  = "tenant"
)

var errAttribute = errors.New(`"principal" must be "subject" or "tenant"`)

// substitute returns rows with every {"principal": ...} value replaced.
// value receives the attribute and the column it is compared with. Only
// the places where IR has literals are looked at.
func substitute(rows any, value func(attr, column string) any) (any, error) {
	m, ok := rows.(map[string]any)
	if !ok {
		return rows, nil // the IR parser reports it
	}
	column := ""
	if f, ok := m["field"].(map[string]any); ok {
		column, _ = f["column"].(string)
	}
	literal := func(v any) (any, error) {
		o, ok := v.(map[string]any)
		if !ok {
			return v, nil
		}
		attr, has := o["principal"]
		if !has {
			return v, nil
		}
		s, _ := attr.(string)
		if len(o) != 1 || s != attrSubject && s != attrTenant {
			return nil, errAttribute
		}
		return value(s, column), nil
	}
	list := func(v any, f func(any) (any, error)) (any, error) {
		items, ok := v.([]any)
		if !ok {
			return v, nil
		}
		out := make([]any, len(items))
		for i, it := range items {
			var err error
			if out[i], err = f(it); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	nested := func(v any) (any, error) { return substitute(v, value) }
	out := make(map[string]any, len(m))
	for k, v := range m {
		var err error
		switch k {
		case "value":
			v, err = literal(v)
		case "values":
			v, err = list(v, literal)
		case "args":
			v, err = list(v, nested)
		case "arg":
			v, err = nested(v)
		}
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

// document wraps rows into the smallest IR document that has it as its
// where, so that row conditions are parsed and typed by the same code as
// queries.
func document(resource, column string, rows any) ([]byte, error) {
	return json.Marshal(map[string]any{"version": ir.Version, "resource": resource, "limit": 1,
		"select": []any{map[string]any{"field": map[string]any{"column": column}}}, "where": rows})
}

// checkRows checks the structure of a row condition; columns and types need
// a schema and are checked by compileRows.
func checkRows(p *problems, path, resource string, rows any) {
	filled, err := substitute(rows, func(string, string) any { return "x" })
	if err != nil {
		p.add(path, "%s", err.Error())
		return
	}
	raw, err := document(resource, "x", filled)
	if err != nil {
		p.add(path, "is not valid")
		return
	}
	q, issues := ir.Parse(raw)
	for _, is := range issues {
		p.add(path+strings.TrimPrefix(is.Path, "/where"), "%s", is.Message)
	}
	if len(issues) > 0 || q == nil || q.Where == nil {
		return
	}
	n := 0
	if msg := ownColumnsOnly(q.Where, &n); msg != "" {
		p.add(path, "%s", msg)
	}
	if n > MaxRowsConditions {
		p.add(path, "at most %d conditions", MaxRowsConditions)
	}
}

// ownColumnsOnly rejects predicates that depend on anything but one row and
// the principal. It counts leaf conditions in n.
func ownColumnsOnly(p *ir.Predicate, n *int) string {
	switch {
	case p.Op == ir.OpExists || p.Field != nil && len(p.Field.Via) > 0:
		return "can only use columns of the resource itself, not related resources"
	case p.Ref != "":
		return "must use field, not ref"
	case p.Value != nil && p.Value.Relative() != nil:
		// They follow the query's time zone, which its author chooses.
		return "cannot use relative times"
	}
	children := p.Args
	if p.Arg != nil {
		children = append(children, p.Arg)
	}
	if len(children) == 0 {
		*n++
	}
	for _, c := range children {
		if msg := ownColumnsOnly(c, n); msg != "" {
			return msg
		}
	}
	return ""
}

var integerSubject = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})$`)

// compileRows types rows against the resource. attr supplies the values of
// principal attributes. The returned issues explain why the condition cannot
// be applied; the grant must then not be used.
func compileRows(cat *ir.Catalog, r *schema.EffectiveResource, rows any, attr func(name string, c *schema.EffectiveColumn) string) (*ir.Predicate, []ir.Issue) {
	columns := map[string]*schema.EffectiveColumn{}
	for i := range r.Columns {
		columns[r.Columns[i].Name] = &r.Columns[i]
	}
	filled, err := substitute(rows, func(name, column string) any {
		c := columns[column]
		v := attr(name, c)
		if c != nil && c.Category == schema.CategoryInteger && integerSubject.MatchString(v) {
			return json.Number(v)
		}
		return v
	})
	if err != nil {
		return nil, []ir.Issue{{Message: err.Error()}}
	}
	if len(r.Columns) == 0 {
		return nil, []ir.Issue{{Message: "the resource has no columns"}}
	}
	raw, err := document(r.ID, r.Columns[0].Name, filled)
	if err != nil {
		return nil, []ir.Issue{{Message: "is not valid"}}
	}
	q, res := ir.Check(raw, cat)
	if !res.Valid {
		return nil, res.Issues
	}
	n := 0
	if msg := ownColumnsOnly(q.Where, &n); msg != "" {
		return nil, []ir.Issue{{Message: msg}}
	}
	return q.Where, nil
}
