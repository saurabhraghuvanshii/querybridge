// Package pgsql compiles validated qb.ir/v1 queries into parameterized
// PostgreSQL. It never executes anything: compilation is a pure function of
// the IR, the schema, the tenant scope and the clock.
//
// Guarantees (each covered by tests):
//   - Every identifier comes from the schema registry and is double-quoted;
//     nothing from the IR document is copied into SQL text except through
//     the registry lookup that validation performed.
//   - Every literal is a typed bind parameter ($n::type); values never
//     appear in the SQL text.
//   - Fields reached through relationships are compiled as LEFT JOINs only
//     on keys proven unique, so joins never multiply rows; to-many filters
//     compile to correlated EXISTS (semi-joins).
//   - The IR's two-valued null logic holds: NOT p compiles to
//     NOT COALESCE(p, false); other connectives need no wrapping because
//     WHERE/HAVING already treat NULL as false and AND/OR are monotone.
//   - With a tenant scope, every table reference (base, join and EXISTS)
//     is restricted to the principal's tenant, and a table without the
//     tenant column makes compilation fail (fail closed).
//   - Only a single SELECT is produced; there is no SELECT *.
package pgsql

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Dialect is the dialect name reported with compiled queries.
const Dialect = "postgresql"

// TenantScope restricts every table reference to rows whose Column equals
// Value. Value comes from the authenticated principal, never from IR.
type TenantScope struct {
	Column string
	Value  string
}

// Options control compilation.
type Options struct {
	// Now is the evaluation instant for relative time values. Required.
	Now time.Time
	// Tenant, when non-nil, scopes every table reference.
	Tenant *TenantScope
}

// Compiled is a parameterized query.
type Compiled struct {
	Text    string   `json:"text"`
	Params  []Param  `json:"parameters"`
	Columns []Column `json:"columns"`
}

// Param is one positional bind parameter. Value is an int64, float64,
// bool or string (decimals, dates and times are exact text), suitable for
// pgx and for JSON.
type Param struct {
	Position int    `json:"position"`
	Type     string `json:"type"`
	Value    any    `json:"value"`
}

// Column describes one output column, in order.
type Column struct {
	Name string  `json:"name"`
	Type ir.Type `json:"type"`
}

// Error codes returned in *Error.
const (
	CodeNotValidated     = "not_validated"
	CodeTenantScope      = "tenant_scope_unavailable"
	CodeUnsafeJoin       = "unsafe_join"
	CodeSchemaMismatch   = "schema_mismatch"
	CodeUnsupportedConst = "unsupported_construct"
)

// Error is a compilation failure located by a JSON pointer into the IR.
type Error struct {
	Path    string
	Code    string
	Message string
}

func (e *Error) Error() string { return "pgsql: " + e.Code + " at " + e.Path + ": " + e.Message }

// Schema is the structural view the compiler needs: resources with all of
// their columns and keys (from the snapshot, including columns hidden by
// overrides, such as a tenant column) and relationships (from the effective
// schema, including declared ones).
type Schema struct {
	resources map[string]*schema.Resource
	rels      map[string]*schema.EffectiveRelationship
}

// NewSchema pairs a normalized snapshot with the effective schema merged
// from it. It fails if eff was not derived from snap.
func NewSchema(snap *schema.Snapshot, eff *schema.Effective) (*Schema, error) {
	if eff.SnapshotSHA256 != schema.ContentHash(*snap) {
		return nil, errors.New("pgsql: effective schema was not derived from this snapshot")
	}
	s := &Schema{resources: snap.Index(), rels: map[string]*schema.EffectiveRelationship{}}
	for i := range eff.Relationships {
		s.rels[eff.Relationships[i].ID] = &eff.Relationships[i]
	}
	return s, nil
}

func (s *Schema) hasColumn(resource, column string) bool {
	r := s.resources[resource]
	return r != nil && slices.ContainsFunc(r.Columns, func(c schema.Column) bool { return c.Name == column })
}

