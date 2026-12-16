package ir

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// nodeKind is the JSON kind of a parsed node.
type nodeKind uint8

const (
	nObject nodeKind = iota + 1
	nArray
	nString
	nNumber
	nBool
	nNull
)

func (k nodeKind) String() string {
	return [...]string{"", "object", "array", "string", "number", "boolean", "null"}[k]
}

// node is a generic JSON value. Objects keep keys in input order.
type node struct {
	kind   nodeKind
	keys   []string
	fields map[string]*node
	items  []*node
	str    string // string content or number literal
	b      bool
}

var (
	errTooDeep  = errors.New("document nests too deeply")
	errTooLarge = errors.New("document has too many values")
)

// dupKeyError reports a repeated object key. encoding/json silently keeps
// the last duplicate, which would let two parsers disagree on a document.
type dupKeyError struct{ path, key string }

func (e *dupKeyError) Error() string { return "duplicate key " + e.key }

// tokenize parses raw strictly into a node tree.
func tokenize(raw []byte) (*node, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	count := 0
	var read func(path string, depth int) (*node, error)
	read = func(path string, depth int) (*node, error) {
		if depth > MaxJSONDepth {
			return nil, errTooDeep
		}
		if count++; count > MaxJSONNodes {
			return nil, errTooLarge
		}
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				n := &node{kind: nObject, fields: map[string]*node{}}
				for dec.More() {
					kt, err := dec.Token()
					if err != nil {
						return nil, err
					}
					key := kt.(string)
					if _, dup := n.fields[key]; dup {
						return nil, &dupKeyError{path: path, key: key}
					}
					child, err := read(ptr(path, key), depth+1)
					if err != nil {
						return nil, err
					}
					n.keys = append(n.keys, key)
					n.fields[key] = child
				}
				if _, err := dec.Token(); err != nil { // '}'
					return nil, err
				}
				return n, nil
			case '[':
				n := &node{kind: nArray}
				for dec.More() {
					child, err := read(ptr(path, len(n.items)), depth+1)
					if err != nil {
						return nil, err
					}
					n.items = append(n.items, child)
				}
				if _, err := dec.Token(); err != nil { // ']'
					return nil, err
				}
				return n, nil
			}
		case string:
			return &node{kind: nString, str: t}, nil
		case json.Number:
			return &node{kind: nNumber, str: t.String()}, nil
		case bool:
			return &node{kind: nBool, b: t}, nil
		case nil:
			return &node{kind: nNull}, nil
		}
		return nil, errors.New("unexpected token")
	}
	root, err := read("", 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the document")
	}
	return root, nil
}

// Parse decodes an IR document strictly. It returns the query (nil when the
// document cannot be read at all) and every structural problem found:
// unknown or forbidden keys, wrong JSON types, unsupported operators,
// missing fields and limit violations. Identifiers, types and capabilities
// are checked by Validate.
func Parse(raw []byte) (*Query, []Issue) {
	var is issues
	if len(raw) > MaxBytes {
		is.add("", CodeTooLarge, "IR documents are limited to 64 KiB")
		return nil, is.list
	}
	if !utf8.Valid(raw) {
		is.add("", CodeMalformed, "IR must be valid UTF-8 JSON")
		return nil, is.list
	}
	root, err := tokenize(raw)
	if err != nil {
		var dup *dupKeyError
		switch {
		case errors.As(err, &dup):
			is.add(ptr(dup.path, dup.key), CodeDuplicateKey, "keys must not repeat within an object")
		case errors.Is(err, errTooDeep), errors.Is(err, errTooLarge):
			is.add("", CodeTooComplex, err.Error())
		default:
			is.add("", CodeMalformed, "IR must be a single JSON object")
		}
		return nil, is.list
	}
	b := builder{is: &is}
	q := b.query(root)
	return q, is.list
}

// rawExpressionKeys are keys that would smuggle query text or expressions
// into a plan. They get a dedicated code so attempts are easy to spot.
var rawExpressionKeys = map[string]bool{
	"sql": true, "raw": true, "raw_sql": true, "expression": true, "expr": true,
	"query": true, "statement": true, "function": true, "func": true, "fragment": true,
	"template": true, "formula": true, "script": true, "where_sql": true,
}

