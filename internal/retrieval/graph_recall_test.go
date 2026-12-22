package retrieval_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

func joinQuestions(t testing.TB) []question {
	t.Helper()
	raw, err := os.ReadFile("testdata/join_questions.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Questions []question }
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.Questions
}

// TestGraphRecall compares search alone with search plus graph expansion
// at the same number of tables. Synthetic data; run with -v for details.
func TestGraphRecall(t *testing.T) {
	src, general := corpus(t, 180)
	g := graph.New(src.Schema, nil)
	known := map[string]bool{}
	for _, r := range src.Schema.Resources {
		known[r.ID] = true
	}
	joins := joinQuestions(t)
	for _, q := range joins {
		for _, id := range q.Resources {
			if !known[id] {
				t.Fatalf("fixture label %q does not exist", id)
			}
		}
	}
	type score struct {
		tables, complete tally
		bytes            int
	}
	covered := map[string]bool{} // questions search alone answers completely, per k
	run := func(qs []question, split string, k int, expand, details bool) (s score) {
		for _, q := range qs {
			if q.Split != split {
				continue
			}
			res, err := (&retrieval.Retriever{}).Retrieve(context.Background(), retrieval.Request{Scope: testScope, Schema: src.Schema, Entries: src.Entries, Question: q.Q})
			if err != nil {
				t.Fatal(err)
			}
			if expand {
				res = retrieval.Expand(g, res, res.Evidence(src.Schema, q.Q, nil))
			}
			sub := retrieval.Subset(src.Schema, res, k, recallMaxColumns)
			var miss, got []string
			for _, r := range res.Resources[:min(k, len(res.Resources))] {
				got = append(got, r.ID)
			}
			for _, id := range q.Resources {
				ok := slices.Contains(got, id)
				s.tables.add(ok)
				if !ok {
					miss = append(miss, id)
				}
			}
			s.complete.add(len(miss) == 0)
			if key := q.Q + strconv.Itoa(k); !expand {
				covered[key] = len(miss) == 0
			} else if covered[key] && len(miss) > 0 {
				t.Logf("    k=%d: expansion pushed out %s for %q", k, strings.Join(miss, ", "), q.Q)
			}
			if details && len(miss) > 0 {
				t.Logf("    missed %q -> %s (got %s)", q.Q, strings.Join(miss, ", "), strings.Join(got, " "))
			}
			txt, err := intent.RenderSchema(sub, nil)
			if err != nil {
				t.Fatal(err)
			}
			s.bytes += len(txt)
		}
		s.bytes /= s.complete.total
		return s
	}
	for _, set := range []struct {
		name  string
		qs    []question
		floor map[string]int // first measured values at recallK; they catch regressions
	}{{"join", joins, map[string]int{"dev": 14, "heldout": 14}}, {"general", general, map[string]int{"dev": 18, "heldout": 18}}} {
		for _, split := range []string{"dev", "heldout"} {
			for _, k := range []int{4, recallK, 12} {
				base, exp := run(set.qs, split, k, false, false), run(set.qs, split, k, true, k == recallK)
				t.Logf("%-7s %-7s k=%-2d search: tables %.2f (%d/%d) complete %d/%d %d bytes | +graph: tables %.2f (%d/%d) complete %d/%d %d bytes",
					set.name, split, k, base.tables.rate(), base.tables.hit, base.tables.total, base.complete.hit, base.complete.total, base.bytes,
					exp.tables.rate(), exp.tables.hit, exp.tables.total, exp.complete.hit, exp.complete.total, exp.bytes)
				if exp.complete.hit < base.complete.hit || k == recallK && exp.complete.hit < set.floor[split] {
					t.Errorf("%s %s k=%d: graph expansion finds every table for %d questions, search alone %d, floor %d",
						set.name, split, k, exp.complete.hit, base.complete.hit, set.floor[split])
				}
			}
		}
	}
}
