// Package ir defines qb.ir/v1, the typed intermediate representation of a
// read query, together with its strict parser and its validator.
//
// An IR document names a resource from the schema registry, the fields to
// project (optionally through explicit to-one relationship IDs), a recursive
// typed predicate tree, grouping, aggregates, ordering and pagination. It
// cannot carry SQL, expressions, function calls or tenant/identity fields:
// every operator comes from a closed allowlist, every identifier must
// resolve against the datasource's effective schema, and every literal is
// typed against the column it is compared with. Compilation to a database
// dialect (phase 05) consumes only validated IR.
//
// The semantics (nulls, dates and time zones, decimals, ordering) are
// specified in docs/ir/README.md and ADR 0012; tests in this package pin
// them.
package ir

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Version identifies the IR document format.
const Version = "qb.ir/v1"

// Limits bound the size and complexity of an IR document. They are part of
// the contract: documents exceeding them are rejected, never truncated.
const (
	MaxBytes          = 64 << 10
	MaxJSONDepth      = 64
	MaxJSONNodes      = 5000
	MaxPredicateDepth = 10
	MaxPredicateNodes = 200
	MaxLogicalArgs    = 50
	MaxSelect         = 100
	MaxGroupBy        = 10
	MaxAggregates     = 20
	MaxOrderBy        = 10
	MaxInValues       = 100
	MaxPathHops       = 3
	MaxTextValue      = 1000 // runes
	MaxDecimalDigits  = 100
	MaxLimit          = 1000
	MaxOffset         = 10000
	MaxRelativeAmount = 10000
	MaxIssues         = 50
	MaxTimezoneLen    = 64
)

// DefaultTimezone is used when a document omits "timezone".
const DefaultTimezone = "UTC"

// Query is a qb.ir/v1 document. A Query is either a row query (Select set,
// no GroupBy/Aggregates/Having) or an aggregate query (GroupBy and/or
// Aggregates set, no Select).
type Query struct {
	Version    string       `json:"version"`
	Resource   string       `json:"resource"`
	Select     []SelectItem `json:"select,omitempty"`
	Where      *Predicate   `json:"where,omitempty"`
	GroupBy    []GroupItem  `json:"group_by,omitempty"`
	Aggregates []Aggregate  `json:"aggregates,omitempty"`
	Having     *Predicate   `json:"having,omitempty"`
	OrderBy    []OrderItem  `json:"order_by,omitempty"`
	Limit      int          `json:"limit"`
	Offset     int          `json:"offset,omitempty"`
	Timezone   string       `json:"timezone"`
}

// IsAggregate reports whether q groups or aggregates rows.
func (q *Query) IsAggregate() bool { return len(q.GroupBy) > 0 || len(q.Aggregates) > 0 }

// Direction is the direction a relationship is traversed in.
type Direction string

const (
	// Forward goes from the relationship's "from" resource (which holds the
	// foreign key columns) to its "to" resource. It is always to-one.
	Forward Direction = "forward"
	// Reverse goes from "to" back to "from". It is to-one only for
	// one_to_one relationships.
	Reverse Direction = "reverse"
)

// Step traverses one relationship, identified by its registry ID.
type Step struct {
	Relationship string    `json:"relationship"`
	Direction    Direction `json:"direction"`
}

// FieldRef names a column of the query's resource, or of a resource reached
// through Via (to-one relationship steps).
type FieldRef struct {
	Via    []Step `json:"via,omitempty"`
	Column string `json:"column"`

	res *Resolved
}

// Resolved returns the field's resolution, available after a successful
// Validate.
func (f *FieldRef) Resolved() *Resolved { return f.res }

// SelectItem projects a field in a row query.
type SelectItem struct {
	Field FieldRef `json:"field"`
	As    string   `json:"as,omitempty"`
}

// Unit is a calendar or clock unit, used by group-by buckets and relative
// time values.
type Unit string

const (
	UnitMinute  Unit = "minute"
	UnitHour    Unit = "hour"
	UnitDay     Unit = "day"
	UnitWeek    Unit = "week" // ISO weeks, starting Monday
	UnitMonth   Unit = "month"
	UnitQuarter Unit = "quarter"
	UnitYear    Unit = "year"
)

// GroupItem groups by a field, optionally truncated to a temporal bucket.
type GroupItem struct {
	Field  FieldRef `json:"field"`
	Bucket Unit     `json:"bucket,omitempty"`
	As     string   `json:"as,omitempty"`
}

