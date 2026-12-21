package eval

import (
	"context"
	"strings"
	"testing"
	"time"
)

func rows(cols string, data ...string) Rows {
	r := Rows{Columns: strings.Fields(cols)}
	for _, d := range data {
		r.Rows = append(r.Rows, strings.Fields(d))
	}
	return r
}

func TestSame(t *testing.T) {
	gold := rows("name total", "a 3", "b 2", "c 2")
	for _, tc := range []struct {
		name        string
		got         Rows
		ordered     []string
		same, exact bool
	}{
		{"equal", gold, nil, true, true},
		{"other order of rows", rows("name total", "c 2", "a 3", "b 2"), nil, true, true},
		{"other order when it matters", rows("name total", "c 2", "a 3", "b 2"), []string{"total"}, false, true},
		{"ties may be swapped", rows("name total", "a 3", "c 2", "b 2"), []string{"total"}, true, true},
		{"other names and order of columns", rows("x y", "3 a", "2 b", "2 c"), nil, true, true},
		{"one more column", rows("id name total", "1 a 3", "2 b 2", "3 c 2"), nil, true, false},
		{"column missing", rows("name", "a", "b", "c"), nil, false, false},
		{"values in other rows", rows("name total", "a 2", "b 3", "c 2"), nil, false, true},
		{"row missing", rows("name total", "a 3", "b 2"), nil, false, false},
		{"row twice", rows("name total", "a 3", "b 2", "b 2"), nil, false, true},
		{"empty", Rows{Columns: []string{"name", "total"}}, nil, false, false},
	} {
		same, exact := Same(gold, tc.got, tc.ordered)
		if same != tc.same || same && exact != tc.exact {
			t.Errorf("%s: %v %v", tc.name, same, exact)
		}
	}
	// Two columns with the same values: only one assignment fits the rows.
	if same, _ := Same(rows("a b c", "1 2 x", "2 1 y"), rows("b a c", "2 1 x", "1 2 y"), nil); !same {
		t.Error("the second assignment was not tried")
	}
	if contains(rows("id mail", "1 a", "2 b"), rows("mail", "a", "c")) || !contains(rows("id mail", "1 a", "2 b"), rows("mail", "a", "b")) || contains(rows("a", "1"), Rows{}) {
		t.Error("contains")
	}
}

func TestNumber(t *testing.T) {
	for in, want := range map[string]string{"10.00": "10", "10": "10", "177.1966": "177.2", "0.004": "0", "-0.001": "0", "1e3": "1000", "NaN": "NaN", "-5.50": "-5.5"} {
		if got := number(in, 2); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestStatistics(t *testing.T) {
	// Published example: 15 of 15 gives a lower limit of about 0.796.
	if lo, hi := wilson(1, 15); lo < 0.795 || lo > 0.797 || hi != 1 {
		t.Errorf("wilson(1, 15) = %v, %v", lo, hi)
	}
	if lo, hi := wilson(0.5, 100); lo < 0.403 || lo > 0.405 || hi < 0.595 || hi > 0.597 {
		t.Errorf("wilson(0.5, 100) = %v, %v", lo, hi)
	}
	var s sample
	for range 10 { // ten wordings of one intent are one observation
		s.ok("a", true)
	}
	if m := s.share("x"); m.N != 10 || m.Intents != 1 || m.Low > 0.21 {
		t.Errorf("%+v", m)
	}
	var ds []time.Duration
	for i := 100; i > 0; i-- {
		ds = append(ds, time.Duration(i)*time.Millisecond)
	}
	q := timing("x", ds).Quantiles
	if q[0].MS != 50 || q[1].MS != 95 || q[2].MS != 99 || *q[0].LowMS != 40 || *q[0].HighMS != 61 || q[2].HighMS != nil {
		t.Errorf("%+v", q)
	}
}

func TestOpenAcceptsOnlyTheFixture(t *testing.T) {
	for _, dsn := range []string{"postgres://u:secret@db.example/shop_fixture", "postgres://u:secret@127.0.0.1/production", "postgres://u:secret@localhost/shop_fixture", "postgres://u:sec ret@"} {
		_, err := Open(context.Background(), dsn, nil)
		if err == nil || strings.Contains(err.Error(), "sec") {
			t.Errorf("%s: %v", dsn, err)
		}
	}
}
