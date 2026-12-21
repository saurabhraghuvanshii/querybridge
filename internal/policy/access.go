package policy

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Issue codes of Authorize. A column or resource that is not granted at all
// is reported by IR validation as unknown, like one that does not exist.
const (
	// CodeDenied: each part is granted, but not all of them together.
	CodeDenied = "policy_denied"
	// CodeLimit: the query exceeds a limit of the policy.
	CodeLimit = "policy_limit_exceeded"
	// CodeFilterRequired: the resource may only be read with a condition on
	// one of certain columns.
	CodeFilterRequired = "filter_required"
)

// IsIssueCode reports whether code comes from Authorize.
func IsIssueCode(code string) bool {
	return code == CodeDenied || code == CodeLimit || code == CodeFilterRequired
}

// Access is what one principal may do on one datasource.
type Access struct {
	limits        Limits
	tenantColumn  string
	eff           *schema.Effective // unrestricted
	relationships map[string]*schema.EffectiveRelationship
	grants        map[string][]grant
	reads         map[string]map[string]bool // resource -> union of columns
}

type grant struct {
	columns map[string]bool
	rows    *ir.Predicate // nil: every row
	key     string        // orders and identifies equal grants
}

// matches reports whether r applies to p.
func (r *Rule) matches(p auth.Principal) bool {
	if len(r.Applications) > 0 && !slices.Contains(r.Applications, p.ApplicationID) {
		return false
	}
	return slices.Equal(r.Roles, []string{Any}) ||
		slices.ContainsFunc(r.Roles, func(role string) bool { return slices.Contains(p.Roles, role) })
}

// Resolve computes p's access to the datasource whose effective schema is
// eff. raw is the same schema without overrides, so that a row condition
// keeps working when the column it uses is hidden. The tenant column, if
// any, is granted with every resource: its value is always the principal's
// own tenant, and relationships need it.
//
// A grant that no longer fits the schema is left out, so that less is
// granted and never more: one whose row condition cannot be applied, because
// its column is gone or cannot hold the principal's subject, and one that
// excepts a column that does not exist, because it may have been renamed.
func Resolve(d Document, raw, eff *schema.Effective, tenantColumn *string, p auth.Principal) *Access {
	a := &Access{limits: d.Limits, eff: eff, relationships: map[string]*schema.EffectiveRelationship{},
		grants: map[string][]grant{}, reads: map[string]map[string]bool{}}
	if tenantColumn != nil {
		a.tenantColumn = *tenantColumn
	}
	for i := range eff.Relationships {
		a.relationships[eff.Relationships[i].ID] = &eff.Relationships[i]
	}
	resources := map[string]*schema.EffectiveResource{}
	for i := range raw.Resources {
		resources[raw.Resources[i].ID] = &raw.Resources[i]
	}
	var cat *ir.Catalog
	for i := range d.Rules {
		rule := &d.Rules[i]
		if !rule.matches(p) {
			continue
		}
		for id, g := range rule.Resources {
			targets, wildcard := []string{id}, id == Any
			if wildcard {
				targets = slices.Collect(maps.Keys(resources))
			}
			for _, id := range targets {
				r := resources[id]
				if r == nil {
					continue
				}
				c := grant{columns: g.columnsOf(r)}
				if len(c.columns) == 0 || !wildcard && len(g.missingExcept(r)) > 0 {
					continue
				}
				if g.Rows != nil {
					if cat == nil {
						cat = ir.NewCatalog(raw)
					}
					rows, issues := compileRows(cat, r, g.Rows, func(name string, _ *schema.EffectiveColumn) string {
						if name == attrTenant {
							return p.Tenant
						}
						return p.Subject
					})
					if len(issues) > 0 || rows == nil {
						continue
					}
					c.rows = rows
				}
				if a.tenantColumn != "" {
					c.columns[a.tenantColumn] = true
				}
				c.key = c.sortKey()
				a.grants[id] = append(a.grants[id], c)
				if a.reads[id] == nil {
					a.reads[id] = map[string]bool{}
				}
				maps.Copy(a.reads[id], c.columns)
			}
		}
	}
	for id := range a.grants {
		// Map order must not show in compiled queries.
		slices.SortFunc(a.grants[id], func(x, y grant) int { return strings.Compare(x.key, y.key) })
		a.grants[id] = slices.CompactFunc(a.grants[id], func(x, y grant) bool { return x.key == y.key })
	}
	return a
}

func (g grant) sortKey() string {
	rows := ""
	if g.rows != nil {
		b, _ := ir.Marshal(&ir.Query{Where: g.rows})
		rows = string(b)
	}
	return strings.Join(slices.Sorted(maps.Keys(g.columns)), ",") + "\x00" + rows
}

// columnsOf returns the existing columns g grants on r.
func (g Grant) columnsOf(r *schema.EffectiveResource) map[string]bool {
	out := map[string]bool{}
	all := slices.Equal(g.Columns, []string{Any})
	for _, c := range r.Columns {
		if all && !slices.Contains(g.Except, c.Name) || !all && slices.Contains(g.Columns, c.Name) {
			out[c.Name] = true
		}
	}
	return out
}