// Func is an aggregate function.
type Func string

const (
	FuncCount         Func = "count"
	FuncCountDistinct Func = "count_distinct"
	FuncSum           Func = "sum"
	FuncAvg           Func = "avg"
	FuncMin           Func = "min"
	FuncMax           Func = "max"
)

// Aggregate computes Fn over Field (or over rows, for count without a
// field). As is required and names the output.
type Aggregate struct {
	Fn    Func      `json:"fn"`
	Field *FieldRef `json:"field,omitempty"`
	As    string    `json:"as"`
}

// SortDirection orders results.
type SortDirection string

const (
	Asc  SortDirection = "asc"
	Desc SortDirection = "desc"
)

// NullsOrder places NULLs. The default is NullsLast for both directions,
// so ordering does not depend on a database's default.
type NullsOrder string

const (
	NullsFirst NullsOrder = "first"
	NullsLast  NullsOrder = "last"
)

// OrderItem orders by a field (row queries) or by an output name (Ref).
type OrderItem struct {
	Field     *FieldRef     `json:"field,omitempty"`
	Ref       string        `json:"ref,omitempty"`
	Direction SortDirection `json:"direction"`
	Nulls     NullsOrder    `json:"nulls"`
}

// Op is a predicate operator.
type Op string

// Operators. The set is closed: anything else is rejected.
const (
	OpAnd        Op = "and"
	OpOr         Op = "or"
	OpNot        Op = "not"
	OpEq         Op = "eq"
	OpNe         Op = "ne"
	OpLt         Op = "lt"
	OpLte        Op = "lte"
	OpGt         Op = "gt"
	OpGte        Op = "gte"
	OpIn         Op = "in"
	OpNotIn      Op = "not_in"
	OpContains   Op = "contains"
	OpStartsWith Op = "starts_with"
	OpEndsWith   Op = "ends_with"
	OpIsNull     Op = "is_null"
	OpIsNotNull  Op = "is_not_null"
	OpExists     Op = "exists"
)

// AllOps lists every operator in documentation order.
func AllOps() []Op {
	return []Op{OpAnd, OpOr, OpNot, OpEq, OpNe, OpLt, OpLte, OpGt, OpGte, OpIn, OpNotIn,
		OpContains, OpStartsWith, OpEndsWith, OpIsNull, OpIsNotNull, OpExists}
}

// opClass groups operators by shape.
type opClass int

const (
	classUnknown opClass = iota
	classLogical         // and, or: args
	classNot             // not: arg
	classCompare         // eq..gte: operand + value
	classIn              // in, not_in: operand + values
	classText            // contains, starts_with, ends_with: operand + value + case_sensitive
	classNull            // is_null, is_not_null: operand
	classExists          // exists: path + where
)

func classOf(op Op) opClass {
	switch op {
	case OpAnd, OpOr:
		return classLogical
	case OpNot:
		return classNot
	case OpEq, OpNe, OpLt, OpLte, OpGt, OpGte:
		return classCompare
	case OpIn, OpNotIn:
		return classIn
	case OpContains, OpStartsWith, OpEndsWith:
		return classText
	case OpIsNull, OpIsNotNull:
		return classNull
	case OpExists:
		return classExists
	default:
		return classUnknown
	}
}

// Predicate is one node of a recursive, typed boolean expression. Which
// fields are set depends on Op (see classOf); the parser rejects any other
// field for that operator.
//
// Leaf operands are either Field (a column, in where) or Ref (an output name
// of an aggregate query, in having) - never both.
type Predicate struct {
	Op            Op           `json:"op"`
	Args          []*Predicate `json:"args,omitempty"`
	Arg           *Predicate   `json:"arg,omitempty"`
	Field         *FieldRef    `json:"field,omitempty"`
	Ref           string       `json:"ref,omitempty"`
	Value         *Value       `json:"value,omitempty"`
	Values        []Value      `json:"values,omitempty"`
	CaseSensitive bool         `json:"case_sensitive,omitempty"`
	Path          []Step       `json:"path,omitempty"`
	Where         *Predicate   `json:"where,omitempty"`

	// operandType is set by Validate for leaf predicates.
	operandType *Type
}

// OperandType returns the type of a leaf predicate's operand, available
// after a successful Validate.
func (p *Predicate) OperandType() *Type { return p.operandType }

