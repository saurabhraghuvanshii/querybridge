// Package mongodb compiles validated qb.ir/v1 queries into MongoDB
// aggregation pipelines (MongoDB 5.0 or later). Like internal/pgsql it is a
// pure function and never connects to anything.
//
// Mapping: a resource "shop.orders" is the collection "orders" of the
// database "shop", and a column is the top-level field of the same name.
// The stored BSON types must be those in docs/adapters/mongodb.md; MongoDB
// does not enforce them.
//
// Guarantees (each covered by tests):
//   - Every field and collection name comes from the schema registry. Names
//     MongoDB would interpret ("$..." or the reserved "__qb_" prefix) are
//     refused.
//   - No value appears in the pipeline. Values are the variables $$p1,
//     $$p2, ... of the command's "let", which Bind fills in as literals.
//     Only limit and offset, which MongoDB requires to be constants, are
//     written as numbers.
//   - The IR's two-valued null logic holds. MongoDB orders null and missing
//     fields below every value, so "null < 5" is true there; comparisons for
//     which that matters are guarded.
//   - With a tenant scope, the first stage of the pipeline and of every
//     $lookup restricts the collection to the principal's tenant.
//   - Only read stages are produced; $out, $merge, $function and $where
//     are never emitted.
package mongodb

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

const (
	// Dialect is the dialect name reported with compiled queries.
	Dialect = "mongodb"
	// Version is the MongoDB adapter's version.
	Version = "1.1.0"
	// reserved prefixes fields the pipeline adds to documents.
	reserved = "__qb_"
	// maxDecimalDigits is the precision of BSON Decimal128.
	maxDecimalDigits = 34
)

// Adapter serves "mongodb" datasources.
type Adapter struct{}

// Manifest implements adapter.Adapter. Left out because MongoDB has no type
// or operation with the IR's meaning: dates without a time, timestamps
// without a zone, times, intervals (no BSON type), enum ordering (labels
// would sort alphabetically, not in declaration order), arrays, binary.
func (Adapter) Manifest() adapter.Manifest {
	c := adapter.Capabilities{
		TenantScope: true, RowFilters: true, Rows: true, Aggregates: true, Having: true, OrderBy: true, NullsFirst: true, Offset: true,
		CaseInsensitive: true, CaseSensitive: true,
		Logic:     []ir.Op{ir.OpAnd, ir.OpOr, ir.OpNot, ir.OpExists},
		FieldHops: ir.MaxPathHops, ExistsHops: ir.MaxPathHops,
	}
	for _, cat := range []schema.Category{schema.CategoryInteger, schema.CategoryDecimal, schema.CategoryFloat,
		schema.CategoryText, schema.CategoryBoolean, schema.CategoryTimestampTZ, schema.CategoryEnum} {
		t := adapter.FullSupport(cat)
		if cat == schema.CategoryEnum {
			t.Sort = false
			t.Aggregates = []ir.Func{ir.FuncCount, ir.FuncCountDistinct}
		}
		c.Types = append(c.Types, t)
	}
	return adapter.Manifest{Kind: "mongodb", Version: Version, Interface: adapter.InterfaceVersion,
		IRVersion: ir.Version, Dialect: Dialect, Placeholder: "$$p{n}", Capabilities: c}
}

// Compile implements adapter.Adapter. The text is a JSON object
// {"database", "collection", "pipeline"}; key order is significant.
func (a Adapter) Compile(ctx context.Context, req adapter.Request) (*adapter.Output, error) {
	if err := adapter.Preflight(ctx, a.Manifest(), req); err != nil {
		return nil, err
	}
	c := &compiler{req: req}
	if req.Tenant != nil {
		c.tenant = c.param("string", req.Tenant.Value) // always $$p1
	}
	base := req.Schema.Resource(req.Query.Resource)
	if base == nil {
		return nil, mismatch("/resource", "resource "+req.Query.Resource+" is not in the snapshot")
	}
	if err := checkCollection(base, "/resource"); err != nil {
		return nil, err
	}
	c.database = base.Schema
	stages, err := c.query(req.Query)
	if err != nil {
		return nil, err
	}
	text := render(obj{{"database", base.Schema}, {"collection", base.Name}, {"pipeline", stages}})
	return &adapter.Output{Text: text, Params: c.params}, nil
}

