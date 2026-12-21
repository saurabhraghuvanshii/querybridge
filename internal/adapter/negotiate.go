package adapter

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// typeSupport returns the entry for category c, or nil.
func (c *Capabilities) typeSupport(cat schema.Category) *TypeSupport {
	for i := range c.Types {
		if c.Types[i].Category == cat {
			return &c.Types[i]
		}
	}
	return nil
}

// Negotiate compares a validated query with what an adapter supports and
// returns one CodeUnsupported issue per unsupported construct (at most
// ir.MaxIssues); none means the adapter must be able to compile it, unless
// the schema or a value rules it out.
func Negotiate(m Manifest, q *ir.Query) []ir.Issue {
	issues, _ := negotiate(m, q)
	return issues
}

// NegotiateRequest is Negotiate for a request with row filters: it also
// reports the resources whose filter m cannot apply.
func NegotiateRequest(m Manifest, req Request) []ir.Issue {
	issues, _ := unsupported(m, req)
	return issues
}

// negotiate also returns an error if q contains a field or condition that
// ir.Validate has not resolved. Names in such a query are untrusted text.
func negotiate(m Manifest, q *ir.Query) ([]ir.Issue, error) {
	n := &negotiator{kind: m.Kind, caps: &m.Capabilities, q: q}
	n.query()
	return n.issues, n.err
}

// rowFilterIssues reports the resources whose row filter the adapter cannot
// apply. The message does not describe the filter: the caller may not know
// the columns it uses.
func rowFilterIssues(m Manifest, req Request) ([]ir.Issue, error) {
	var out []ir.Issue
	for _, id := range slices.Sorted(maps.Keys(req.RowFilters)) {
		n := &negotiator{kind: m.Kind, caps: &m.Capabilities, q: req.Query}
		if m.Capabilities.RowFilters {
			n.pred(req.RowFilters[id], "", nil)
		}
		if n.err != nil {
			return nil, n.err
		}
		if !m.Capabilities.RowFilters || len(n.issues) > 0 {
			out = append(out, ir.Issue{Path: "", Code: CodeUnsupported,
				Message: m.Kind + " datasources cannot apply the policy's row conditions on " + id})
		}
	}
	return out, nil
}

type negotiator struct {
	kind   string
	caps   *Capabilities
	q      *ir.Query
	issues []ir.Issue
	err    error
}

func (n *negotiator) notValidated(path string) {
	if n.err == nil {
		n.err = &Error{Path: path, Code: CodeNotValidated, Message: "query was not validated against the schema"}
	}
}

func (n *negotiator) no(path, format string, args ...any) {
	if len(n.issues) < ir.MaxIssues {
		n.issues = append(n.issues, ir.Issue{Path: path, Code: CodeUnsupported,
			Message: n.kind + " datasources do not support " + fmt.Sprintf(format, args...)})
	}
}

func (n *negotiator) query() {
	c, q := n.caps, n.q
	if q.IsAggregate() {
		if !c.Aggregates {
			n.no("", "grouping and aggregates")
			return // everything below would repeat the same problem
		}
	} else if !c.Rows {
		n.no("", "row queries")
		return
	}
	for i := range q.Select {
		n.field(&q.Select[i].Field, at("/select", i)+"/field")
	}
	if q.Where != nil {
		n.pred(q.Where, "/where", nil)
	}
	for i := range q.GroupBy {
		g := &q.GroupBy[i]
		p := at("/group_by", i)
		ts := n.field(&g.Field, p+"/field")
		if ts == nil {
			continue
		}
		if !ts.Group {
			n.no(p+"/field", "grouping by %s fields", ts.Category)
		}
		if g.Bucket != "" && !slices.Contains(ts.Buckets, g.Bucket) {
			n.no(p+"/bucket", "grouping %s fields by %s", ts.Category, g.Bucket)
		}
	}
	for i := range q.Aggregates {
		a := &q.Aggregates[i]
		if a.Field == nil {
			continue // count of rows: part of Aggregates
		}
		p := at("/aggregates", i)
		if ts := n.field(a.Field, p+"/field"); ts != nil && !slices.Contains(ts.Aggregates, a.Fn) {
			n.no(p+"/fn", "%s of %s fields", a.Fn, ts.Category)
		}
	}
	outputs := map[string]ir.Type{}
	if cols, err := Columns(q); err == nil { // validated: cannot fail
		for _, col := range cols {
			outputs[col.Name] = col.Type
		}
	}
	if q.Having != nil {
		if c.Having {
			n.pred(q.Having, "/having", outputs)
		} else {
			n.no("/having", "conditions on aggregates")
		}
	}
	if len(q.OrderBy) > 0 && !c.OrderBy {
		n.no("/order_by", "ordering")
	} else {
		n.order(outputs)
	}
	if q.Offset > 0 && !c.Offset {
		n.no("/offset", "offset")
	}
}