// Marshal returns the canonical JSON encoding of q. After Validate, values
// are canonicalized too, so Marshal(Parse(Marshal(q))) is byte-identical.
func Marshal(q *Query) ([]byte, error) { return json.Marshal(q) }

// Issue is a validation problem (or, in warnings, an advisory note) located
// by a JSON pointer into the IR document.
type Issue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// pathKeys are the keys a path may show in a log.
var pathKeys = map[string]bool{
	"aggregates": true, "amount": true, "arg": true, "args": true, "as": true, "bucket": true, "case_sensitive": true,
	"column": true, "direction": true, "extensions": true, "field": true, "fn": true, "group_by": true, "having": true,
	"limit": true, "nulls": true, "offset": true, "op": true, "order_by": true, "path": true, "ref": true,
	"relationship": true, "relative": true, "resource": true, "select": true, "timezone": true, "unit": true,
	"value": true, "values": true, "version": true, "via": true, "where": true,
}

// LogText returns the code and position without anything the author of the
// document chose: the message, and keys that the IR does not have, become
// part of a path but may be any text.
func (i Issue) LogText() string {
	parts := strings.Split(i.Path, "/")
	for n, p := range parts {
		if _, err := strconv.ParseUint(p, 10, 16); p != "" && err != nil && !pathKeys[p] {
			parts[n] = "?"
		}
	}
	return i.Code + "@" + strings.Join(parts, "/")
}

// Issue codes. They are part of the API contract and documented in
// docs/ir/README.md.
const (
	CodeMalformed          = "malformed_ir"
	CodeTooLarge           = "too_large"
	CodeTooComplex         = "too_complex"
	CodeDuplicateKey       = "duplicate_key"
	CodeUnknownField       = "unknown_field"
	CodeForbiddenField     = "forbidden_field"
	CodeRawExpression      = "raw_expression_rejected"
	CodeMissingField       = "missing_field"
	CodeInvalidType        = "invalid_type"
	CodeInvalidValue       = "invalid_value"
	CodeOutOfRange         = "out_of_range"
	CodeUnsupportedVersion = "unsupported_version"
	CodeUnsupportedOp      = "unsupported_operator"
	CodeUnsupportedExt     = "unsupported_extension"
	CodeUnknownResource    = "unknown_resource"
	CodeUnknownColumn      = "unknown_column"
	CodeUnknownRel         = "unknown_relationship"
	CodeInvalidPath        = "invalid_relationship_path"
	CodeOpNotSupported     = "operator_not_supported"
	CodeAggNotSupported    = "aggregation_not_supported"
	CodeTypeMismatch       = "type_mismatch"
	CodeNullValue          = "null_value_not_allowed"
	CodeDuplicateOutput    = "duplicate_output_name"
	CodeUnknownRef         = "unknown_reference"
	CodeInvalidCombination = "invalid_combination"

	// Warning codes.
	WarnUnstablePagination = "unstable_pagination"
	WarnFloatEquality      = "float_equality"
	WarnRepeatedValues     = "repeated_values"
)

// IssueCodes lists every error code (not warnings), for documentation and
// spec tests.
func IssueCodes() []string {
	return []string{CodeMalformed, CodeTooLarge, CodeTooComplex, CodeDuplicateKey, CodeUnknownField,
		CodeForbiddenField, CodeRawExpression, CodeMissingField, CodeInvalidType, CodeInvalidValue,
		CodeOutOfRange, CodeUnsupportedVersion, CodeUnsupportedOp, CodeUnsupportedExt,
		CodeUnknownResource, CodeUnknownColumn, CodeUnknownRel, CodeInvalidPath, CodeOpNotSupported,
		CodeAggNotSupported, CodeTypeMismatch, CodeNullValue, CodeDuplicateOutput, CodeUnknownRef,
		CodeInvalidCombination}
}

type issues struct{ list []Issue }

func (is *issues) add(path, code, msg string) {
	if len(is.list) < MaxIssues {
		is.list = append(is.list, Issue{Path: path, Code: code, Message: msg})
	}
}

func (is *issues) ok() bool { return len(is.list) == 0 }

var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// ptr appends a JSON pointer token (RFC 6901 escaping) to path.
func ptr(path string, tok any) string {
	switch t := tok.(type) {
	case string:
		return path + "/" + pointerEscaper.Replace(t)
	case int:
		return path + "/" + strconv.Itoa(t)
	default:
		panic("ir: bad pointer token")
	}
}
