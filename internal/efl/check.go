package efl

import (
	"fmt"
	"slices"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// ParamType is the type of a bound parameter.
type ParamType string

// Parameter types. Decimals, dates and datetimes are exact text.
const (
	TypeInteger  ParamType = "integer"
	TypeDecimal  ParamType = "decimal"
	TypeFloat    ParamType = "float"
	TypeText     ParamType = "text"
	TypeBoolean  ParamType = "boolean"
	TypeDate     ParamType = "date"
	TypeDatetime ParamType = "datetime"
)

// fieldType describes how EFL sees a column type.
type fieldType struct {
	param    ParamType
	ordered  bool // < <= > >=
	sortable bool
}

// fieldTypes lists the column types EFL can use. Enums are text whose order
// is not declaration order, so they cannot be sorted.
var fieldTypes = map[schema.Category]fieldType{
	schema.CategoryInteger:     {TypeInteger, true, true},
	schema.CategoryDecimal:     {TypeDecimal, true, true},
	schema.CategoryFloat:       {TypeFloat, true, true},
	schema.CategoryText:        {TypeText, false, true},
	schema.CategoryEnum:        {TypeText, false, false},
	schema.CategoryBoolean:     {TypeBoolean, false, true},
	schema.CategoryDate:        {TypeDate, true, true},
	schema.CategoryTimestampTZ: {TypeDatetime, true, true},
}

// CheckError is a statement that is well formed but does not fit the
// resource or the parameters.
type CheckError struct{ Message string }

func (e *CheckError) Error() string { return "efl: " + e.Message }

// Check validates s against the resource it names and the types of the
// bound parameters (params[0] is :1).
func Check(s *Statement, r *schema.Resource, params []ParamType) error {
	k := &checker{r: r, params: params, used: make([]bool, len(params))}
	if s.Schema != r.Schema || s.Resource != r.Name {
		return k.bad("statement is for another resource")
	}
	names := map[string]bool{}
	for _, o := range s.Show {
		if _, err := k.field(o.Field); err != nil {
			return err
		}
		if names[o.As] {
			return k.bad("output %q appears twice", o.As)
		}
		names[o.As] = true
	}
	if s.Where != nil {
		if err := k.cond(s.Where); err != nil {
			return err
		}
	}
	for _, key := range s.OrderBy {
		ft, err := k.field(key.Field)
		if err != nil {
			return err
		}
		if !ft.sortable {
			return k.bad("field %q cannot be sorted", key.Field)
		}
	}
	if i := slices.Index(k.used, false); i >= 0 {
		return k.bad("parameter :%d is not used", i+1)
	}
	return nil
}

type checker struct {
	r      *schema.Resource
	params []ParamType
	used   []bool
}

func (*checker) bad(format string, args ...any) error {
	return &CheckError{fmt.Sprintf(format, args...)}
}

func (k *checker) field(name string) (fieldType, error) {
	for _, c := range k.r.Columns {
		if c.Name != name {
			continue
		}
		ft, ok := fieldTypes[c.Category]
		if !ok || c.Array {
			return ft, k.bad("field %q has a type EFL does not support", name)
		}
		return ft, nil
	}
	return fieldType{}, k.bad("unknown field %q", name)
}

func (k *checker) cond(c Cond) error {
	switch c := c.(type) {
	case *Logic:
		for _, a := range c.Args {
			if err := k.cond(a); err != nil {
				return err
			}
		}
		return nil
	case *Not:
		return k.cond(c.Arg)
	case *Test:
		return k.test(c)
	}
	return k.bad("unknown condition %T", c)
}

func (k *checker) test(t *Test) error {
	ft, err := k.field(t.Field)
	if err != nil {
		return err
	}
	switch t.Op {
	case Lt, Lte, Gt, Gte:
		if !ft.ordered {
			return k.bad("%s is not defined for field %q", t.Op, t.Field)
		}
	case Contains, StartsWith, EndsWith:
		if ft.param != TypeText {
			return k.bad("%s is not defined for field %q", t.Op, t.Field)
		}
	}
	for _, n := range t.Params {
		if n < 1 || n > len(k.params) {
			return k.bad("parameter :%d is not bound", n)
		}
		if k.params[n-1] != ft.param {
			return k.bad("parameter :%d is %s but field %q needs %s", n, k.params[n-1], t.Field, ft.param)
		}
		k.used[n-1] = true
	}
	return nil
}