// identityKeys are derived from authentication and may never be supplied.
var identityKeys = map[string]bool{
	"tenant": true, "tenant_id": true, "subject": true, "principal": true,
	"roles": true, "user": true, "application": true,
}

type builder struct {
	is        *issues
	predNodes int
}

// object checks that n is an object whose keys are all in allowed.
func (b *builder) object(n *node, path string, allowed ...string) bool {
	if n.kind != nObject {
		b.is.add(path, CodeInvalidType, "expected an object")
		return false
	}
	for _, k := range n.keys {
		if slices.Contains(allowed, k) {
			continue
		}
		kp := ptr(path, k)
		lk := strings.ToLower(k)
		switch {
		case rawExpressionKeys[lk]:
			b.is.add(kp, CodeRawExpression, "raw query text and expressions are not part of the IR")
		case identityKeys[lk]:
			b.is.add(kp, CodeForbiddenField, "tenant and identity are derived from authentication")
		case path == "" && k == "extensions":
			// handled by the caller
		default:
			b.is.add(kp, CodeUnknownField, "unknown field "+quote(k))
		}
	}
	return true
}

func quote(s string) string {
	if utf8.RuneCountInString(s) > 64 {
		s = string([]rune(s)[:64]) + "…"
	}
	q, _ := json.Marshal(s)
	return string(q)
}

func (b *builder) require(n *node, path string, keys ...string) bool {
	ok := true
	for _, k := range keys {
		if _, has := n.fields[k]; !has {
			b.is.add(ptr(path, k), CodeMissingField, k+" is required")
			ok = false
		}
	}
	return ok
}

func (b *builder) str(n *node, path string) (string, bool) {
	if n.kind != nString {
		b.is.add(path, CodeInvalidType, "expected a string")
		return "", false
	}
	return n.str, true
}

func (b *builder) boolean(n *node, path string) (bool, bool) {
	if n.kind != nBool {
		b.is.add(path, CodeInvalidType, "expected true or false")
		return false, false
	}
	return n.b, true
}

func (b *builder) integer(n *node, path string, lo, hi int) (int, bool) {
	if n.kind != nNumber || !reInteger.MatchString(n.str) {
		b.is.add(path, CodeInvalidType, "expected an integer")
		return 0, false
	}
	if len(n.str) > 12 {
		b.is.add(path, CodeOutOfRange, "must be between "+itoa(lo)+" and "+itoa(hi))
		return 0, false
	}
	v := atoi(n.str)
	if v < lo || v > hi {
		b.is.add(path, CodeOutOfRange, "must be between "+itoa(lo)+" and "+itoa(hi))
		return 0, false
	}
	return v, true
}

func (b *builder) array(n *node, path string, lo, hi int) bool {
	if n.kind != nArray {
		b.is.add(path, CodeInvalidType, "expected an array")
		return false
	}
	if len(n.items) < lo || len(n.items) > hi {
		b.is.add(path, CodeOutOfRange, "must have between "+itoa(lo)+" and "+itoa(hi)+" items")
		return false
	}
	return true
}

