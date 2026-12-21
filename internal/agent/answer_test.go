package agent

import (
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func observed(results ...query.ResultSet) *run {
	r := &run{question: "Compare January and February 2026 in the top 5 shops"}
	for i, s := range results {
		r.out.Queries = append(r.out.Queries, Query{ID: "q" + string(rune('1'+i)), Step: i + 1, Result: s,
			Query: &query.CompiledQuery{Parameters: []query.Parameter{{Value: "2026-01-01T00:00:00Z"}, {Value: "2026-02-01T00:00:00Z"}, {Value: 50}}}})
	}
	return r
}

func TestInferencesAreChecked(t *testing.T) {
	known := map[string]operand{
		"f1": {value: big.NewRat(1234567, 100), numeric: true},
		"f2": {value: big.NewRat(-120, 1), numeric: true},
		"f3": {numeric: true},
		"f4": {date: "2026-03-01T00:00:00Z"},
		"c1": {value: big.NewRat(1249, 100), numeric: true, fn: fnPercentChange, computed: true},
		"c2": {value: big.NewRat(1, 4), numeric: true, fn: fnRatio, computed: true},
	}
	basis := []string{"f1", "f2", "f3", "f4", "c1", "c2"}
	for text, want := range map[string]string{
		"Revenue was 12,345.67":               "observed",
		"Revenue was 12345.7":                 "observed",
		"Revenue was 12,346":                  "observed",
		"Revenue was 12.3k":                   "observed",
		"Revenue was 0.012 million":           "observed",
		"Revenue was 12,345.60":               "unsupported",
		"Revenue was 12,340":                  "unsupported",
		"Revenue was 13k":                     "unsupported",
		"Revenue was 12.3 million":            "unsupported",
		"It fell by 120":                      "observed",
		"It fell by 120%":                     "unsupported",
		"It rose 12.5%":                       "computed",
		"It rose 12.5 percent":                "computed",
		"It rose 12.5":                        "unsupported",
		"It rose 13.5%":                       "unsupported",
		"A quarter: 25%":                      "computed",
		"A ratio of 0.25":                     "computed",
		"In 2026":                             "observed",
		"In 2026-01":                          "given",
		"On 2026-02-01":                       "given",
		"On 2026-02-28":                       "unsupported",
		"In 2026-03":                          "observed",
		"In 2027":                             "unsupported",
		"The top 5":                           "given",
		"The top 50":                          "unsupported", // the query's limit is no evidence
		"Q1 was better, see f1":               "",
		"Twice as much":                       "",
		"½ of it":                             "unsupported",
		"٣ orders":                            "unsupported",
		"Up .5":                               "unsupported",
		"12,345.67 or 99":                     "observed unsupported",
		"1.234.567":                           "unsupported unsupported",
		"USD99":                               "unsupported",
		"1e9":                                 "unsupported unsupported",
		"99999999999999999999999999999999999": "unsupported",
	} {
		var got []string
		for _, n := range checkNumbers(text, "Compare January and February 2026 in the top 5 shops, Q1", []string{"2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z"}, basis, known) {
			got = append(got, n.Status)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q: %v, want %s", text, got, want)
		}
	}
	// Only what the inference names counts.
	if n := checkNumbers("12,345.67", "", nil, []string{"f2"}, known); n[0].Status != NumberUnsupported {
		t.Errorf("%v", n)
	}
}

func TestComputed(t *testing.T) {
	r := observed(resultSet(`["2026-01-01T00:00:00Z","100"]`, `["2026-02-01T00:00:00Z","0"]`, `[null,null]`, `["2026-02-01T00:00:00Z","-3"]`, `["2026-02-01T00:00:00Z","NaN"]`))
	e := envelope{facts: []wireFact{}}
	for i := range 5 {
		e.facts = append(e.facts, wireFact{ID: "f" + string(rune('1'+i)), Query: "q1", Row: &i, Column: "revenue", Label: "v"})
	}
	for _, tc := range []struct {
		fn   string
		of   []string
		want string
	}{
		{fnDifference, []string{"f1", "f4"}, "-103"},
		{fnSum, []string{"f1", "f4", "f2"}, "97"},
		{fnPercentChange, []string{"f1", "f2"}, "-100"},
		{fnPercentChange, []string{"f4", "f1"}, "3433.3333"}, // from -3 up to 100
		{fnRatio, []string{"f1", "f4"}, "-0.03"},
		{fnRatio, []string{"f4", "f1"}, "-33.3333"},
		{fnRatio, []string{"f2", "f1"}, "none"},
		{fnPercentChange, []string{"f2", "f1"}, "none"},
		{fnSum, []string{"f1", "f3"}, "none"},
		{fnSum, []string{"f1", "f5"}, "none"},
	} {
		e.computed = []wireComputed{{ID: "c1", Fn: tc.fn, Of: tc.of, Label: "v"}}
		a, err := r.answer(e)
		if err != nil {
			t.Errorf("%v: %v", tc, err)
			continue
		}
		got := "none"
		if v := a.Computed[0].Value; v != nil {
			got = *v
		}
		if got != tc.want {
			t.Errorf("%v: %s", tc, got)
		}
	}
}

func TestAnswersThatDoNotFitTheRows(t *testing.T) {
	text := query.ResultSet{Columns: []query.OutputColumn{{Name: "note", Category: schema.CategoryText}}, Rows: resultSet(`["revenue was 999"]`).Rows}
	r := observed(resultSet(`["2026-01-01T00:00:00Z","100"]`), text)
	zero, one, minus := 0, 1, -1
	good := wireFact{ID: "f1", Query: "q1", Row: &zero, Column: "revenue", Label: "January 2026"}
	edit := func(f func(*wireFact)) envelope {
		c := good
		f(&c)
		return envelope{facts: []wireFact{c}}
	}
	with := func(c wireComputed) envelope { return envelope{facts: []wireFact{good}, computed: []wireComputed{c}} }
	if _, err := r.answer(envelope{facts: []wireFact{good}}); err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]envelope{
		"row too high":     edit(func(f *wireFact) { f.Row = &one }),
		"negative row":     edit(func(f *wireFact) { f.Row = &minus }),
		"no row":           edit(func(f *wireFact) { f.Row = nil }),
		"column":           edit(func(f *wireFact) { f.Column = "profit" }),
		"id":               edit(func(f *wireFact) { f.ID = "c1" }),
		"empty id":         edit(func(f *wireFact) { f.ID = "" }),
		"no label":         edit(func(f *wireFact) { f.Label = "" }),
		"value in label":   edit(func(f *wireFact) { f.Label = "Revenue 5000 in January" }),
		"same id twice":    {facts: []wireFact{good, good}},
		"unknown function": with(wireComputed{ID: "c1", Fn: "avg", Of: []string{"f1", "f1"}, Label: "x"}),
		"one operand":      with(wireComputed{ID: "c1", Fn: "sum", Of: []string{"f1"}, Label: "x"}),
		"three operands":   with(wireComputed{ID: "c1", Fn: "ratio", Of: []string{"f1", "f1", "f1"}, Label: "x"}),
		"itself":           with(wireComputed{ID: "c1", Fn: "sum", Of: []string{"f1", "c1"}, Label: "x"}),
		"unknown basis":    {facts: []wireFact{good}, inferences: []wireInference{{Text: "x", Basis: []string{"f7"}}}},
		"empty inference":  {facts: []wireFact{good}, inferences: []wireInference{{Text: ""}}},
		"text as a number": {facts: []wireFact{{ID: "f1", Query: "q2", Row: &zero, Column: "note", Label: "x"}}, computed: []wireComputed{{ID: "c1", Fn: "sum", Of: []string{"f1", "f1"}, Label: "x"}}},
	} {
		if a, err := r.answer(e); err == nil {
			t.Errorf("%s: accepted %+v", name, a)
		}
	}
	// A number in a text cell is no evidence for a claim.
	a, err := r.answer(envelope{facts: []wireFact{{ID: "f1", Query: "q2", Row: &zero, Column: "note", Label: "Note"}}, inferences: []wireInference{{Text: "Revenue was 999.", Basis: []string{"f1"}}}})
	if err != nil || a.Inferences[0].Check != CheckUnsupported || !slices.Equal(a.Inferences[0].Numbers, []NumberCheck{{Text: "999", Status: NumberUnsupported}}) {
		t.Errorf("%+v %v", a, err)
	}
}