// uniqueKey reports whether cols (as a set) are guaranteed unique in
// resource: its primary key, a unique constraint, or a non-partial unique
// index over plain columns.
func (s *Schema) uniqueKey(resource string, cols []string) bool {
	r := s.resources[resource]
	if r == nil {
		return false
	}
	set := sortedSet(cols)
	if r.PrimaryKey != nil && slices.Equal(set, sortedSet(r.PrimaryKey.Columns)) {
		return true
	}
	for _, k := range r.UniqueKeys {
		if slices.Equal(set, sortedSet(k.Columns)) {
			return true
		}
	}
	for _, ix := range r.Indexes {
		if ix.Unique && !ix.Partial && !ix.HasExpressions && slices.Equal(set, sortedSet(ix.Columns)) {
			return true
		}
	}
	return false
}

func sortedSet(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// QuoteIdent quotes a PostgreSQL identifier.
func QuoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func quoteResource(r *schema.Resource) string { return QuoteIdent(r.Schema) + "." + QuoteIdent(r.Name) }

// quoteTypeID quotes a "schema.name" type ID (enums).
func quoteTypeID(id string) string {
	sch, name, ok := strings.Cut(id, ".")
	if !ok {
		return QuoteIdent(id)
	}
	return QuoteIdent(sch) + "." + QuoteIdent(name)
}

// Compile compiles q, which must have passed ir.Validate against the
// effective schema s was built from.
func Compile(q *ir.Query, s *Schema, opts Options) (*Compiled, error) {
	if q == nil || q.Version != ir.Version {
		return nil, &Error{Path: "", Code: CodeNotValidated, Message: "query must be a validated " + ir.Version + " document"}
	}
	if opts.Now.IsZero() {
		return nil, errors.New("pgsql: Options.Now is required")
	}
	loc, err := ir.LoadTimezone(q.Timezone)
	if err != nil {
		return nil, &Error{Path: "/timezone", Code: CodeNotValidated, Message: err.Error()}
	}
	if opts.Tenant != nil && !schema.ValidIdentifier(opts.Tenant.Column) {
		return nil, errors.New("pgsql: invalid tenant column")
	}
	c := &compiler{sch: s, opts: opts, loc: loc}
	out, err := c.query(q)
	if err != nil {
		return nil, err
	}
	return out, nil
}

type compiler struct {
	sch    *Schema
	opts   Options
	loc    *time.Location
	params []Param
	alias  int
	tenant string // parameter reference for the tenant, once allocated
	tzRef  string // parameter reference for the time zone, once allocated
}

// scope is one FROM level: the outer query or an EXISTS subquery.
type scope struct {
	alias    string
	resource string
	joins    []string          // LEFT JOINs for to-one field paths, in creation order
	byPath   map[string]string // path key -> alias
}

func (c *compiler) newAlias() string {
	a := "t" + strconv.Itoa(c.alias)
	c.alias++
	return a
}

func (c *compiler) param(typ, cast string, v any) string {
	c.params = append(c.params, Param{Position: len(c.params) + 1, Type: typ, Value: v})
	return "$" + strconv.Itoa(len(c.params)) + "::" + cast
}

func (c *compiler) tenantRef() string {
	if c.tenant == "" {
		c.tenant = c.param("text", "text", c.opts.Tenant.Value)
	}
	return c.tenant
}

// tenantCond returns the tenant restriction for alias over resource, or ""
// when unscoped. A resource without the tenant column fails closed.
func (c *compiler) tenantCond(alias, resource, path string) (string, error) {
	if c.opts.Tenant == nil {
		return "", nil
	}
	if !c.sch.hasColumn(resource, c.opts.Tenant.Column) {
		return "", &Error{Path: path, Code: CodeTenantScope,
			Message: resource + " has no tenant column " + QuoteIdent(c.opts.Tenant.Column) + "; it cannot be queried with tenant scoping"}
	}
	return alias + "." + QuoteIdent(c.opts.Tenant.Column) + " = " + c.tenantRef(), nil
}

func (c *compiler) newScope(resource, path string) (*scope, string, error) {
	r := c.sch.resources[resource]
	if r == nil {
		return nil, "", &Error{Path: path, Code: CodeSchemaMismatch, Message: "resource " + resource + " is not in the snapshot"}
	}
	sc := &scope{alias: c.newAlias(), resource: resource, byPath: map[string]string{}}
	cond, err := c.tenantCond(sc.alias, resource, path)
	return sc, cond, err
}

func (c *compiler) query(q *ir.Query) (*Compiled, error) {
	// The tenant parameter is $1 whenever scoping is on.
	if c.opts.Tenant != nil {
		c.tenantRef()
	}
	sc, tenantCond, err := c.newScope(q.Resource, "/resource")
	if err != nil {
		return nil, err
	}
	var selects []string
	var cols []Column
	outputs := map[string]string{} // output name -> SQL expression
	var groupExprs []string

	if q.IsAggregate() {
		for i := range q.GroupBy {
			g := &q.GroupBy[i]
			p := "/group_by/" + strconv.Itoa(i)
			expr, t, err := c.field(&g.Field, sc, p+"/field")
			if err != nil {
				return nil, err
			}
			if g.Bucket != "" {
				expr = c.bucket(expr, g.Bucket, t)
			}
			name := g.As
			if name == "" {
				name = g.Field.Column
			}
			groupExprs = append(groupExprs, expr)
			outputs[name] = expr
			selects = append(selects, expr+" AS "+QuoteIdent(name))
			cols = append(cols, Column{Name: name, Type: t})
		}
		for i := range q.Aggregates {
			a := &q.Aggregates[i]
			p := "/aggregates/" + strconv.Itoa(i)
			expr, t, err := c.aggregate(a, sc, p)
			if err != nil {
				return nil, err
			}
			outputs[a.As] = expr
			selects = append(selects, expr+" AS "+QuoteIdent(a.As))
			cols = append(cols, Column{Name: a.As, Type: t})
		}
	} else {
		for i := range q.Select {
			s := &q.Select[i]
			p := "/select/" + strconv.Itoa(i)
			expr, t, err := c.field(&s.Field, sc, p+"/field")
			if err != nil {
				return nil, err
			}
			name := s.As
			if name == "" {
				name = s.Field.Column
			}
			outputs[name] = expr
			selects = append(selects, expr+" AS "+QuoteIdent(name))
			cols = append(cols, Column{Name: name, Type: t})
		}
	}
	if len(selects) == 0 {
		return nil, &Error{Path: "", Code: CodeNotValidated, Message: "query has no outputs"}
	}

	var where []string
	if tenantCond != "" {
		where = append(where, tenantCond)
	}
	if q.Where != nil {
		w, err := c.pred(q.Where, sc, "/where", nil)
		if err != nil {
			return nil, err
		}
		where = append(where, w)
	}
	var having string
	if q.Having != nil {
		having, err = c.pred(q.Having, sc, "/having", outputs)
		if err != nil {
			return nil, err
		}
	}
	var order []string
	for i := range q.OrderBy {
		o := &q.OrderBy[i]
		p := "/order_by/" + strconv.Itoa(i)
		var expr string
		switch {
		case o.Ref != "":
			if _, ok := outputs[o.Ref]; !ok {
				return nil, &Error{Path: p + "/ref", Code: CodeNotValidated, Message: "unknown output"}
			}
			// A bare output name in ORDER BY always refers to the output
			// column, even if an input column has the same name.
			expr = QuoteIdent(o.Ref)
		case o.Field != nil:
			expr, _, err = c.field(o.Field, sc, p+"/field")
			if err != nil {
				return nil, err
			}
		default:
			return nil, &Error{Path: p, Code: CodeNotValidated, Message: "order item has no field or ref"}
		}
		dir := " ASC"
		if o.Direction == ir.Desc {
			dir = " DESC"
		}
		nulls := " NULLS LAST"
		if o.Nulls == ir.NullsFirst {
			nulls = " NULLS FIRST"
		}
		order = append(order, expr+dir+nulls)
	}

	var b strings.Builder
	b.WriteString("SELECT ")
	b.WriteString(strings.Join(selects, ", "))
	b.WriteString(" FROM ")
	b.WriteString(quoteResource(c.sch.resources[sc.resource]))
	b.WriteString(" AS ")
	b.WriteString(sc.alias)
	for _, j := range sc.joins {
		b.WriteString(" ")
		b.WriteString(j)
	}
	if len(where) > 0 {
		b.WriteString(" WHERE ")
		b.WriteString(strings.Join(where, " AND "))
	}
	if len(groupExprs) > 0 {
		b.WriteString(" GROUP BY ")
		b.WriteString(strings.Join(groupExprs, ", "))
	}
	if having != "" {
		b.WriteString(" HAVING ")
		b.WriteString(having)
	}
	if len(order) > 0 {
		b.WriteString(" ORDER BY ")
		b.WriteString(strings.Join(order, ", "))
	}
	b.WriteString(" LIMIT ")
	b.WriteString(c.param("bigint", "bigint", int64(q.Limit)))
	if q.Offset > 0 {
		b.WriteString(" OFFSET ")
		b.WriteString(c.param("bigint", "bigint", int64(q.Offset)))
	}
	return &Compiled{Text: b.String(), Params: c.params, Columns: cols}, nil
}

// field compiles a field reference in sc, adding LEFT JOINs for its path.
func (c *compiler) field(f *ir.FieldRef, sc *scope, path string) (string, ir.Type, error) {
	res := f.Resolved()
	if res == nil {
		return "", ir.Type{}, &Error{Path: path, Code: CodeNotValidated, Message: "field was not resolved by validation"}
	}
	alias, resource := sc.alias, sc.resource
	key := ""
	for i, st := range f.Via {
		sp := path + "/via/" + strconv.Itoa(i)
		key += st.Relationship + "|" + string(st.Direction) + "/"
		if a, ok := sc.byPath[key]; ok {
			alias, resource = a, c.stepTarget(st)
			continue
		}
		next, on, err := c.join(st, alias, resource, sp, true)
		if err != nil {
			return "", ir.Type{}, err
		}
		na := c.newAlias()
		conds := on(na)
		if tc, err := c.tenantCond(na, next, sp); err != nil {
			return "", ir.Type{}, err
		} else if tc != "" {
			conds = append(conds, tc)
		}
		sc.joins = append(sc.joins, "LEFT JOIN "+quoteResource(c.sch.resources[next])+" AS "+na+" ON "+strings.Join(conds, " AND "))
		sc.byPath[key] = na
		alias, resource = na, next
	}
	if resource != res.Resource || !c.sch.hasColumn(resource, res.Column) {
		return "", ir.Type{}, &Error{Path: path, Code: CodeSchemaMismatch, Message: "field resolution does not match the snapshot"}
	}
	return alias + "." + QuoteIdent(res.Column), res.Type, nil
}

func (c *compiler) stepTarget(st ir.Step) string {
	rel := c.sch.rels[st.Relationship]
	if st.Direction == ir.Reverse {
		return rel.From.Resource
	}
	return rel.To.Resource
}

// join returns the resource reached by st from (alias, resource) and a
// function producing the join conditions for the new alias. With toOne,
// the target side must be a unique key, so the join cannot multiply rows.
func (c *compiler) join(st ir.Step, alias, resource, path string, toOne bool) (string, func(string) []string, error) {
	rel := c.sch.rels[st.Relationship]
	if rel == nil {
		return "", nil, &Error{Path: path, Code: CodeSchemaMismatch, Message: "relationship " + st.Relationship + " is not in the schema"}
	}
	var next string
	var here, there []string // columns on the current side, on the target side
	switch {
	case st.Direction == ir.Forward && rel.From.Resource == resource:
		next, here, there = rel.To.Resource, rel.From.Columns, rel.To.Columns
	case st.Direction == ir.Reverse && rel.To.Resource == resource:
		next, here, there = rel.From.Resource, rel.To.Columns, rel.From.Columns
	default:
		return "", nil, &Error{Path: path, Code: CodeSchemaMismatch, Message: "relationship does not connect"}
	}
	if c.sch.resources[next] == nil {
		return "", nil, &Error{Path: path, Code: CodeSchemaMismatch, Message: "resource " + next + " is not in the snapshot"}
	}
	if toOne {
		// A database foreign key guarantees its referenced columns are
		// unique; anything else (declared relationships, reverse steps)
		// must be proven unique from keys or unique indexes.
		trusted := st.Direction == ir.Forward && rel.Source == schema.SourceForeignKey
		if !trusted && !c.sch.uniqueKey(next, there) {
			return "", nil, &Error{Path: path, Code: CodeUnsafeJoin,
				Message: "relationship " + rel.ID + " is not backed by a unique key on " + next + ", so following it could duplicate rows"}
		}
	}
	on := func(na string) []string {
		conds := make([]string, len(here))
		for i := range here {
			conds[i] = na + "." + QuoteIdent(there[i]) + " = " + alias + "." + QuoteIdent(here[i])
		}
		return conds
	}
	return next, on, nil
}

// bucket truncates a temporal expression. Unit names come from the closed
// ir.Unit set, so they are emitted as literals.
func (c *compiler) bucket(expr string, u ir.Unit, t ir.Type) string {
	unit := "'" + string(u) + "'"
	switch t.Category {
	case schema.CategoryTimestampTZ:
		if c.tzRef == "" {
			c.tzRef = c.param("text", "text", c.loc.String())
		}
		return "date_trunc(" + unit + ", " + expr + ", " + c.tzRef + ")"
	case schema.CategoryDate:
		return "date_trunc(" + unit + ", " + expr + "::timestamp)::date"
	default: // timestamp without time zone: its stored wall-clock time
		return "date_trunc(" + unit + ", " + expr + ")"
	}
}

func (c *compiler) aggregate(a *ir.Aggregate, sc *scope, path string) (string, ir.Type, error) {
	if a.Field == nil {
		if a.Fn != ir.FuncCount {
			return "", ir.Type{}, &Error{Path: path, Code: CodeNotValidated, Message: "aggregate requires a field"}
		}
		return "count(*)", ir.AggregateType(ir.FuncCount, ir.Type{}), nil
	}
	expr, t, err := c.field(a.Field, sc, path+"/field")
	if err != nil {
		return "", ir.Type{}, err
	}
	rt := ir.AggregateType(a.Fn, t)
	switch a.Fn {
	case ir.FuncCount:
		return "count(" + expr + ")", rt, nil
	case ir.FuncCountDistinct:
		return "count(DISTINCT " + expr + ")", rt, nil
	case ir.FuncSum, ir.FuncAvg:
		out := string(a.Fn) + "(" + expr + ")"
		if t.Category == schema.CategoryInteger {
			out = "(" + out + ")::numeric" // exact decimal, as specified
		}
		return out, rt, nil
	case ir.FuncMin, ir.FuncMax:
		return string(a.Fn) + "(" + expr + ")", rt, nil
	}
	return "", ir.Type{}, &Error{Path: path + "/fn", Code: CodeNotValidated, Message: "unknown aggregate"}
}

// pred compiles a predicate. outputs is non-nil in having, where operands
// are output names.
func (c *compiler) pred(p *ir.Predicate, sc *scope, path string, outputs map[string]string) (string, error) {
	switch p.Op {
	case ir.OpAnd, ir.OpOr:
		parts := make([]string, len(p.Args))
		for i, a := range p.Args {
			s, err := c.pred(a, sc, path+"/args/"+strconv.Itoa(i), outputs)
			if err != nil {
				return "", err
			}
			parts[i] = s
		}
		sep := " AND "
		if p.Op == ir.OpOr {
			sep = " OR "
		}
		return "(" + strings.Join(parts, sep) + ")", nil
	case ir.OpNot:
		s, err := c.pred(p.Arg, sc, path+"/arg", outputs)
		if err != nil {
			return "", err
		}
		// Two-valued logic: a NULL (unknown) child counts as false, so NOT
		// of it is true.
		return "NOT COALESCE(" + s + ", false)", nil
	case ir.OpExists:
		return c.exists(p, sc, path)
	}

	t := p.OperandType()
	if t == nil {
		return "", &Error{Path: path, Code: CodeNotValidated, Message: "predicate was not type-checked by validation"}
	}
	var operand string
	switch {
	case outputs != nil && p.Ref != "":
		e, ok := outputs[p.Ref]
		if !ok {
			return "", &Error{Path: path + "/ref", Code: CodeNotValidated, Message: "unknown output"}
		}
		operand = e
	case outputs == nil && p.Field != nil:
		e, _, err := c.field(p.Field, sc, path+"/field")
		if err != nil {
			return "", err
		}
		operand = e
	default:
		return "", &Error{Path: path, Code: CodeNotValidated, Message: "operand does not match context"}
	}

	switch p.Op {
	case ir.OpIsNull:
		return operand + " IS NULL", nil
	case ir.OpIsNotNull:
		return operand + " IS NOT NULL", nil
	case ir.OpEq, ir.OpNe, ir.OpLt, ir.OpLte, ir.OpGt, ir.OpGte:
		v, err := c.value(p.Value, *t, path+"/value")
		if err != nil {
			return "", err
		}
		return operand + " " + cmpOps[p.Op] + " " + v, nil
	case ir.OpIn, ir.OpNotIn:
		vals := make([]string, len(p.Values))
		for i := range p.Values {
			v, err := c.value(&p.Values[i], *t, path+"/values/"+strconv.Itoa(i))
			if err != nil {
				return "", err
			}
			vals[i] = v
		}
		kw := " IN ("
		if p.Op == ir.OpNotIn {
			kw = " NOT IN ("
		}
		return operand + kw + strings.Join(vals, ", ") + ")", nil
	case ir.OpContains, ir.OpStartsWith, ir.OpEndsWith:
		if p.Value == nil {
			return "", &Error{Path: path + "/value", Code: CodeNotValidated, Message: "missing value"}
		}
		pat := escapeLike(p.Value.Text())
		switch p.Op {
		case ir.OpContains:
			pat = "%" + pat + "%"
		case ir.OpStartsWith:
			pat += "%"
		default:
			pat = "%" + pat
		}
		kw := " ILIKE "
		if p.CaseSensitive {
			kw = " LIKE "
		}
		return operand + kw + c.param("text", "text", pat) + " ESCAPE '!'", nil
	}
	return "", &Error{Path: path + "/op", Code: CodeNotValidated, Message: "unsupported operator"}
}

var cmpOps = map[ir.Op]string{ir.OpEq: "=", ir.OpNe: "<>", ir.OpLt: "<", ir.OpLte: "<=", ir.OpGt: ">", ir.OpGte: ">="}

// escapeLike makes s a literal LIKE pattern with '!' as the escape
// character, so % and _ in user text have no special meaning.
func escapeLike(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s)
}