func mismatch(path, msg string) *adapter.Error {
	return &adapter.Error{Path: path, Code: adapter.CodeSchemaMismatch, Message: msg}
}

func notValidated(path, msg string) *adapter.Error {
	return &adapter.Error{Path: path, Code: adapter.CodeNotValidated, Message: msg}
}

func unsupported(path, msg string) *adapter.Error {
	return &adapter.Error{Path: path, Code: adapter.CodeUnsupported, Message: msg}
}

// checkCollection refuses names with a meaning of their own in MongoDB.
func checkCollection(r *schema.Resource, path string) error {
	if strings.Contains(r.Name, "$") || strings.Contains(r.Schema, "$") {
		return unsupported(path, "mongodb datasources do not support collection names containing $")
	}
	return nil
}

// checkName refuses field names MongoDB or this compiler would interpret.
func checkName(name, path string) error {
	if strings.HasPrefix(name, "$") || strings.Contains(name, ".") || strings.HasPrefix(name, reserved) {
		return unsupported(path, "mongodb datasources do not support the field name "+strconv.Quote(name))
	}
	return nil
}

type compiler struct {
	req      adapter.Request
	params   []adapter.Param
	database string
	tenant   string // variable reference for the tenant
	tz       string // variable reference for the time zone, once allocated
	seq      int    // numbers helper fields and $lookup variables
}

// scope is one pipeline: the outer query or a $lookup.
type scope struct {
	resource string
	stages   []any
	byPath   map[string]joined // to-one path key -> embedded document
}

type joined struct{ prefix, resource string }

func (c *compiler) param(typ string, v any) string {
	c.params = append(c.params, adapter.Param{Position: len(c.params) + 1, Type: typ, Value: v})
	return "$$p" + strconv.Itoa(len(c.params))
}

// open starts a pipeline over resource, restricted by conds, the tenant
// and the policy's row filter.
func (c *compiler) open(resource, path string, conds []any) (*scope, error) {
	if err := c.req.Schema.CheckTextTenant(c.req.Tenant, resource, path); err != nil {
		return nil, err
	}
	if t := c.req.Tenant; t != nil {
		if err := checkName(t.Column, path); err != nil {
			return nil, err
		}
		conds = append([]any{op("$eq", "$"+t.Column, c.tenant)}, conds...)
	}
	sc := &scope{resource: resource, byPath: map[string]joined{}}
	if f := c.req.RowFilters[resource]; f != nil {
		e, err := c.pred(f, sc, path, nil)
		if err != nil {
			return nil, err
		}
		if len(sc.stages) > 0 {
			return nil, notValidated(path, "row filters cannot use related resources")
		}
		conds = append(conds, e)
	}
	sc.match(conds)
	return sc, nil
}

func (sc *scope) add(name string, v any) { sc.stages = append(sc.stages, obj{{name, v}}) }

// match keeps documents for which every condition is true.
func (sc *scope) match(conds []any) {
	switch len(conds) {
	case 0:
	case 1:
		sc.add("$match", obj{{"$expr", conds[0]}})
	default:
		sc.add("$match", obj{{"$expr", obj{{"$and", conds}}}})
	}
}

func (c *compiler) query(q *ir.Query) ([]any, error) {
	sc, err := c.open(q.Resource, "/resource", nil)
	if err != nil {
		return nil, err
	}
	if err := c.where(q.Where, sc, "/where"); err != nil {
		return nil, err
	}
	cols, err := adapter.Columns(q)
	if err != nil {
		return nil, err
	}
	for _, col := range cols {
		if err := checkName(col.Name, ""); err != nil {
			return nil, err
		}
	}
	if q.IsAggregate() {
		return c.aggregate(q, sc, cols)
	}

	outputs := map[string]any{}
	project := newProject(cols)
	for i := range q.Select {
		e, err := c.field(&q.Select[i].Field, sc, "/select/"+strconv.Itoa(i)+"/field")
		if err != nil {
			return nil, err
		}
		outputs[cols[i].Name] = e
		project = append(project, kv{cols[i].Name, orNull(e)})
	}
	if _, err := c.page(q, sc, outputs); err != nil {
		return nil, err
	}
	sc.add("$project", project)
	return sc.stages, nil
}

