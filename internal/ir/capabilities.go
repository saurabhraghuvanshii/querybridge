package ir

import (
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// orderedCategory reports whether lt/lte/gt/gte are defined for c. Text is
// excluded because its order depends on the database collation; enums are
// excluded because their order is declaration order, which end users do not
// expect. Both can still be sorted.
func orderedCategory(c schema.Category) bool {
	switch c {
	case schema.CategoryInteger, schema.CategoryDecimal, schema.CategoryFloat,
		schema.CategoryDate, schema.CategoryTimestamp, schema.CategoryTimestampTZ,
		schema.CategoryTime, schema.CategoryInterval:
		return true
	}
	return false
}

// OperatorAllowed reports whether leaf operator op may be applied to an
// operand of type t with capabilities caps (from the registry). Null checks
// apply to every operand; everything else requires the filter capability,
// which the registry denies for arrays, json, binary and other types.
func OperatorAllowed(op Op, t Type, caps schema.Capabilities) bool {
	switch classOf(op) {
	case classNull:
		return true
	case classCompare:
		if !caps.Filter {
			return false
		}
		if op == OpEq || op == OpNe {
			return true
		}
		return orderedCategory(t.Category)
	case classIn:
		return caps.Filter
	case classText:
		return caps.Filter && t.Category == schema.CategoryText
	}
	return false
}

// LeafOperators returns the leaf operators supported for a column of
// category c (array=false), in documentation order. It is the IR half of
// the capability model; the registry half is schema.CapabilitiesFor.
func LeafOperators(c schema.Category, array bool) []Op {
	t := Type{Category: c, Array: array}
	caps := schema.CapabilitiesFor(c, array)
	var out []Op
	for _, op := range AllOps() {
		if cl := classOf(op); cl != classLogical && cl != classNot && cl != classExists && OperatorAllowed(op, t, caps) {
			out = append(out, op)
		}
	}
	return out
}

// Aggregates returns the aggregate functions supported for a column of
// category c.
func Aggregates(c schema.Category, array bool) []Func {
	caps := schema.CapabilitiesFor(c, array)
	var out []Func
	for _, fn := range []Func{FuncCount, FuncCountDistinct, FuncSum, FuncAvg, FuncMin, FuncMax} {
		if aggAllowed(fn, caps) {
			out = append(out, fn)
		}
	}
	return out
}
