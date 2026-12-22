package ir

import (
	"slices"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Catalog indexes an effective schema (the registry view after overrides,
// with hidden objects removed) for validation. Hidden and nonexistent
// objects are indistinguishable to IR: both are simply unknown.
type Catalog struct {
	resources map[string]*schema.EffectiveResource
	columns   map[string]map[string]*schema.EffectiveColumn
	rels      map[string]*schema.EffectiveRelationship
	enums     map[string][]string
}

// NewCatalog indexes e. e must not be modified while the catalog is used.
func NewCatalog(e *schema.Effective) *Catalog {
	c := &Catalog{
		resources: map[string]*schema.EffectiveResource{},
		columns:   map[string]map[string]*schema.EffectiveColumn{},
		rels:      map[string]*schema.EffectiveRelationship{},
		enums:     map[string][]string{},
	}
	for i := range e.Resources {
		r := &e.Resources[i]
		c.resources[r.ID] = r
		cols := make(map[string]*schema.EffectiveColumn, len(r.Columns))
		for j := range r.Columns {
			cols[r.Columns[j].Name] = &r.Columns[j]
		}
		c.columns[r.ID] = cols
	}
	for i := range e.Relationships {
		c.rels[e.Relationships[i].ID] = &e.Relationships[i]
	}
	for _, en := range e.Enums {
		c.enums[en.ID] = en.Values
	}
	return c
}

// Result is the outcome of validating an IR document.
type Result struct {
	Valid    bool    `json:"valid"`
	Issues   []Issue `json:"issues"`
	Warnings []Issue `json:"warnings"`
}

// Check parses raw and, if it is structurally valid, validates it against
// cat. The returned query is canonicalized when the result is valid.
func Check(raw []byte, cat *Catalog) (*Query, Result) {
	q, is := Parse(raw)
	if len(is) > 0 {
		return q, Result{Issues: is, Warnings: []Issue{}}
	}
	return q, Validate(q, cat)
}

// Validate checks q against cat: every resource, column and relationship
// must exist in the effective schema, relationship paths must connect,
// operators and aggregates must be supported by the operand's type and
// capabilities, and literals must match their operand's type. On success,
// literals are rewritten to their canonical form and fields carry their
// resolution (FieldRef.Resolved, Predicate.OperandType) for the compiler.
func Validate(q *Query, cat *Catalog) Result {
	v := &validator{cat: cat, q: q, outputs: map[string]output{}}
	v.run()
	r := Result{Valid: v.is.ok(), Issues: v.is.list, Warnings: v.warn.list}
	if r.Issues == nil {
		r.Issues = []Issue{}
	}
	if r.Warnings == nil {
		r.Warnings = []Issue{}
	}
	return r
}

type output struct {
	typ   Type
	field *FieldRef // select item field (row queries)
}

type validator struct {
	cat     *Catalog
	q       *Query
	is      issues
	warn    issues
	outputs map[string]output
}

func (v *validator) run() {
	q := v.q
	if q.Version != Version {
		v.is.add("/version", CodeUnsupportedVersion, "version must be "+quote(Version))
		return
	}
	if q.Limit < 1 || q.Limit > MaxLimit {
		v.is.add("/limit", CodeOutOfRange, "must be between 1 and "+itoa(MaxLimit))
	}
	if q.Offset < 0 || q.Offset > MaxOffset {
		v.is.add("/offset", CodeOutOfRange, "must be between 0 and "+itoa(MaxOffset))
	}
	if _, err := LoadTimezone(q.Timezone); err != nil {
		v.is.add("/timezone", CodeInvalidValue, err.Error())
	}
	if v.cat.resources[q.Resource] == nil {
		v.is.add("/resource", CodeUnknownResource, "unknown resource "+quote(q.Resource))
		return
	}

	if q.IsAggregate() {
		if len(q.Select) > 0 {
			v.is.add("/select", CodeInvalidCombination,
				"aggregate queries return group_by and aggregates only; remove select")
		}
		v.groupBy()
		v.aggregates()
	} else {
		if len(q.Select) == 0 {
			v.is.add("/select", CodeMissingField, "select is required unless group_by or aggregates are set")
		}
		v.selects()
		if q.Having != nil {
			v.is.add("/having", CodeInvalidCombination, "having requires group_by or aggregates")
		}
	}
	if q.Where != nil {
		v.pred(q.Where, "/where", q.Resource, false)
	}
	if q.Having != nil && q.IsAggregate() {
		v.pred(q.Having, "/having", q.Resource, true)
	}
	v.orderBy()
	if q.Offset > 0 && len(q.OrderBy) == 0 {
		v.is.add("/offset", CodeInvalidCombination, "offset requires order_by so pages are well defined")
	}
	v.paginationWarning()
}

func (v *validator) addOutput(path, name string, o output) {
	if _, dup := v.outputs[name]; dup {
		v.is.add(path, CodeDuplicateOutput, "output name "+quote(name)+" is used more than once; set a distinct as")
		return
	}
	v.outputs[name] = o
}

func (v *validator) selects() {
	for i := range v.q.Select {
		s := &v.q.Select[i]
		p := ptr("/select", i)
		if !v.resolve(&s.Field, ptr(p, "field"), v.q.Resource, true) {
			continue
		}
		name := s.As
		if name == "" {
			name = s.Field.Column
		}
		v.addOutput(p, name, output{typ: s.Field.res.Type, field: &s.Field})
	}
}

func (v *validator) groupBy() {
	for i := range v.q.GroupBy {
		g := &v.q.GroupBy[i]
		p := ptr("/group_by", i)
		if !v.resolve(&g.Field, ptr(p, "field"), v.q.Resource, true) {
			continue
		}
		t := g.Field.res.Type
		if !g.Field.res.Capabilities.Filter {
			v.is.add(ptr(p, "field"), CodeOpNotSupported, "cannot group by a "+typeName(t)+" field")
			continue
		}
		if g.Bucket != "" {
			switch t.Category {
			case schema.CategoryDate:
				if g.Bucket == UnitHour || g.Bucket == UnitMinute {
					v.is.add(ptr(p, "bucket"), CodeInvalidValue, "date fields bucket by day, week, month, quarter or year")
					continue
				}
			case schema.CategoryTimestamp, schema.CategoryTimestampTZ:
				if g.Bucket == UnitMinute {
					v.is.add(ptr(p, "bucket"), CodeInvalidValue, "bucket must be hour, day, week, month, quarter or year")
					continue
				}
			default:
				v.is.add(ptr(p, "bucket"), CodeTypeMismatch, "bucket requires a date or timestamp field")
				continue
			}
		}
		name := g.As
		if name == "" {
			name = g.Field.Column
		}
		v.addOutput(p, name, output{typ: t})
	}
}

func (v *validator) aggregates() {
	for i := range v.q.Aggregates {
		a := &v.q.Aggregates[i]
		p := ptr("/aggregates", i)
		if a.As == "" {
			v.is.add(ptr(p, "as"), CodeMissingField, "as is required for aggregates")
			continue
		}
		var res Type
		switch {
		case a.Field == nil && a.Fn == FuncCount:
			res = Type{Category: schema.CategoryInteger}
		case a.Field == nil:
			v.is.add(ptr(p, "field"), CodeMissingField, string(a.Fn)+" requires a field")
			continue
		default:
			if !v.resolve(a.Field, ptr(p, "field"), v.q.Resource, true) {
				continue
			}
			t, caps := a.Field.res.Type, a.Field.res.Capabilities
			if !aggAllowed(a.Fn, caps) {
				v.is.add(p, CodeAggNotSupported, string(a.Fn)+" is not supported for "+typeName(t)+" fields")
				continue
			}
			res = AggregateType(a.Fn, t)
			v.repeats(a, p)
		}
		v.addOutput(p, a.As, output{typ: res})
	}
}

// repeats warns when a sum or an average takes the same value several times:
// many rows of the query's resource can refer to one row that has it.
// min, max and count_distinct do not change with repetition, and counting a
// related field counts the query's own rows.
func (v *validator) repeats(a *Aggregate, path string) {
	if a.Fn != FuncSum && a.Fn != FuncAvg {
		return
	}
	for _, st := range a.Field.Via {
		rel := v.cat.rels[st.Relationship]
		if st.Direction != Forward || rel.Cardinality == schema.OneToOne {
			continue
		}
		v.warn.add(path, WarnRepeatedValues, string(a.Fn)+" takes "+a.Field.res.Resource+"."+a.Field.res.Column+" once for every row of "+
			v.q.Resource+", so a value that several rows share counts several times; start from "+a.Field.res.Resource+" to count it once")
		return
	}
}

// aggAllowed reports whether fn may be applied to a field with caps.
func aggAllowed(fn Func, caps schema.Capabilities) bool {
	switch fn {
	case FuncCount:
		return true
	case FuncCountDistinct:
		return caps.Filter // needs equality
	case FuncSum, FuncAvg, FuncMin, FuncMax:
		return slices.Contains(caps.Aggregations, schema.Aggregation(fn))
	}
	return false
}

// AggregateType returns the result type of fn applied to a field of type t.
// Sums and averages of integers are exact decimals; count is never NULL;
// every other aggregate is NULL when no non-NULL input exists.
func AggregateType(fn Func, t Type) Type {
	switch fn {
	case FuncCount, FuncCountDistinct:
		return Type{Category: schema.CategoryInteger}
	case FuncSum, FuncAvg:
		c := t.Category
		if c == schema.CategoryInteger {
			c = schema.CategoryDecimal
		}
		return Type{Category: c, Nullable: true}
	default: // min, max
		return Type{Category: t.Category, Enum: t.Enum, Nullable: true}
	}
}

func (v *validator) orderBy() {
	agg := v.q.IsAggregate()
	for i := range v.q.OrderBy {
		o := &v.q.OrderBy[i]
		p := ptr("/order_by", i)
		if o.Direction != Asc && o.Direction != Desc {
			v.is.add(ptr(p, "direction"), CodeInvalidValue, "direction must be asc or desc")
		}
		if o.Nulls != NullsFirst && o.Nulls != NullsLast {
			v.is.add(ptr(p, "nulls"), CodeInvalidValue, "nulls must be first or last")
		}
		switch {
		case o.Field != nil && o.Ref != "":
			v.is.add(p, CodeInvalidCombination, "set exactly one of field or ref")
		case o.Field != nil:
			if agg {
				v.is.add(ptr(p, "field"), CodeInvalidCombination,
					"aggregate queries order by output names; use ref")
				continue
			}
			if !v.resolve(o.Field, ptr(p, "field"), v.q.Resource, true) {
				continue
			}
			if !o.Field.res.Capabilities.Sort {
				v.is.add(ptr(p, "field"), CodeOpNotSupported, "cannot sort by a "+typeName(o.Field.res.Type)+" field")
			}
		case o.Ref != "":
			out, ok := v.outputs[o.Ref]
			if !ok {
				v.is.add(ptr(p, "ref"), CodeUnknownRef, "ref "+quote(o.Ref)+" does not name an output of this query")
				continue
			}
			if !schema.CapabilitiesFor(out.typ.Category, out.typ.Array).Sort {
				v.is.add(ptr(p, "ref"), CodeOpNotSupported, "cannot sort by a "+typeName(out.typ)+" output")
			}
		default:
			v.is.add(p, CodeMissingField, "set one of field or ref")
		}
	}
}

// paginationWarning flags offset pagination whose order does not include
// the resource's primary key: rows with equal sort keys may then move
// between pages.
func (v *validator) paginationWarning() {
	q := v.q
	if q.Offset == 0 || len(q.OrderBy) == 0 || q.IsAggregate() || !v.is.ok() {
		return
	}
	ordered := map[string]bool{}
	for _, o := range q.OrderBy {
		f := o.Field
		if o.Ref != "" {
			f = v.outputs[o.Ref].field
		}
		if f != nil && len(f.Via) == 0 {
			ordered[f.Column] = true
		}
	}
	pk := v.cat.resources[q.Resource].PrimaryKey
	if pk != nil && !slices.ContainsFunc(pk.Columns, func(c string) bool { return !ordered[c] }) {
		return
	}
	v.warn.add("/order_by", WarnUnstablePagination,
		"order_by does not include the primary key; rows with equal sort keys may repeat or be skipped across pages")
}

// resolve binds f to a column reachable from base. With toOne, every step
// must be to-one so the field has at most one value per base row.
func (v *validator) resolve(f *FieldRef, path, base string, toOne bool) bool {
	cur, nullable, ok := v.walk(f.Via, ptr(path, "via"), base, toOne)
	if !ok {
		return false
	}
	col := v.cat.columns[cur][f.Column]
	if col == nil {
		v.is.add(ptr(path, "column"), CodeUnknownColumn, "unknown column "+quote(f.Column)+" on "+cur)
		return false
	}
	f.res = &Resolved{
		Resource: cur, Column: col.Name,
		Type:         Type{Category: col.Category, Array: col.Array, Enum: col.Enum, Nullable: col.Nullable || nullable},
		Capabilities: col.Capabilities,
	}
	return true
}

// walk follows steps from base. It reports the resource reached and whether
// a related row may be missing (making reached fields nullable).
func (v *validator) walk(steps []Step, path, base string, toOne bool) (string, bool, bool) {
	cur, nullable := base, false
	if len(steps) > MaxPathHops {
		v.is.add(path, CodeTooComplex, "relationship paths are limited to "+itoa(MaxPathHops)+" steps")
		return "", false, false
	}
	for i, st := range steps {
		sp := ptr(path, i)
		rel := v.cat.rels[st.Relationship]
		if rel == nil {
			v.is.add(ptr(sp, "relationship"), CodeUnknownRel, "unknown relationship "+quote(st.Relationship))
			return "", false, false
		}
		var next string
		var stepToOne, optional bool
		switch st.Direction {
		case Forward:
			if rel.From.Resource != cur {
				v.is.add(sp, CodeInvalidPath, "relationship "+rel.ID+" does not start at "+cur+" in the forward direction")
				return "", false, false
			}
			next, stepToOne = rel.To.Resource, true
			// A declared relationship is not enforced by the database, so its
			// target row may be missing even when the key is NOT NULL.
			optional = rel.Optional || rel.Source != schema.SourceForeignKey
		case Reverse:
			if rel.To.Resource != cur {
				v.is.add(sp, CodeInvalidPath, "relationship "+rel.ID+" does not end at "+cur+" for the reverse direction")
				return "", false, false
			}
			next, stepToOne, optional = rel.From.Resource, rel.Cardinality == schema.OneToOne, true
		default:
			v.is.add(ptr(sp, "direction"), CodeInvalidValue, "direction must be forward or reverse")
			return "", false, false
		}
		if toOne && !stepToOne {
			v.is.add(sp, CodeInvalidPath,
				"fields may only follow to-one relationships; filter through to-many relationships with exists")
			return "", false, false
		}
		cur, nullable = next, nullable || optional
	}
	return cur, nullable, true
}

// pred validates a predicate tree. In where (having=false) leaf operands
// are fields of base; in having they are output names.
func (v *validator) pred(p *Predicate, path, base string, having bool) {
	if p == nil {
		v.is.add(path, CodeMissingField, "predicate is required")
		return
	}
	switch classOf(p.Op) {
	case classLogical:
		if len(p.Args) == 0 {
			v.is.add(ptr(path, "args"), CodeOutOfRange, "must have at least 1 item")
		}
		for i, a := range p.Args {
			v.pred(a, ptr(ptr(path, "args"), i), base, having)
		}
	case classNot:
		v.pred(p.Arg, ptr(path, "arg"), base, having)
	case classExists:
		if having {
			v.is.add(path, CodeInvalidCombination, "exists is only allowed in where")
			return
		}
		if len(p.Path) == 0 {
			v.is.add(ptr(path, "path"), CodeMissingField, "path is required")
			return
		}
		target, _, ok := v.walk(p.Path, ptr(path, "path"), base, false)
		if ok && p.Where != nil {
			v.pred(p.Where, ptr(path, "where"), target, false)
		}
	case classCompare, classIn, classText, classNull:
		v.leaf(p, path, base, having)
	default:
		v.is.add(ptr(path, "op"), CodeUnsupportedOp, "unsupported operator "+quote(string(p.Op)))
	}
}

func (v *validator) leaf(p *Predicate, path, base string, having bool) {
	var t Type
	var caps schema.Capabilities
	switch {
	case p.Field != nil && p.Ref != "":
		v.is.add(path, CodeInvalidCombination, "set exactly one of field or ref")
		return
	case having && p.Field != nil:
		v.is.add(ptr(path, "field"), CodeInvalidCombination, "having compares output names; use ref")
		return
	case !having && p.Ref != "":
		v.is.add(ptr(path, "ref"), CodeInvalidCombination, "ref is only allowed in having and order_by; use field")
		return
	case p.Field != nil:
		if !v.resolve(p.Field, ptr(path, "field"), base, true) {
			return
		}
		t, caps = p.Field.res.Type, p.Field.res.Capabilities
	case p.Ref != "":
		out, ok := v.outputs[p.Ref]
		if !ok {
			v.is.add(ptr(path, "ref"), CodeUnknownRef, "ref "+quote(p.Ref)+" does not name an output of this query")
			return
		}
		t, caps = out.typ, schema.CapabilitiesFor(out.typ.Category, out.typ.Array)
	default:
		v.is.add(path, CodeMissingField, "set one of field or ref")
		return
	}
	if !OperatorAllowed(p.Op, t, caps) {
		v.is.add(ptr(path, "op"), CodeOpNotSupported, "operator "+string(p.Op)+" is not supported for "+typeName(t)+" operands")
		return
	}
	p.operandType = &t
	enumVals := v.cat.enums[t.Enum]
	switch classOf(p.Op) {
	case classCompare:
		if p.Value == nil {
			v.is.add(ptr(path, "value"), CodeMissingField, "value is required")
			return
		}
		if e := typeValue(p.Value, t, enumVals); e != nil {
			v.is.add(ptr(path, "value"), e.code, e.msg)
		}
	case classIn:
		if len(p.Values) == 0 || len(p.Values) > MaxInValues {
			v.is.add(ptr(path, "values"), CodeOutOfRange, "must have between 1 and "+itoa(MaxInValues)+" items")
			return
		}
		seen := map[string]bool{}
		out := p.Values[:0]
		for i := range p.Values {
			val := p.Values[i]
			vp := ptr(ptr(path, "values"), i)
			if val.kind == kindRelative {
				v.is.add(vp, CodeInvalidValue, "relative values are only allowed with eq, ne, lt, lte, gt and gte")
				continue
			}
			if e := typeValue(&val, t, enumVals); e != nil {
				v.is.add(vp, e.code, e.msg)
				continue
			}
			key := val.Kind() + ":" + val.text
			if val.kind == kindBool {
				key = val.Kind() + ":" + map[bool]string{true: "t", false: "f"}[val.b]
			}
			if !seen[key] {
				seen[key] = true
				out = append(out, val)
			}
		}
		p.Values = out
	case classText:
		if p.Value == nil || p.Value.kind != kindString {
			v.is.add(ptr(path, "value"), CodeTypeMismatch, "match text must be a string")
		}
	}
	if t.Category == schema.CategoryFloat && (p.Op == OpEq || p.Op == OpNe || p.Op == OpIn || p.Op == OpNotIn) {
		v.warn.add(path, WarnFloatEquality, "equality on floating-point values is inexact; prefer a range")
	}
}

func typeName(t Type) string {
	if t.Array {
		return string(t.Category) + " array"
	}
	return string(t.Category)
}
