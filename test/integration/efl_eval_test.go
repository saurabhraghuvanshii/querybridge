//go:build integration

package integration

import (
	"cmp"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/efl"
)

// runEFL parses compiled EFL text and evaluates it over the stored rows. It
// stands in for the enterprise service and is written from the language
// description (docs/adapters/efl.md), sharing only the parser with the
// adapter.
func runEFL(t *testing.T, q *adapter.Compiled, stored map[string][]record) []string {
	t.Helper()
	s, err := efl.Parse(q.Text)
	if err != nil {
		t.Fatal(err)
	}
	e := &eflEval{t: t}
	for _, p := range q.Params {
		e.params = append(e.params, eflValue(t, p))
	}
	var hits []record
	for _, r := range stored[s.Schema+"."+s.Resource] {
		if s.Where == nil || e.cond(s.Where, r) {
			hits = append(hits, r)
		}
	}
	slices.SortStableFunc(hits, func(a, b record) int {
		for _, k := range s.OrderBy {
			x, y := a[k.Field], b[k.Field]
			switch {
			case x == nil && y == nil:
				continue
			case x == nil || y == nil:
				if (x == nil) == k.EmptyFirst {
					return -1
				}
				return 1
			}
			if c := e.compare(x, y); c != 0 {
				if k.Desc {
					return -c
				}
				return c
			}
		}
		return 0
	})
	hits = hits[min(s.Offset, len(hits)):]
	hits = hits[:min(s.Limit, len(hits))]
	var out []string
	for _, r := range hits {
		vals := make([]any, len(s.Show))
		for i, o := range s.Show {
			if o.As != q.Columns[i].Name {
				t.Fatalf("output %d is %q, want %q", i, o.As, q.Columns[i].Name)
			}
			vals[i] = r[o.Field]
		}
		out = append(out, line(vals))
	}
	return out
}

func eflValue(t *testing.T, p adapter.Param) any {
	t.Helper()
	var err error
	var at time.Time
	switch v := p.Value.(type) {
	case int64:
		return new(big.Rat).SetInt64(v)
	case float64, bool:
		return v
	case string:
		switch efl.ParamType(p.Type) {
		case efl.TypeText:
			return v
		case efl.TypeDecimal:
			return rat(t, v)
		case efl.TypeDate:
			at, err = time.Parse(time.DateOnly, v)
		case efl.TypeDatetime:
			at, err = time.Parse(time.RFC3339Nano, v)
		}
		if err == nil && !at.IsZero() {
			return at
		}
	}
	t.Fatalf("bad parameter %+v: %v", p, err)
	return nil
}

type eflEval struct {
	t      *testing.T
	params []any
}

func (e *eflEval) cond(c efl.Cond, r record) bool {
	switch c := c.(type) {
	case *efl.Logic:
		for _, a := range c.Args {
			if e.cond(a, r) == c.Or {
				return c.Or
			}
		}
		return !c.Or
	case *efl.Not:
		return !e.cond(c.Arg, r)
	}
	test := c.(*efl.Test)
	v := r[test.Field]
	if test.Op == efl.IsEmpty {
		return v == nil
	}
	if v == nil {
		return false // every other test is false for an empty field
	}
	if test.Op == efl.IsNotEmpty {
		return true
	}
	if test.Op == efl.In || test.Op == efl.NotIn {
		found := slices.ContainsFunc(test.Params, func(n int) bool { return e.compare(v, e.params[n-1]) == 0 })
		return found == (test.Op == efl.In)
	}
	p := e.params[test.Params[0]-1]
	switch test.Op {
	case efl.Contains:
		return strings.Contains(fold(v), fold(p))
	case efl.StartsWith:
		return strings.HasPrefix(fold(v), fold(p))
	case efl.EndsWith:
		return strings.HasSuffix(fold(v), fold(p))
	}
	n := e.compare(v, p)
	return map[efl.TestOp]bool{efl.Eq: n == 0, efl.Ne: n != 0, efl.Lt: n < 0, efl.Lte: n <= 0, efl.Gt: n > 0, efl.Gte: n >= 0}[test.Op]
}

func fold(v any) string { return strings.ToLower(v.(string)) }

func (e *eflEval) compare(a, b any) int {
	switch x := a.(type) {
	case *big.Rat:
		return x.Cmp(b.(*big.Rat))
	case float64:
		return cmp.Compare(x, b.(float64))
	case string:
		return cmp.Compare(x, b.(string))
	case time.Time:
		return x.Compare(b.(time.Time))
	case bool:
		if x == b.(bool) {
			return 0
		} else if x {
			return 1
		}
		return -1
	}
	e.t.Fatalf("cannot compare %T", a)
	return 0
}
