// Package efl implements EFL, the Enterprise Filter Language: a small
// text language for filtering one collection of records, as offered by many
// in-house search and reporting services. It is QueryBridge's worked example
// of a custom DSL and contains everything such an adapter needs: a grammar
// (docs/adapters/efl.md), a parser, a schema validator and a compiler from
// qb.ir/v1.
//
//	FIND shop.orders
//	SHOW id, total_amount AS total
//	WHERE tenant_id = :1 AND (status IN (:2, :3) OR NOT total_amount > :4)
//	ORDER BY placed_at DESC EMPTY LAST
//	LIMIT 50
//
// EFL has no literals. Every value is a numbered parameter bound next to the
// text, so text can never change the meaning of a statement. It has no
// joins, groups or functions; queries that need them are refused.
package efl

import (
	"strconv"
	"strings"
)

// Statement is a parsed EFL statement.
type Statement struct {
	Schema, Resource string
	Show             []Output
	Where            Cond // nil when there is none
	OrderBy          []Key
	Limit, Offset    int
}

// Output is one SHOW item. As equals Field when the text had no AS.
type Output struct{ Field, As string }

// Key is one ORDER BY item.
type Key struct {
	Field      string
	Desc       bool
	EmptyFirst bool
}

// Cond is a condition: *Logic, *Not or *Test.
type Cond interface{ write(b *strings.Builder) }

// Logic is AND or OR over two or more conditions.
type Logic struct {
	Or   bool
	Args []Cond
}

// Not negates a condition.
type Not struct{ Arg Cond }

// TestOp is the operator of a Test.
type TestOp string

// Test operators. Every test except IS EMPTY is false for an empty field.
const (
	Eq         TestOp = "="
	Ne         TestOp = "!="
	Lt         TestOp = "<"
	Lte        TestOp = "<="
	Gt         TestOp = ">"
	Gte        TestOp = ">="
	In         TestOp = "IN"
	NotIn      TestOp = "NOT IN"
	Contains   TestOp = "CONTAINS"
	StartsWith TestOp = "STARTS WITH"
	EndsWith   TestOp = "ENDS WITH"
	IsEmpty    TestOp = "IS EMPTY"
	IsNotEmpty TestOp = "IS NOT EMPTY"
)

// Test compares a field with parameters, given by position.
type Test struct {
	Field  string
	Op     TestOp
	Params []int
}

// String returns the canonical text of s; Parse(s.String()) equals s.
func (s *Statement) String() string {
	var b strings.Builder
	b.WriteString("FIND " + quoteName(s.Schema) + "." + quoteName(s.Resource) + " SHOW ")
	for i, o := range s.Show {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(quoteName(o.Field))
		if o.As != o.Field {
			b.WriteString(" AS " + quoteName(o.As))
		}
	}
	if s.Where != nil {
		b.WriteString(" WHERE ")
		s.Where.write(&b)
	}
	for i, k := range s.OrderBy {
		if i == 0 {
			b.WriteString(" ORDER BY ")
		} else {
			b.WriteString(", ")
		}
		b.WriteString(quoteName(k.Field))
		if k.Desc {
			b.WriteString(" DESC")
		} else {
			b.WriteString(" ASC")
		}
		if k.EmptyFirst {
			b.WriteString(" EMPTY FIRST")
		} else {
			b.WriteString(" EMPTY LAST")
		}
	}
	b.WriteString(" LIMIT " + strconv.Itoa(s.Limit))
	if s.Offset > 0 {
		b.WriteString(" OFFSET " + strconv.Itoa(s.Offset))
	}
	return b.String()
}

func (l *Logic) write(b *strings.Builder) {
	sep := " AND "
	if l.Or {
		sep = " OR "
	}
	for i, a := range l.Args {
		if i > 0 {
			b.WriteString(sep)
		}
		writeOperand(b, a)
	}
}

func (n *Not) write(b *strings.Builder) {
	b.WriteString("NOT ")
	writeOperand(b, n.Arg)
}

// writeOperand parenthesizes nested logic, so the text never relies on
// precedence.
func writeOperand(b *strings.Builder, c Cond) {
	if _, ok := c.(*Logic); ok {
		b.WriteByte('(')
		c.write(b)
		b.WriteByte(')')
		return
	}
	c.write(b)
}

func (t *Test) write(b *strings.Builder) {
	b.WriteString(quoteName(t.Field) + " " + string(t.Op))
	switch t.Op {
	case IsEmpty, IsNotEmpty:
	case In, NotIn:
		b.WriteString(" (")
		for i, p := range t.Params {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(":" + strconv.Itoa(p))
		}
		b.WriteByte(')')
	default:
		b.WriteString(" :" + strconv.Itoa(t.Params[0]))
	}
}

// quoteName writes simple lower-case names bare and everything else in
// backquotes. Keywords are upper case, so a bare name is never a keyword.
func quoteName(s string) string {
	if isBare(s) {
		return s
	}
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

func isBare(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isNameStart(s[i]) && (i == 0 || !isDigit(s[i])) {
			return false
		}
	}
	return s != ""
}

func isNameStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' }
func isDigit(c byte) bool     { return c >= '0' && c <= '9' }