// newProject starts a $project of exactly the given columns. MongoDB
// includes _id unless told otherwise.
func newProject(cols []adapter.Column) obj {
	for _, col := range cols {
		if col.Name == "_id" {
			return obj{}
		}
	}
	return obj{{"_id", 0}}
}

// where filters sc. Conditions on the resource itself run before the
// $lookups the other conditions need, so those see fewer documents.
func (c *compiler) where(p *ir.Predicate, sc *scope, path string) error {
	if p == nil {
		return nil
	}
	type conjunct struct {
		p    *ir.Predicate
		path string
	}
	all := []conjunct{{p, path}}
	if p.Op == ir.OpAnd {
		all = all[:0]
		for i, a := range p.Args {
			all = append(all, conjunct{a, path + "/args/" + strconv.Itoa(i)})
		}
	}
	for _, own := range []bool{true, false} {
		var conds []any
		for _, cj := range all {
			if local(cj.p) != own {
				continue
			}
			e, err := c.pred(cj.p, sc, cj.path, nil)
			if err != nil {
				return err
			}
			conds = append(conds, e)
		}
		sc.match(conds)
	}
	return nil
}

// local reports whether p only uses fields of the resource itself.
func local(p *ir.Predicate) bool {
	if p.Op == ir.OpExists || p.Field != nil && len(p.Field.Via) > 0 {
		return false
	}
	for _, a := range p.Args {
		if !local(a) {
			return false
		}
	}
	return p.Arg == nil || local(p.Arg)
}

func (c *compiler) aggregate(q *ir.Query, sc *scope, cols []adapter.Column) ([]any, error) {
	project := newProject(cols)
	keys := obj{}
	for i := range q.GroupBy {
		g := &q.GroupBy[i]
		e, err := c.field(&g.Field, sc, "/group_by/"+strconv.Itoa(i)+"/field")
		if err != nil {
			return nil, err
		}
		if g.Bucket != "" {
			e = c.bucket(e, g.Bucket)
		}
		k := "g" + strconv.Itoa(i)
		// A missing field and null must form one group.
		keys = append(keys, kv{k, orNull(e)})
		project = append(project, kv{cols[i].Name, "$_id." + k})
	}
	group := obj{{"_id", nil}}
	if len(keys) > 0 {
		group[0].v = keys
	}
	for i := range q.Aggregates {
		a := &q.Aggregates[i]
		acc, result, err := c.accumulate(a, sc, "a"+strconv.Itoa(i), "/aggregates/"+strconv.Itoa(i))
		if err != nil {
			return nil, err
		}
		group = append(group, acc...)
		project = append(project, kv{a.As, result})
	}
	if len(keys) > 0 {
		sc.add("$group", group)
	} else {
		// Aggregates without groups have exactly one result row, even for
		// no input; $group alone would return none.
		sc.add("$facet", obj{{"r", []any{obj{{"$group", group}}}}})
		sc.add("$replaceWith", op("$ifNull", op("$first", "$r"), obj{}))
	}
	sc.add("$project", project)

	outputs := map[string]any{}
	for _, col := range cols {
		outputs[col.Name] = "$" + col.Name
	}
	if q.Having != nil {
		e, err := c.pred(q.Having, sc, "/having", outputs)
		if err != nil {
			return nil, err
		}
		sc.match([]any{e})
	}
	helpers, err := c.page(q, sc, outputs)
	if err != nil {
		return nil, err
	}
	if len(helpers) > 0 {
		sc.add("$unset", helpers)
	}
	return sc.stages, nil
}

// accumulate returns the $group fields for a and the expression that turns
// them into the result.
func (c *compiler) accumulate(a *ir.Aggregate, sc *scope, name, path string) (obj, any, error) {
	ref := "$" + name
	if a.Field == nil {
		if a.Fn != ir.FuncCount {
			return nil, nil, notValidated(path, "aggregate requires a field")
		}
		return obj{{name, op("$sum", 1)}}, op("$ifNull", ref, 0), nil
	}
	e, err := c.field(a.Field, sc, path+"/field")
	if err != nil {
		return nil, nil, err
	}
	num := e
	if c := a.Field.Resolved().Type.Category; c == schema.CategoryInteger || c == schema.CategoryDecimal {
		num = op("$toDecimal", e) // sums of int64 would overflow into doubles
	}
	ones := op("$sum", op("$cond", notNull(e), 1, 0))
	switch a.Fn {
	case ir.FuncCount:
		return obj{{name, ones}}, op("$ifNull", ref, 0), nil
	case ir.FuncCountDistinct:
		return obj{{name, op("$addToSet", op("$cond", notNull(e), e, "$$REMOVE"))}},
			op("$size", op("$ifNull", ref, []any{})), nil
	case ir.FuncSum:
		// $sum of nothing is 0; the IR wants null.
		return obj{{name, op("$sum", num)}, {name + "n", ones}}, op("$cond", op("$gt", ref+"n", 0), ref, nil), nil
	case ir.FuncAvg:
		return obj{{name, op("$avg", num)}}, orNull(ref), nil
	case ir.FuncMin, ir.FuncMax:
		return obj{{name, op("$"+string(a.Fn), e)}}, orNull(ref), nil
	}
	return nil, nil, notValidated(path+"/fn", "unknown aggregate")
}