func (b *builder) query(n *node) *Query {
	if n.kind != nObject {
		b.is.add("", CodeMalformed, "IR must be a JSON object")
		return nil
	}
	// Check the version first: a different version has a different shape,
	// so reporting its fields as unknown would only mislead.
	vn, ok := n.fields["version"]
	if !ok {
		b.is.add("/version", CodeMissingField, "version is required and must be "+quote(Version))
		return nil
	}
	if vn.kind != nString || vn.str != Version {
		b.is.add("/version", CodeUnsupportedVersion, "version must be "+quote(Version))
		return nil
	}
	b.object(n, "", "version", "resource", "select", "where", "group_by", "aggregates",
		"having", "order_by", "limit", "offset", "timezone")
	if ext, has := n.fields["extensions"]; has {
		if ext.kind != nObject {
			b.is.add("/extensions", CodeInvalidType, "expected an object")
		}
		for _, k := range ext.keys {
			b.is.add(ptr("/extensions", k), CodeUnsupportedExt, "extension "+quote(k)+" is not supported by this gateway")
		}
	}
	b.require(n, "", "resource", "limit")
	q := &Query{Version: Version, Timezone: DefaultTimezone}
	if rn, has := n.fields["resource"]; has {
		q.Resource, _ = b.str(rn, "/resource")
	}
	if sn, has := n.fields["select"]; has && b.array(sn, "/select", 1, MaxSelect) {
		for i, it := range sn.items {
			p := ptr("/select", i)
			if !b.object(it, p, "field", "as") || !b.require(it, p, "field") {
				continue
			}
			s := SelectItem{}
			b.field(it.fields["field"], ptr(p, "field"), &s.Field)
			s.As = b.alias(it, p)
			q.Select = append(q.Select, s)
		}
	}
	if wn, has := n.fields["where"]; has {
		q.Where = b.predicate(wn, "/where", 1)
	}
	if gn, has := n.fields["group_by"]; has && b.array(gn, "/group_by", 1, MaxGroupBy) {
		for i, it := range gn.items {
			p := ptr("/group_by", i)
			if !b.object(it, p, "field", "bucket", "as") || !b.require(it, p, "field") {
				continue
			}
			g := GroupItem{}
			b.field(it.fields["field"], ptr(p, "field"), &g.Field)
			if bn, has := it.fields["bucket"]; has {
				if s, ok := b.str(bn, ptr(p, "bucket")); ok {
					if u := Unit(s); u == UnitMinute || !validUnit(u) {
						b.is.add(ptr(p, "bucket"), CodeInvalidValue, "bucket must be hour, day, week, month, quarter or year")
					} else {
						g.Bucket = u
					}
				}
			}
			g.As = b.alias(it, p)
			q.GroupBy = append(q.GroupBy, g)
		}
	}
	if an, has := n.fields["aggregates"]; has && b.array(an, "/aggregates", 1, MaxAggregates) {
		for i, it := range an.items {
			p := ptr("/aggregates", i)
			if !b.object(it, p, "fn", "field", "as") || !b.require(it, p, "fn", "as") {
				continue
			}
			a := Aggregate{}
			if s, ok := b.str(it.fields["fn"], ptr(p, "fn")); ok {
				switch f := Func(s); f {
				case FuncCount, FuncCountDistinct, FuncSum, FuncAvg, FuncMin, FuncMax:
					a.Fn = f
				default:
					b.is.add(ptr(p, "fn"), CodeUnsupportedOp, "fn must be one of count, count_distinct, sum, avg, min, max")
				}
			}
			if fn, has := it.fields["field"]; has {
				a.Field = &FieldRef{}
				b.field(fn, ptr(p, "field"), a.Field)
			} else if a.Fn != "" && a.Fn != FuncCount {
				b.is.add(ptr(p, "field"), CodeMissingField, string(a.Fn)+" requires a field")
			}
			a.As = b.alias(it, p)
			q.Aggregates = append(q.Aggregates, a)
		}
	}
	if hn, has := n.fields["having"]; has {
		q.Having = b.predicate(hn, "/having", 1)
	}
	if on, has := n.fields["order_by"]; has && b.array(on, "/order_by", 1, MaxOrderBy) {
		for i, it := range on.items {
			p := ptr("/order_by", i)
			if !b.object(it, p, "field", "ref", "direction", "nulls") {
				continue
			}
			o := OrderItem{Direction: Asc, Nulls: NullsLast}
			o.Field, o.Ref = b.operand(it, p)
			if dn, has := it.fields["direction"]; has {
				if s, ok := b.str(dn, ptr(p, "direction")); ok {
					if d := SortDirection(s); d == Asc || d == Desc {
						o.Direction = d
					} else {
						b.is.add(ptr(p, "direction"), CodeInvalidValue, "direction must be asc or desc")
					}
				}
			}
			if nn, has := it.fields["nulls"]; has {
				if s, ok := b.str(nn, ptr(p, "nulls")); ok {
					if v := NullsOrder(s); v == NullsFirst || v == NullsLast {
						o.Nulls = v
					} else {
						b.is.add(ptr(p, "nulls"), CodeInvalidValue, "nulls must be first or last")
					}
				}
			}
			q.OrderBy = append(q.OrderBy, o)
		}
	}
	if ln, has := n.fields["limit"]; has {
		q.Limit, _ = b.integer(ln, "/limit", 1, MaxLimit)
	}
	if on, has := n.fields["offset"]; has {
		q.Offset, _ = b.integer(on, "/offset", 0, MaxOffset)
	}
	if tn, has := n.fields["timezone"]; has {
		if s, ok := b.str(tn, "/timezone"); ok {
			if _, err := LoadTimezone(s); err != nil {
				b.is.add("/timezone", CodeInvalidValue, err.Error())
			} else {
				q.Timezone = s
			}
		}
	}
	return q
}

