package adapter

import (
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// IRVersion is the query format of this package, for Manifest.IRVersion. Its
// meaning is specified in docs/ir/README.md.
const IRVersion = ir.Version

type (
	// Query is a validated query. Adapters must not change it.
	Query = ir.Query
	// SelectItem is one output field of a row query.
	SelectItem = ir.SelectItem
	// GroupItem is one group-by field.
	GroupItem = ir.GroupItem
	// Aggregate is one aggregate output. A nil Field counts rows.
	Aggregate = ir.Aggregate
	// OrderItem sorts by a Field or by the output named Ref.
	OrderItem = ir.OrderItem
	// Predicate is a condition tree.
	Predicate = ir.Predicate
	// FieldRef names a column, possibly of a related resource.
	FieldRef = ir.FieldRef
	// Resolved is what validation found out about a FieldRef.
	Resolved = ir.Resolved
	// Step is one relationship step.
	Step = ir.Step
	// Value is a literal. Use Kind, then Text, Bool or Relative.
	Value = ir.Value
	// Relative is a time relative to Request.Now.
	Relative = ir.Relative
	// Type is the type of an operand.
	Type = ir.Type

	// Op is a predicate operator.
	Op = ir.Op
	// Func is an aggregate function.
	Func = ir.Func
	// Unit is a unit of time.
	Unit = ir.Unit
	// Direction is the direction of a Step.
	Direction = ir.Direction
	// SortDirection is ascending or descending.
	SortDirection = ir.SortDirection
	// NullsOrder says where nulls are sorted.
	NullsOrder = ir.NullsOrder

	// Resource is a table, view or collection of the registered schema.
	Resource = schema.Resource
	// Column is a column of a Resource.
	Column = schema.Column
	// Category groups column types by how they can be used.
	Category = schema.Category
)

// Operators. Exact meanings, above all for nulls: docs/ir/README.md.
const (
	OpAnd        = ir.OpAnd
	OpOr         = ir.OpOr
	OpNot        = ir.OpNot
	OpExists     = ir.OpExists
	OpEq         = ir.OpEq
	OpNe         = ir.OpNe
	OpLt         = ir.OpLt
	OpLte        = ir.OpLte
	OpGt         = ir.OpGt
	OpGte        = ir.OpGte
	OpIn         = ir.OpIn
	OpNotIn      = ir.OpNotIn
	OpContains   = ir.OpContains
	OpStartsWith = ir.OpStartsWith
	OpEndsWith   = ir.OpEndsWith
	OpIsNull     = ir.OpIsNull
	OpIsNotNull  = ir.OpIsNotNull
)

// Aggregate functions.
const (
	FuncCount         = ir.FuncCount
	FuncCountDistinct = ir.FuncCountDistinct
	FuncSum           = ir.FuncSum
	FuncAvg           = ir.FuncAvg
	FuncMin           = ir.FuncMin
	FuncMax           = ir.FuncMax
)

// Units of time.
const (
	UnitMinute  = ir.UnitMinute
	UnitHour    = ir.UnitHour
	UnitDay     = ir.UnitDay
	UnitWeek    = ir.UnitWeek
	UnitMonth   = ir.UnitMonth
	UnitQuarter = ir.UnitQuarter
	UnitYear    = ir.UnitYear
)

// Directions and orders.
const (
	Forward    = ir.Forward
	Reverse    = ir.Reverse
	Asc        = ir.Asc
	Desc       = ir.Desc
	NullsFirst = ir.NullsFirst
	NullsLast  = ir.NullsLast
)

// Column categories.
const (
	CategoryInteger     = schema.CategoryInteger
	CategoryDecimal     = schema.CategoryDecimal
	CategoryFloat       = schema.CategoryFloat
	CategoryText        = schema.CategoryText
	CategoryBoolean     = schema.CategoryBoolean
	CategoryDate        = schema.CategoryDate
	CategoryTimestamp   = schema.CategoryTimestamp
	CategoryTimestampTZ = schema.CategoryTimestampTZ
	CategoryTime        = schema.CategoryTime
	CategoryInterval    = schema.CategoryInterval
	CategoryUUID        = schema.CategoryUUID
	CategoryJSON        = schema.CategoryJSON
	CategoryEnum        = schema.CategoryEnum
	CategoryBinary      = schema.CategoryBinary
	CategoryOther       = schema.CategoryOther
)