// exists compiles a semi-join over p.Path (any cardinality). The where
// predicate is evaluated on the resource reached.
func (c *compiler) exists(p *ir.Predicate, outer *scope, path string) (string, error) {
	if len(p.Path) == 0 {
		return "", &Error{Path: path + "/path", Code: CodeNotValidated, Message: "exists requires a path"}
	}
	var from string
	var conds, hops []string
	alias, resource := outer.alias, outer.resource
	for i, st := range p.Path {
		sp := path + "/path/" + strconv.Itoa(i)
		next, on, err := c.join(st, alias, resource, sp, false)
		if err != nil {
			return "", err
		}
		na := c.newAlias()
		hopConds := on(na)
		if tc, err := c.tenantCond(na, next, sp); err != nil {
			return "", err
		} else if tc != "" {
			hopConds = append(hopConds, tc)
		}
		table := quoteResource(c.sch.resources[next]) + " AS " + na
		if i == 0 {
			from = table
			conds = append(conds, hopConds...)
		} else {
			hops = append(hops, "JOIN "+table+" ON "+strings.Join(hopConds, " AND "))
		}
		alias, resource = na, next
	}
	inner := &scope{alias: alias, resource: resource, byPath: map[string]string{}}
	if p.Where != nil {
		w, err := c.pred(p.Where, inner, path+"/where", nil)
		if err != nil {
			return "", err
		}
		conds = append(conds, w)
	}
	var b strings.Builder
	b.WriteString("EXISTS (SELECT 1 FROM ")
	b.WriteString(from)
	for _, h := range hops {
		b.WriteString(" ")
		b.WriteString(h)
	}
	for _, j := range inner.joins {
		b.WriteString(" ")
		b.WriteString(j)
	}
	b.WriteString(" WHERE ")
	b.WriteString(strings.Join(conds, " AND "))
	b.WriteString(")")
	return b.String(), nil
}

