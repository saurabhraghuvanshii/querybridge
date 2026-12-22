package retrieval_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func search(t testing.TB, src retrieval.Source, q string) retrieval.Result {
	t.Helper()
	res, err := (&retrieval.Retriever{}).Retrieve(context.Background(), retrieval.Request{Scope: testScope, Schema: src.Schema, Entries: src.Entries, Question: q})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func ids(res retrieval.Result) (all, joined []string) {
	for _, r := range res.Resources {
		all = append(all, r.ID)
		if r.Joined {
			joined = append(joined, r.ID)
		}
	}
	return all, joined
}

func TestExpandAddsBridgesNextToWhatTheyConnect(t *testing.T) {
	src, _ := corpus(t, 0)
	g := graph.New(src.Schema, nil)
	res := retrieval.Result{Resources: []retrieval.Resource{{ID: "sales.customers", Score: 1, Exact: true}, {ID: "catalog.products", Score: .9, Exact: true},
		{ID: "ops.audit_events", Score: .1}}}
	all, joined := ids(retrieval.Expand(g, res, res.Evidence(src.Schema, "customers and the products they purchased", nil)))
	if len(joined) == 0 || slices.Index(all, "sales.order_items") < 0 ||
		slices.Index(all, "sales.order_items") > slices.Index(all, "ops.audit_events") {
		t.Fatalf("bridge missing or behind weaker results: %v", all)
	}
	for _, want := range []string{"sales.customers", "catalog.products", "ops.audit_events"} {
		if !slices.Contains(all, want) || slices.Contains(joined, want) {
			t.Errorf("%s was found by search: all %v joined %v", want, all, joined)
		}
	}
	if len(all) != len(slices.Compact(slices.Sorted(slices.Values(all)))) {
		t.Errorf("duplicates: %v", all)
	}
	if len(res.Resources) != 3 {
		t.Error("input was modified")
	}
}

func TestExpandDoesNotConnectThroughASharedParent(t *testing.T) {
	src, _ := corpus(t, 0)
	g := graph.New(src.Schema, nil)
	res := retrieval.Result{Resources: []retrieval.Resource{{ID: "sales.refunds", Score: 1, Exact: true}, {ID: "warehouse.shipments", Score: 1, Exact: true}}}
	cs := retrieval.Connections(g, res, res.Evidence(src.Schema, "refunds and shipments", nil), func(string) bool { return true })
	if len(cs) != 1 {
		t.Fatalf("%+v", cs)
	}
	if _, ok := cs[0].Paths[0].Join(); ok {
		t.Fatal("refunds and shipments of one order reported as joinable")
	}
	if e := retrieval.Expand(g, retrieval.Result{}, graph.Evidence{}); len(e.Resources) != 0 {
		t.Fatal(e)
	}
}

// keys builds tables with an id and the given foreign keys
// ("table: col,col>target.col,col").
func keys(t *testing.T, tables []string, fks ...string) *schema.Effective {
	t.Helper()
	s := schema.Snapshot{Format: schema.FormatV1}
	col := func(n string) schema.Column {
		return schema.Column{Name: n, Type: "bigint", Category: schema.CategoryInteger}
	}
	for _, n := range tables {
		r := schema.Resource{Schema: "s", Name: n, Kind: schema.KindTable, Columns: []schema.Column{col("id"), col("tenant_id")},
			PrimaryKey: &schema.Key{Name: n + "_pkey", Columns: []string{"id"}}, UniqueKeys: []schema.Key{{Name: n + "_key", Columns: []string{"tenant_id", "id"}}}}
		for _, fk := range fks {
			from, to, _ := strings.Cut(fk, ">")
			if table, c, _ := strings.Cut(from, "."); table == n {
				r.Columns = append(r.Columns, col(c))
				s.Relationships = append(s.Relationships, schema.Relationship{Name: c, Source: schema.SourceForeignKey,
					From: schema.Endpoint{Resource: "s." + n, Columns: []string{"tenant_id", c}}, To: schema.Endpoint{Resource: "s." + to, Columns: []string{"tenant_id", "id"}}})
			}
		}
		s.Resources = append(s.Resources, r)
	}
	if err := schema.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	eff := schema.Merge(s, schema.Overrides{}, 1, 0)
	return &eff
}

func TestTenantColumnIsNoEvidence(t *testing.T) {
	tenant := "tenant_id"
	g := graph.New(keys(t, []string{"reports", "staff"}, "reports.approved_by>staff"), &tenant)
	e := g.Edges("s.reports")[0]
	res := retrieval.Result{}
	if got := res.Evidence(nil, "approved reports", &tenant).Edge(e); got != 1 {
		t.Errorf("the key's only meaningful word was asked for: %v", got)
	}
	if got := res.Evidence(nil, "reports of my tenant", &tenant).Edge(e); got != 0 {
		t.Errorf("%v", got)
	}
}

func TestExpandSkipsAlternativesThatRepeatRows(t *testing.T) {
	// a and b: four safe hops through m, or two through their parent. They
	// rank behind three others, so the parent is not added as a lookup.
	g := graph.New(keys(t, []string{"a", "b", "m", "x", "y", "parent", "u1", "u2", "u3"},
		"m.x_id>x", "x.a_id>a", "m.y_id>y", "y.b_id>b", "a.parent_id>parent", "b.parent_id>parent"), nil)
	var res retrieval.Result
	for _, id := range []string{"s.u1", "s.u2", "s.u3", "s.a", "s.b"} {
		res.Resources = append(res.Resources, retrieval.Resource{ID: id, Score: 1, Exact: id == "s.a" || id == "s.b"})
	}
	cs := retrieval.Connections(g, res, graph.Evidence{}, func(string) bool { return true })
	if len(cs) != 1 || len(cs[0].Paths) != 2 {
		t.Fatalf("test needs both routes as candidates: %+v", cs)
	}
	_, joined := ids(retrieval.Expand(g, res, graph.Evidence{}))
	slices.Sort(joined)
	if !slices.Equal(joined, []string{"s.m", "s.x", "s.y"}) {
		t.Fatalf("joined %v", joined)
	}
}

func TestExpandNeverReachesHiddenTables(t *testing.T) {
	s, o := loadSchema(t, 0)
	r := o.Resources["sales.order_items"]
	r.Hidden = true
	o.Resources["sales.order_items"] = r
	eff := schema.Merge(s, o, 1, 1)
	src := retrieval.Source{Schema: &eff}
	g := graph.New(&eff, nil)
	for _, q := range []string{"customers who bought sneakers", "order items of products", "orders containing products from Nike"} {
		res := search(t, src, q)
		all, _ := ids(retrieval.Expand(g, res, res.Evidence(src.Schema, q, nil)))
		if slices.Contains(all, "sales.order_items") {
			t.Errorf("%q: %v", q, all)
		}
	}
}

func TestConnectionsReportAmbiguity(t *testing.T) {
	src, _ := corpus(t, 0)
	g := graph.New(src.Schema, nil)
	shown := func(string) bool { return true }
	for _, tc := range []struct {
		q         string
		ambiguous bool
		first     string // key column of the first path
	}{
		{"names of staff on expense reports", true, ""},
		{"expense reports approved by which staff", false, "approved_by"},
		{"expense reports per employee staff", false, "employee_id"},
		{"performance reviews and the reviewer staff", false, "reviewer_id"},
	} {
		res := search(t, src, tc.q)
		cs := retrieval.Connections(g, res, res.Evidence(src.Schema, tc.q, nil), shown)
		i := slices.IndexFunc(cs, func(c retrieval.Connection) bool { return c.From == "hr.employees" || c.To == "hr.employees" })
		if i < 0 || len(cs[i].Paths) != 2 || cs[i].Ambiguous != tc.ambiguous {
			t.Errorf("%q: %+v", tc.q, cs)
			continue
		}
		if e := cs[i].Paths[0].Path[0]; tc.first != "" && e.Rel.From.Columns[0] != tc.first {
			t.Errorf("%q: first path uses %s", tc.q, e.Rel.ID)
		}
	}
	// One table and a person: the same question, without naming staff.
	for q, want := range map[string]int{
		"expense reports for Ben Okafor":                     2,
		"Expense reports for ben okafor":                     0, // names in lower case are not recognized
		"expense reports in March":                           0,
		"expense reports approved by Ben Okafor":             0,
		"performance reviews with Ben Okafor":                2, // the table's name says nothing about the reviewer
		"performance reviews written by reviewer Ben Okafor": 0,
	} {
		res := search(t, src, q)
		cs := retrieval.Connections(g, res, res.Evidence(src.Schema, q, nil), shown)
		i := slices.IndexFunc(cs, func(c retrieval.Connection) bool { return c.To == "hr.employees" })
		if want == 0 && i >= 0 || want > 0 && (i < 0 || !cs[i].Ambiguous || len(cs[i].Paths) != want) {
			t.Errorf("%q: %+v", q, cs)
		}
	}
	// Paths through a table the model is not shown are not offered.
	q := "customers and products"
	res := search(t, src, q)
	cs := retrieval.Connections(g, res, res.Evidence(src.Schema, q, nil), func(id string) bool { return id != "catalog.reviews" && id != "sales.order_items" })
	for _, c := range cs {
		for _, p := range c.Paths {
			if slices.Contains(p.Resources(), "catalog.reviews") || slices.Contains(p.Resources(), "sales.order_items") {
				t.Errorf("%v", p.Resources())
			}
		}
	}
}

// BenchmarkGraph is what expansion adds to one question.
func BenchmarkGraph(b *testing.B) {
	for _, distractors := range []int{180, 1949} {
		src, qs := corpus(b, distractors)
		results := make([]retrieval.Result, len(qs))
		for i, q := range qs {
			results[i] = search(b, src, q.Q)
		}
		b.Run(strconv.Itoa(len(src.Schema.Resources))+"_resources", func(b *testing.B) {
			for i := 0; b.Loop(); i++ {
				g := graph.New(src.Schema, nil)
				res := results[i%len(qs)]
				ev := res.Evidence(src.Schema, qs[i%len(qs)].Q, nil)
				res = retrieval.Expand(g, res, ev)
				retrieval.Connections(g, res, ev, func(string) bool { return true })
			}
		})
	}
}