// missingExcept returns the columns g excepts that r does not have.
func (g Grant) missingExcept(r *schema.EffectiveResource) []string {
	var out []string
	for _, name := range g.Except {
		if !slices.ContainsFunc(r.Columns, func(c schema.EffectiveColumn) bool { return c.Name == name }) {
			out = append(out, name)
		}
	}
	return out
}

// Schema returns the part of the effective schema that a can see.
func (a *Access) Schema() schema.Effective {
	return schema.Restrict(*a.eff, func(resource, column string) bool { return a.reads[resource][column] })
}

// MaxRows is the largest limit a query may have.
func (a *Access) MaxRows() int {
	if a.limits.MaxRows == 0 {
		return ir.MaxLimit
	}
	return a.limits.MaxRows
}

// Decision is the outcome of Authorize for a permitted query.
type Decision struct {
	// RowFilters are the conditions on the resources the query reads.
	RowFilters map[string]*ir.Predicate
}

// use is what a query needs of one resource.
type use struct {
	columns map[string]bool
	path    string // of the first use, for issues
}

// Authorize checks q, which must have passed validation against the
// restricted schema. Issues mean it must not be compiled. It marks fields
// that are reached through a row-filtered resource as nullable.
func (a *Access) Authorize(q *ir.Query) (Decision, []ir.Issue) {
	w := &walker{a: a, uses: map[string]*use{}, steps: 1}
	w.query(q)
	var issues []ir.Issue
	add := func(path, code, format string, args ...any) {
		if len(issues) < ir.MaxIssues {
			issues = append(issues, ir.Issue{Path: path, Code: code, Message: fmt.Sprintf(format, args...)})
		}
	}
	for _, p := range w.broken {
		// Validation should have made this impossible.
		add(p, CodeDenied, "the policy does not allow this")
	}

	d := Decision{RowFilters: map[string]*ir.Predicate{}}
	for _, id := range slices.Sorted(maps.Keys(w.uses)) {
		u := w.uses[id]
		rows, open, ok := a.rowsFor(id, u.columns)
		if !ok {
			add(u.path, CodeDenied, "the policy does not allow using these columns of %s together: %s", id,
				strings.Join(a.nameable(u.columns), ", "))
			continue
		}
		if !open {
			d.RowFilters[id] = rows
		}
	}

	l := a.limits
	if l.MaxRows > 0 && q.Limit > l.MaxRows {
		add("/limit", CodeLimit, "the policy allows at most %d rows", l.MaxRows)
	}
	if l.MaxOffset > 0 && q.Offset > l.MaxOffset {
		add("/offset", CodeLimit, "the policy allows an offset of at most %d", l.MaxOffset)
	}
	if l.MaxResources > 0 && w.steps > l.MaxResources {
		add("", CodeLimit, "the query reads %d resources and the policy allows %d; use fewer relationships", w.steps, l.MaxResources)
	}
	if l.MaxConditions > 0 && w.conditions > l.MaxConditions {
		add("/where", CodeLimit, "the query has %d conditions and the policy allows %d", w.conditions, l.MaxConditions)
	}
	if need := l.RequireFilter[q.Resource]; len(need) > 0 && !restricts(q.Where, need) {
		var known []string
		for _, c := range need {
			if a.reads[q.Resource][c] {
				known = append(known, c)
			}
		}
		msg := "queries on " + q.Resource + " need a condition that every result must meet"
		if len(known) > 0 {
			msg += " on one of: " + strings.Join(known, ", ")
		}
		add("/where", CodeFilterRequired, "%s", msg)
	}
	if len(issues) > 0 {
		return Decision{}, issues
	}
	w.markNullable(d.RowFilters)
	return d, nil
}

// nameable lists cols without the tenant column.
func (a *Access) nameable(cols map[string]bool) []string {
	var out []string
	for _, c := range slices.Sorted(maps.Keys(cols)) {
		if c != a.tenantColumn {
			out = append(out, c)
		}
	}
	return out
}

// rowsFor combines the grants that each cover all of cols. open means that
// one of them has no row condition. Without such a grant ok is false.
func (a *Access) rowsFor(resource string, cols map[string]bool) (rows *ir.Predicate, open, ok bool) {
	var conds []*ir.Predicate
	for _, g := range a.grants[resource] {
		covers := true
		for c := range cols {
			covers = covers && g.columns[c]
		}
		if !covers {
			continue
		}
		if g.rows == nil {
			return nil, true, true
		}
		conds = append(conds, g.rows)
	}
	switch len(conds) {
	case 0:
		return nil, false, false
	case 1:
		return conds[0], false, true
	}
	return &ir.Predicate{Op: ir.OpOr, Args: conds}, false, true
}