func (n *negotiator) order(outputs map[string]ir.Type) {
	for i := range n.q.OrderBy {
		o := &n.q.OrderBy[i]
		p := at("/order_by", i)
		var ts *TypeSupport
		if o.Field != nil {
			ts = n.field(o.Field, p+"/field")
		} else {
			// The output itself was already checked where it is defined.
			ts = n.caps.typeSupport(outputs[o.Ref].Category)
		}
		if ts != nil && !ts.Sort {
			n.no(p, "ordering by %s fields", ts.Category)
		}
		if o.Nulls == ir.NullsFirst && !n.caps.NullsFirst {
			n.no(p+"/nulls", "empty values first")
		}
	}
}

// field checks a field's path and type and returns the support entry for
// its type, or nil if the field cannot be used (already reported) or is an
// array, for which only the IR's own rules (null checks and count) apply.
func (n *negotiator) field(f *ir.FieldRef, path string) *TypeSupport {
	if len(f.Via) > n.caps.FieldHops {
		if n.caps.FieldHops == 0 {
			n.no(path+"/via", "fields of related resources")
		} else {
			n.no(path+"/via", "more than %d relationship steps", n.caps.FieldHops)
		}
	}
	r := f.Resolved()
	if r == nil {
		n.notValidated(path)
		return nil
	}
	if r.Type.Array {
		if !n.caps.Arrays {
			n.no(path, "array fields")
		}
		return nil
	}
	ts := n.caps.typeSupport(r.Type.Category)
	if ts == nil {
		n.no(path, "%s fields", r.Type.Category)
	}
	return ts
}

// pred checks a predicate; outputs is non-nil in having.
func (n *negotiator) pred(p *ir.Predicate, path string, outputs map[string]ir.Type) {
	switch p.Op {
	case ir.OpAnd, ir.OpOr, ir.OpNot, ir.OpExists:
		if !slices.Contains(n.caps.Logic, p.Op) {
			n.no(path+"/op", "%s conditions", p.Op)
			if p.Op == ir.OpExists {
				return
			}
		}
		for i, a := range p.Args {
			n.pred(a, at(path+"/args", i), outputs)
		}
		if p.Arg != nil {
			n.pred(p.Arg, path+"/arg", outputs)
		}
		if p.Op == ir.OpExists {
			if len(p.Path) > n.caps.ExistsHops {
				n.no(path+"/path", "more than %d relationship steps", n.caps.ExistsHops)
			}
			if p.Where != nil {
				n.pred(p.Where, path+"/where", nil)
			}
		}
		return
	}

	if p.OperandType() == nil {
		n.notValidated(path)
		return
	}
	var ts *TypeSupport
	if p.Field != nil {
		ts = n.field(p.Field, path+"/field")
	} else if t, ok := outputs[p.Ref]; ok {
		if ts = n.caps.typeSupport(t.Category); ts == nil {
			n.no(path+"/ref", "conditions on %s values", t.Category)
		}
	}
	if ts == nil {
		return
	}
	if !slices.Contains(ts.Operators, p.Op) {
		n.no(path+"/op", "%s on %s fields", p.Op, ts.Category)
		return
	}
	switch p.Op {
	case ir.OpContains, ir.OpStartsWith, ir.OpEndsWith:
		if p.CaseSensitive && !n.caps.CaseSensitive {
			n.no(path+"/case_sensitive", "case-sensitive text matching")
		}
		if !p.CaseSensitive && !n.caps.CaseInsensitive {
			n.no(path+"/op", "case-insensitive text matching")
		}
	}
	if p.Value != nil && p.Value.Relative() != nil && !ts.RelativeTime {
		n.no(path+"/value", "relative times on %s fields", ts.Category)
	}
}

func at(path string, i int) string { return path + "/" + strconv.Itoa(i) }