// value binds a literal typed by t. Relative times resolve against
// Options.Now in the query's time zone.
func (c *compiler) value(v *ir.Value, t ir.Type, path string) (string, error) {
	if v == nil {
		return "", &Error{Path: path, Code: CodeNotValidated, Message: "missing value"}
	}
	bad := func() (string, error) {
		return "", &Error{Path: path, Code: CodeNotValidated, Message: "value does not match its operand type"}
	}
	if r := v.Relative(); r != nil {
		at := r.Resolve(c.opts.Now, c.loc)
		switch t.Category {
		case schema.CategoryDate:
			return c.param("date", "date", at.Format(time.DateOnly)), nil
		case schema.CategoryTimestamp:
			return c.param("timestamp", "timestamp", at.Format("2006-01-02T15:04:05.999999")), nil
		case schema.CategoryTimestampTZ:
			return c.param("timestamptz", "timestamptz", at.UTC().Format("2006-01-02T15:04:05.999999Z07:00")), nil
		}
		return bad()
	}
	switch t.Category {
	case schema.CategoryInteger:
		n, err := strconv.ParseInt(v.Text(), 10, 64)
		if err != nil || v.Kind() != "number" {
			return bad()
		}
		return c.param("bigint", "bigint", n), nil
	case schema.CategoryFloat:
		f, err := strconv.ParseFloat(v.Text(), 64)
		if err != nil || v.Kind() != "number" {
			return bad()
		}
		return c.param("double precision", "double precision", f), nil
	case schema.CategoryBoolean:
		if v.Kind() != "boolean" {
			return bad()
		}
		return c.param("boolean", "boolean", v.Bool()), nil
	case schema.CategoryDecimal:
		return c.textParam(v, "numeric", "numeric")
	case schema.CategoryText:
		return c.textParam(v, "text", "text")
	case schema.CategoryDate:
		return c.textParam(v, "date", "date")
	case schema.CategoryTimestamp:
		return c.textParam(v, "timestamp", "timestamp")
	case schema.CategoryTimestampTZ:
		return c.textParam(v, "timestamptz", "timestamptz")
	case schema.CategoryTime:
		return c.textParam(v, "time", "time")
	case schema.CategoryInterval:
		return c.textParam(v, "interval", "interval")
	case schema.CategoryUUID:
		return c.textParam(v, "uuid", "uuid")
	case schema.CategoryEnum:
		if t.Enum == "" {
			return bad()
		}
		return c.textParam(v, t.Enum, quoteTypeID(t.Enum))
	}
	return "", &Error{Path: path, Code: CodeUnsupportedConst, Message: fmt.Sprintf("no parameter type for %s", t.Category)}
}

func (c *compiler) textParam(v *ir.Value, typ, cast string) (string, error) {
	if v.Kind() != "string" {
		return "", &Error{Code: CodeNotValidated, Message: "value does not match its operand type"}
	}
	return c.param(typ, cast, v.Text()), nil
}