// page adds sorting, offset and limit and returns the helper fields added.
func (c *compiler) page(q *ir.Query, sc *scope, outputs map[string]any) ([]any, error) {
	var set, sort obj
	var helpers []any
	for i := range q.OrderBy {
		o := &q.OrderBy[i]
		p := "/order_by/" + strconv.Itoa(i)
		var e any
		switch {
		case o.Ref != "":
			var ok bool
			if e, ok = outputs[o.Ref]; !ok {
				return nil, notValidated(p+"/ref", "unknown output")
			}
		case o.Field != nil:
			var err error
			if e, err = c.field(o.Field, sc, p+"/field"); err != nil {
				return nil, err
			}
		default:
			return nil, notValidated(p, "order item has no field or ref")
		}
		dir := 1
		if o.Direction == ir.Desc {
			dir = -1
		}
		name := reserved + "s" + strconv.Itoa(i)
		// MongoDB sorts null first ascending and last descending. The other
		// two combinations need an extra key.
		if last := o.Nulls != ir.NullsFirst; last == (dir == 1) {
			set = append(set, kv{name + "n", op("$cond", notNull(e), 0, 1)})
			sort = append(sort, kv{name + "n", 1 - 2*boolInt(!last)})
			helpers = append(helpers, name+"n")
		}
		set = append(set, kv{name, orNull(e)})
		sort = append(sort, kv{name, dir})
		helpers = append(helpers, name)
	}
	if len(sort) > 0 {
		sc.add("$set", set)
		sc.add("$sort", sort)
	}
	if q.Offset > 0 {
		sc.add("$skip", q.Offset)
	}
	sc.add("$limit", q.Limit)
	return helpers, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// field returns the expression for f in sc, adding a $lookup for each new
// to-one step of its path.
func (c *compiler) field(f *ir.FieldRef, sc *scope, path string) (any, error) {
	res := f.Resolved()
	if res == nil {
		return nil, notValidated(path, "field was not resolved by validation")
	}
	at := joined{prefix: "$", resource: sc.resource}
	key := ""
	for i, st := range f.Via {
		sp := path + "/via/" + strconv.Itoa(i)
		key += st.Relationship + "|" + string(st.Direction) + "/"
		if j, ok := sc.byPath[key]; ok {
			at = j
			continue
		}
		h, err := c.req.Schema.Follow(at.resource, st, sp)
		if err != nil {
			return nil, err
		}
		// MongoDB has no foreign keys, so only a unique key counts.
		if !h.Unique {
			return nil, adapter.UnsafeJoin(h, sp)
		}
		c.seq++
		as := reserved + "j" + strconv.Itoa(c.seq)
		inner, let, err := c.lookup(h, at.prefix, sp)
		if err != nil {
			return nil, err
		}
		sc.add("$lookup", obj{{"from", c.req.Schema.Resource(h.Target).Name}, {"let", let}, {"pipeline", inner.stages}, {"as", as}})
		sc.add("$set", obj{{as, op("$first", "$"+as)}})
		at = joined{prefix: "$" + as + ".", resource: h.Target}
		sc.byPath[key] = at
	}
	if at.resource != res.Resource || !c.req.Schema.HasColumn(at.resource, res.Column) {
		return nil, mismatch(path, "field resolution does not match the snapshot")
	}
	if err := checkName(res.Column, path); err != nil {
		return nil, err
	}
	return at.prefix + res.Column, nil
}

// lookup opens the pipeline of a $lookup along h, starting from the
// document whose fields have the given prefix. As in SQL, null keys match
// nothing.
func (c *compiler) lookup(h adapter.Hop, prefix, path string) (*scope, obj, error) {
	target := c.req.Schema.Resource(h.Target)
	if target.Schema != c.database {
		return nil, nil, unsupported(path, "mongodb datasources do not support relationships between databases")
	}
	if err := checkCollection(target, path); err != nil {
		return nil, nil, err
	}
	var let obj
	var conds []any
	for i := range h.Here {
		for _, name := range []string{h.Here[i], h.There[i]} {
			if err := checkName(name, path); err != nil {
				return nil, nil, err
			}
		}
		v := "l" + strconv.Itoa(c.seq) + "_" + strconv.Itoa(i)
		let = append(let, kv{v, prefix + h.Here[i]})
		conds = append(conds, op("$eq", "$"+h.There[i], "$$"+v), notNull("$$"+v))
	}
	sc, err := c.open(h.Target, path, conds)
	return sc, let, err
}

// exists adds a $lookup that finds at most one matching related document
// and returns the condition that there is one. steps is non-empty.
func (c *compiler) exists(p *ir.Predicate, steps []ir.Step, sc *scope, path string) (any, error) {
	i := len(p.Path) - len(steps)
	sp := path + "/path/" + strconv.Itoa(i)
	h, err := c.req.Schema.Follow(sc.resource, steps[0], sp)
	if err != nil {
		return nil, err
	}
	c.seq++
	as := reserved + "e" + strconv.Itoa(c.seq)
	inner, let, err := c.lookup(h, "$", sp)
	if err != nil {
		return nil, err
	}
	if len(steps) > 1 {
		e, err := c.exists(p, steps[1:], inner, path)
		if err != nil {
			return nil, err
		}
		inner.match([]any{e})
	} else if err := c.where(p.Where, inner, path+"/where"); err != nil {
		return nil, err
	}
	inner.add("$limit", 1)
	inner.add("$project", obj{{"_id", 1}})
	sc.add("$lookup", obj{{"from", c.req.Schema.Resource(h.Target).Name}, {"let", let}, {"pipeline", inner.stages}, {"as", as}})
	return op("$gt", op("$size", "$"+as), 0), nil
}

// pred compiles p to an expression that is always true or false. outputs is
// non-nil in having, where operands are output names.
func (c *compiler) pred(p *ir.Predicate, sc *scope, path string, outputs map[string]any) (any, error) {
	switch p.Op {
	case ir.OpAnd, ir.OpOr:
		args := make([]any, len(p.Args))
		for i, a := range p.Args {
			e, err := c.pred(a, sc, path+"/args/"+strconv.Itoa(i), outputs)
			if err != nil {
				return nil, err
			}
			args[i] = e
		}
		return obj{{"$" + string(p.Op), args}}, nil
	case ir.OpNot:
		e, err := c.pred(p.Arg, sc, path+"/arg", outputs)
		if err != nil {
			return nil, err
		}
		return op("$not", e), nil
	case ir.OpExists:
		if len(p.Path) == 0 {
			return nil, notValidated(path+"/path", "exists requires a path")
		}
		return c.exists(p, p.Path, sc, path)
	}

	t := p.OperandType()
	if t == nil {
		return nil, notValidated(path, "predicate was not type-checked by validation")
	}
	var x any
	switch {
	case outputs != nil && p.Ref != "":
		var ok bool
		if x, ok = outputs[p.Ref]; !ok {
			return nil, notValidated(path+"/ref", "unknown output")
		}
	case outputs == nil && p.Field != nil:
		var err error
		if x, err = c.field(p.Field, sc, path+"/field"); err != nil {
			return nil, err
		}
	default:
		return nil, notValidated(path, "operand does not match context")
	}

	switch p.Op {
	case ir.OpIsNull:
		return op("$not", notNull(x)), nil
	case ir.OpIsNotNull:
		return notNull(x), nil
	case ir.OpEq, ir.OpNe, ir.OpLt, ir.OpLte, ir.OpGt, ir.OpGte:
		v, err := c.value(p.Value, *t, path+"/value")
		if err != nil {
			return nil, err
		}
		e := op("$"+string(p.Op), x, v)
		if p.Op == ir.OpNe || p.Op == ir.OpLt || p.Op == ir.OpLte {
			// These are true for null in MongoDB.
			e = obj{{"$and", []any{notNull(x), e}}}
		}
		return e, nil
	case ir.OpIn, ir.OpNotIn:
		vals := make([]any, len(p.Values))
		for i := range p.Values {
			v, err := c.value(&p.Values[i], *t, path+"/values/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			vals[i] = v
		}
		e := op("$in", x, vals)
		if p.Op == ir.OpNotIn {
			e = obj{{"$and", []any{notNull(x), op("$not", e)}}}
		}
		return e, nil
	case ir.OpContains, ir.OpStartsWith, ir.OpEndsWith:
		if p.Value == nil {
			return nil, notValidated(path+"/value", "missing value")
		}
		pat := escapeRegex(p.Value.Text())
		switch p.Op {
		case ir.OpStartsWith:
			pat = `\A` + pat
		case ir.OpEndsWith:
			pat += `\z`
		}
		m := obj{{"input", x}, {"regex", c.param("string", pat)}}
		if !p.CaseSensitive {
			m = append(m, kv{"options", "i"})
		}
		return obj{{"$regexMatch", m}}, nil // false for null input
	}
	return nil, notValidated(path+"/op", "unsupported operator")
}

// escapeRegex makes s match itself in a PCRE pattern: a backslash before
// any ASCII character that is not a letter or digit is always literal.
func escapeRegex(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// bucket truncates a timestamp in the query's time zone. The unit comes
// from the closed ir.Unit set.
func (c *compiler) bucket(e any, u ir.Unit) any {
	if c.tz == "" {
		c.tz = c.param("string", c.req.Query.Timezone)
	}
	m := obj{{"date", e}, {"unit", string(u)}, {"timezone", c.tz}}
	if u == ir.UnitWeek {
		m = append(m, kv{"startOfWeek", "monday"})
	}
	return obj{{"$dateTrunc", m}}
}

// value binds a literal typed by t.
func (c *compiler) value(v *ir.Value, t ir.Type, path string) (any, error) {
	if v == nil {
		return nil, notValidated(path, "missing value")
	}
	bad := notValidated(path, "value does not match its operand type")
	if r := v.Relative(); r != nil {
		if t.Category != schema.CategoryTimestampTZ {
			return nil, bad
		}
		at, err := adapter.ResolveTime(r, c.req.Query, c.req.Now)
		if err != nil {
			return nil, err
		}
		return c.date(at, path)
	}
	switch t.Category {
	case schema.CategoryInteger:
		n, err := strconv.ParseInt(v.Text(), 10, 64)
		if err != nil || v.Kind() != "number" {
			return nil, bad
		}
		return c.param("long", n), nil
	case schema.CategoryFloat:
		f, err := strconv.ParseFloat(v.Text(), 64)
		if err != nil || v.Kind() != "number" {
			return nil, bad
		}
		return c.param("double", f), nil
	case schema.CategoryBoolean:
		if v.Kind() != "boolean" {
			return nil, bad
		}
		return c.param("bool", v.Bool()), nil
	}
	if v.Kind() != "string" {
		return nil, bad
	}
	switch t.Category {
	case schema.CategoryDecimal:
		digits := strings.TrimLeft(strings.NewReplacer("-", "", ".", "").Replace(v.Text()), "0")
		if len(digits) > maxDecimalDigits {
			return nil, unsupported(path, "mongodb datasources do not support decimals of more than 34 digits")
		}
		return c.param("decimal", v.Text()), nil
	case schema.CategoryText, schema.CategoryEnum:
		return c.param("string", v.Text()), nil
	case schema.CategoryTimestampTZ:
		at, err := time.Parse(time.RFC3339Nano, v.Text())
		if err != nil {
			return nil, bad
		}
		return c.date(at, path)
	}
	return nil, unsupported(path, "mongodb datasources do not support "+string(t.Category)+" values")
}

// date binds an instant. BSON dates have millisecond precision; a finer
// value would silently change the comparison.
func (c *compiler) date(at time.Time, path string) (any, error) {
	if at.Nanosecond()%int(time.Millisecond) != 0 {
		return nil, unsupported(path, "mongodb datasources do not support timestamps finer than a millisecond")
	}
	return c.param("date", at.UTC().Format("2006-01-02T15:04:05.999Z07:00")), nil
}