// restricts reports whether p can only be true for rows that meet a
// condition on one of cols. The condition may still be a weak one.
func restricts(p *ir.Predicate, cols []string) bool {
	if p == nil {
		return false
	}
	switch p.Op {
	case ir.OpAnd:
		return slices.ContainsFunc(p.Args, func(a *ir.Predicate) bool { return restricts(a, cols) })
	case ir.OpOr:
		return !slices.ContainsFunc(p.Args, func(a *ir.Predicate) bool { return !restricts(a, cols) })
	case ir.OpEq, ir.OpIn, ir.OpLt, ir.OpLte, ir.OpGt, ir.OpGte, ir.OpStartsWith:
		return p.Field != nil && len(p.Field.Via) == 0 && slices.Contains(cols, p.Field.Column)
	}
	return false
}

// walker collects what a query reads.
type walker struct {
	a          *Access
	uses       map[string]*use
	steps      int // resources read, counting each join and exists step
	conditions int
	broken     []string
	fields     []reached
}

// reached is a field and the resources its path goes through.
type reached struct {
	field *ir.FieldRef
	via   []string
}

func (w *walker) use(resource, path string, columns ...string) {
	u := w.uses[resource]
	if u == nil {
		u = &use{columns: map[string]bool{}, path: path}
		w.uses[resource] = u
	}
	for _, c := range columns {
		u.columns[c] = true
	}
}

func (w *walker) query(q *ir.Query) {
	w.use(q.Resource, "/resource")
	joins := map[string]bool{}
	for i := range q.Select {
		w.field(&q.Select[i].Field, q.Resource, at("/select", i)+"/field", joins)
	}
	for i := range q.GroupBy {
		w.field(&q.GroupBy[i].Field, q.Resource, at("/group_by", i)+"/field", joins)
	}
	for i := range q.Aggregates {
		if f := q.Aggregates[i].Field; f != nil {
			w.field(f, q.Resource, at("/aggregates", i)+"/field", joins)
		}
	}
	w.pred(q.Where, q.Resource, "/where", joins)
	w.pred(q.Having, q.Resource, "/having", joins)
	for i := range q.OrderBy {
		if f := q.OrderBy[i].Field; f != nil {
			w.field(f, q.Resource, at("/order_by", i)+"/field", joins)
		}
	}
}

// follow records the key columns of each step and returns the resources
// reached. joins holds the paths already joined at this level, as adapters
// share them; nil means that every step is a new read.
func (w *walker) follow(steps []ir.Step, from, path string, joins map[string]bool) ([]string, bool) {
	var via []string
	key := ""
	for i, st := range steps {
		rel := w.a.relationships[st.Relationship]
		p := at(path, i)
		if rel == nil {
			w.broken = append(w.broken, p)
			return nil, false
		}
		here, there := rel.From, rel.To
		if st.Direction == ir.Reverse {
			here, there = there, here
		}
		if here.Resource != from {
			w.broken = append(w.broken, p)
			return nil, false
		}
		w.use(here.Resource, p, here.Columns...)
		w.use(there.Resource, p, there.Columns...)
		key += st.Relationship + "|" + string(st.Direction) + "/"
		if joins == nil || !joins[key] {
			w.steps++
		}
		if joins != nil {
			joins[key] = true
		}
		from = there.Resource
		via = append(via, from)
	}
	return via, true
}

func (w *walker) field(f *ir.FieldRef, base, path string, joins map[string]bool) {
	via, ok := w.follow(f.Via, base, path+"/via", joins)
	r := f.Resolved()
	if !ok || r == nil {
		w.broken = append(w.broken, path)
		return
	}
	w.use(r.Resource, path, r.Column)
	if len(via) > 0 {
		w.fields = append(w.fields, reached{f, via})
	}
}

func (w *walker) pred(p *ir.Predicate, base, path string, joins map[string]bool) {
	if p == nil {
		return
	}
	switch p.Op {
	case ir.OpAnd, ir.OpOr:
		for i, a := range p.Args {
			w.pred(a, base, at(path+"/args", i), joins)
		}
	case ir.OpNot:
		w.pred(p.Arg, base, path+"/arg", joins)
	case ir.OpExists:
		via, ok := w.follow(p.Path, base, path+"/path", nil)
		if !ok || len(via) == 0 {
			w.broken = append(w.broken, path)
			return
		}
		w.pred(p.Where, via[len(via)-1], path+"/where", map[string]bool{})
	default:
		w.conditions++
		if p.Field != nil {
			w.field(p.Field, base, path+"/field", joins)
		}
	}
}

// markNullable: a related row that a filter excludes is missing, so its
// fields can be null even where the database guarantees that it exists.
func (w *walker) markNullable(filters map[string]*ir.Predicate) {
	for _, f := range w.fields {
		if slices.ContainsFunc(f.via, func(id string) bool { return filters[id] != nil }) {
			f.field.Resolved().Type.Nullable = true
		}
	}
}

func at(path string, i int) string { return path + "/" + strconv.Itoa(i) }