// alias reads an optional "as".
func (b *builder) alias(n *node, path string) string {
	an, has := n.fields["as"]
	if !has {
		return ""
	}
	s, ok := b.str(an, ptr(path, "as"))
	if !ok {
		return ""
	}
	if !validAlias(s) {
		b.is.add(ptr(path, "as"), CodeInvalidValue, "as must match ^[a-z_][a-z0-9_]{0,62}$")
		return ""
	}
	return s
}

func validAlias(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i, r := range s {
		ok := r == '_' || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// operand reads exactly one of "field" or "ref".
func (b *builder) operand(n *node, path string) (*FieldRef, string) {
	fn, hasField := n.fields["field"]
	rn, hasRef := n.fields["ref"]
	switch {
	case hasField && hasRef:
		b.is.add(path, CodeInvalidCombination, "set exactly one of field or ref")
	case hasField:
		f := &FieldRef{}
		b.field(fn, ptr(path, "field"), f)
		return f, ""
	case hasRef:
		if s, ok := b.str(rn, ptr(path, "ref")); ok {
			if s == "" {
				b.is.add(ptr(path, "ref"), CodeInvalidValue, "ref must name an output")
			}
			return nil, s
		}
	default:
		b.is.add(path, CodeMissingField, "set one of field or ref")
	}
	return nil, ""
}

func (b *builder) field(n *node, path string, f *FieldRef) {
	if !b.object(n, path, "column", "via") || !b.require(n, path, "column") {
		return
	}
	if s, ok := b.str(n.fields["column"], ptr(path, "column")); ok {
		f.Column = s
	}
	if vn, has := n.fields["via"]; has {
		f.Via = b.steps(vn, ptr(path, "via"), 0)
	}
}

func (b *builder) steps(n *node, path string, lo int) []Step {
	if !b.array(n, path, lo, MaxPathHops) {
		return nil
	}
	out := make([]Step, 0, len(n.items))
	for i, it := range n.items {
		p := ptr(path, i)
		if !b.object(it, p, "relationship", "direction") || !b.require(it, p, "relationship") {
			continue
		}
		s := Step{Direction: Forward}
		s.Relationship, _ = b.str(it.fields["relationship"], ptr(p, "relationship"))
		if dn, has := it.fields["direction"]; has {
			if d, ok := b.str(dn, ptr(p, "direction")); ok {
				if v := Direction(d); v == Forward || v == Reverse {
					s.Direction = v
				} else {
					b.is.add(ptr(p, "direction"), CodeInvalidValue, "direction must be forward or reverse")
				}
			}
		}
		out = append(out, s)
	}
	return out
}

func (b *builder) predicate(n *node, path string, depth int) *Predicate {
	if depth > MaxPredicateDepth {
		b.is.add(path, CodeTooComplex, "predicates nest more than "+itoa(MaxPredicateDepth)+" levels")
		return nil
	}
	if b.predNodes++; b.predNodes > MaxPredicateNodes {
		if b.predNodes == MaxPredicateNodes+1 {
			b.is.add(path, CodeTooComplex, "predicates have more than "+itoa(MaxPredicateNodes)+" nodes")
		}
		return nil
	}
	if n.kind != nObject {
		b.is.add(path, CodeInvalidType, "expected a predicate object")
		return nil
	}
	on, has := n.fields["op"]
	if !has {
		b.is.add(ptr(path, "op"), CodeMissingField, "op is required")
		b.object(n, path, "op") // still report raw-expression / identity keys
		return nil
	}
	s, ok := b.str(on, ptr(path, "op"))
	if !ok {
		return nil
	}
	p := &Predicate{Op: Op(s)}
	switch classOf(p.Op) {
	case classLogical:
		b.object(n, path, "op", "args")
		if b.require(n, path, "args") && b.array(n.fields["args"], ptr(path, "args"), 1, MaxLogicalArgs) {
			for i, it := range n.fields["args"].items {
				if c := b.predicate(it, ptr(ptr(path, "args"), i), depth+1); c != nil {
					p.Args = append(p.Args, c)
				}
			}
		}
	case classNot:
		b.object(n, path, "op", "arg")
		if b.require(n, path, "arg") {
			p.Arg = b.predicate(n.fields["arg"], ptr(path, "arg"), depth+1)
		}
	case classCompare:
		b.object(n, path, "op", "field", "ref", "value")
		p.Field, p.Ref = b.operand(n, path)
		if b.require(n, path, "value") {
			p.Value = b.value(n.fields["value"], ptr(path, "value"))
		}
	case classIn:
		b.object(n, path, "op", "field", "ref", "values")
		p.Field, p.Ref = b.operand(n, path)
		if b.require(n, path, "values") && b.array(n.fields["values"], ptr(path, "values"), 1, MaxInValues) {
			for i, it := range n.fields["values"].items {
				if it.kind == nObject {
					b.is.add(ptr(ptr(path, "values"), i), CodeInvalidType, "in values must be scalars")
					continue
				}
				if v := b.value(it, ptr(ptr(path, "values"), i)); v != nil {
					p.Values = append(p.Values, *v)
				}
			}
		}
	case classText:
		b.object(n, path, "op", "field", "ref", "value", "case_sensitive")
		p.Field, p.Ref = b.operand(n, path)
		if b.require(n, path, "value") {
			if s, ok := b.str(n.fields["value"], ptr(path, "value")); ok {
				if s == "" {
					b.is.add(ptr(path, "value"), CodeInvalidValue, "match text must not be empty")
				} else if msg := checkText(s); msg != "" {
					b.is.add(ptr(path, "value"), CodeInvalidValue, msg)
				} else {
					v := StringValue(s)
					p.Value = &v
				}
			}
		}
		if cn, has := n.fields["case_sensitive"]; has {
			p.CaseSensitive, _ = b.boolean(cn, ptr(path, "case_sensitive"))
		}
	case classNull:
		b.object(n, path, "op", "field", "ref")
		p.Field, p.Ref = b.operand(n, path)
	case classExists:
		b.object(n, path, "op", "path", "where")
		if b.require(n, path, "path") {
			p.Path = b.steps(n.fields["path"], ptr(path, "path"), 1)
		}
		if wn, has := n.fields["where"]; has {
			p.Where = b.predicate(wn, ptr(path, "where"), depth+1)
		}
	default:
		b.is.add(ptr(path, "op"), CodeUnsupportedOp, "unsupported operator "+quote(s))
		b.object(n, path, "op", "args", "arg", "field", "ref", "value", "values", "case_sensitive", "path", "where")
		return nil
	}
	return p
}

func (b *builder) value(n *node, path string) *Value {
	switch n.kind {
	case nString:
		v := StringValue(n.str)
		return &v
	case nNumber:
		v := NumberValue(n.str)
		return &v
	case nBool:
		v := BoolValue(n.b)
		return &v
	case nNull:
		b.is.add(path, CodeNullValue, "null is not a value; use is_null or is_not_null")
	case nObject:
		if !b.object(n, path, "relative") || !b.require(n, path, "relative") {
			return nil
		}
		rn := n.fields["relative"]
		rp := ptr(path, "relative")
		if !b.object(rn, rp, "unit", "amount") || !b.require(rn, rp, "unit", "amount") {
			return nil
		}
		r := Relative{}
		if s, ok := b.str(rn.fields["unit"], ptr(rp, "unit")); ok {
			if !validUnit(Unit(s)) {
				b.is.add(ptr(rp, "unit"), CodeInvalidValue, "unit must be minute, hour, day, week, month, quarter or year")
				return nil
			}
			r.Unit = Unit(s)
		}
		amt, ok := b.integer(rn.fields["amount"], ptr(rp, "amount"), -MaxRelativeAmount, MaxRelativeAmount)
		if !ok || r.Unit == "" {
			return nil
		}
		r.Amount = amt
		v := RelativeValue(r)
		return &v
	default:
		b.is.add(path, CodeInvalidType, "expected a string, number, boolean or relative time")
	}
	return nil
}

func itoa(i int) string { return strconv.Itoa(i) }

// atoi converts a string already matched by reInteger and length-checked.
func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
