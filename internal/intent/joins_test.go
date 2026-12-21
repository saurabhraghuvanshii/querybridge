package intent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

type sentJoins struct{ Joins []promptJoin }

func joinsOf(t *testing.T, text string) []promptJoin {
	t.Helper()
	_, body, _ := strings.Cut(text, "\n")
	var got sentJoins
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	return got.Joins
}

func TestJoinRoutesAreSentWithTheQuestion(t *testing.T) {
	for _, mode := range []RetrievalMode{RetrievalAuto, RetrievalAlways} {
		in := withVocabulary(t, fixture(t, "refunds per customer"))
		_, req := generateOne(t, in, func(c *Config) { c.Retrieval.Mode = mode })
		js := slices.DeleteFunc(joinsOf(t, req.Messages[0].Text), func(j promptJoin) bool {
			return j.Between != [2]string{"shop.refunds", "shop.customers"}
		})
		if len(js) != 1 || js[0].Resource != "shop.refunds" || len(js[0].Via) != 1 || len(js[0].Via["shop.customers"]) != 2 || js[0].Ambiguous || js[0].Exists != nil {
			t.Fatalf("%s: %+v", mode, js)
		}
	}
	// Refunds and order lines only share the order: never one joined row.
	in := withVocabulary(t, fixture(t, "refunds and order items"))
	_, req := generateOne(t, in, nil)
	i := slices.IndexFunc(joinsOf(t, req.Messages[0].Text), func(j promptJoin) bool {
		return slices.Contains(j.Between[:], "shop.refunds") && slices.Contains(j.Between[:], "shop.order_items")
	})
	if i < 0 {
		t.Fatal(req.Messages[0].Text)
	}
	if j := joinsOf(t, req.Messages[0].Text)[i]; j.Resource != "" || len(j.Exists) != 2 {
		t.Fatalf("%+v", j)
	}
}

func TestSelectionIncludesConnectingTables(t *testing.T) {
	// Only customers (tier) and products (sku) match; what links them does not.
	in := withVocabulary(t, fixture(t, "loyalty tier and sku"))
	resp, req := generateOne(t, in, func(c *Config) { c.Retrieval.Mode, c.Retrieval.MaxResources = RetrievalAlways, 4 })
	r := resp.Generation.Retrieval
	for _, id := range []string{"shop.orders", "shop.order_items"} {
		if !slices.Contains(r.Joined, id) || !slices.Contains(r.Resources, id) || !strings.Contains(req.System, `"resource":"`+id+`"`) {
			t.Fatalf("%s: %+v", id, r)
		}
	}
	if len(r.Joined) != 2 || len(r.Resources) != 4 {
		t.Fatalf("%+v", r)
	}
}

// Every route offered to the model must pass validation and compile, both
// as a joined aggregate and as an exists filter.
func TestOfferedRoutesCompile(t *testing.T) {
	in := fixture(t, "x")
	g := graph.New(in.Schema, ds.TenantColumn)
	joined, filtered := 0, 0
	for _, a := range in.Schema.Resources {
		for _, b := range in.Schema.Resources {
			for _, p := range g.Paths(a.ID, b.ID, graph.MaxHops, graph.Evidence{}) {
				var doc string
				if j, ok := p.Join(); ok {
					s, _ := json.Marshal(j.ToStart)
					e, _ := json.Marshal(j.ToEnd)
					doc = fmt.Sprintf(`{"version":"qb.ir/v1","resource":%q,"group_by":[{"field":{"via":%s,"column":%q},"as":"a"},{"field":{"via":%s,"column":%q},"as":"b"}],"aggregates":[{"fn":"count","as":"n"}],"limit":10}`,
						j.Base, s, a.PrimaryKey.Columns[0], e, b.PrimaryKey.Columns[0])
					joined++
				} else if len(p.Path) <= ir.MaxPathHops {
					s, _ := json.Marshal(p.Steps())
					doc = fmt.Sprintf(`{"version":"qb.ir/v1","resource":%q,"select":[{"field":{"column":%q}}],"where":{"op":"exists","path":%s},"limit":10}`,
						a.ID, a.PrimaryKey.Columns[0], s)
					filtered++
				} else {
					continue
				}
				if plan, err := in.Check(json.RawMessage(doc)); err != nil || !plan.Valid {
					t.Errorf("%v: %v %+v\n%s", p.Resources(), err, plan.Issues, doc)
				}
			}
		}
	}
	if joined == 0 || filtered == 0 {
		t.Fatalf("%d joined, %d filtered", joined, filtered)
	}
}

// twoKeys adds a second link from orders to customers.
func twoKeys(t *testing.T, question string) query.GenerateInput {
	in := fixture(t, question)
	eff := *in.Schema
	eff.Relationships = slices.Clone(eff.Relationships)
	i := slices.IndexFunc(eff.Relationships, func(r schema.EffectiveRelationship) bool { return r.From.Resource == "shop.orders" })
	second := eff.Relationships[i]
	second.ID, second.Name = "shop.orders.referred_by", "referred_by"
	second.From.Columns = []string{"tenant_id", "id"}
	second.Description = "the customer who referred the buyer"
	eff.Relationships = append(eff.Relationships, second)
	in.Schema = &eff
	return in
}

const byCustomer = `{"version":"qb.ir/v1","resource":"shop.orders","group_by":[{"field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"tier"}}],
  "aggregates":[{"fn":"count","as":"n"}],"where":{"op":"not","arg":{"op":"eq","field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"country"},"value":"US"}},"limit":10}`

func TestAmbiguousJoinIsReported(t *testing.T) {
	for _, tc := range []struct {
		q    string
		warn bool
	}{
		{"orders by loyalty tier", true},           // nothing says which link
		{"orders by customer tier", false},         // customer_id is named
		{"orders by tier of who referred", true},   // the other link fits better
		{"customers who placed the orders", false}, // plural matches too
	} {
		p := &seqProvider{steps: []step{{reply: queryReply(byCustomer)}}}
		e, _ := newEngine(p, nil)
		resp, err := e.Generate(context.Background(), twoKeys(t, tc.q))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, w := range resp.Warnings {
			if w.Code == WarnAmbiguousJoin {
				n++
				if !strings.Contains(w.Message, "shop.orders.referred_by") {
					t.Error(w.Message)
				}
			}
		}
		if (n == 1) != tc.warn || n > 1 {
			t.Errorf("%q: %d warnings, want %v", tc.q, n, tc.warn)
		}
	}
	// One relationship: nothing to report. Exists paths are checked too.
	in := twoKeys(t, "loyalty tier")
	g := graph.New(in.Schema, ds.TenantColumn)
	ev := graph.Evidence{Edge: func(graph.Edge) float64 { return 0 }}
	exists := `{"version":"qb.ir/v1","resource":"shop.customers","select":[{"field":{"column":"id"}}],"where":{"op":"and","args":[{"op":"exists","path":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey","direction":"reverse"}]}]},"limit":5}`
	if ws := joinWarnings(g, ev, json.RawMessage(exists)); len(ws) != 1 {
		t.Errorf("exists: %+v", ws)
	}
	if ws := joinWarnings(graph.New(fixture(t, "").Schema, ds.TenantColumn), ev, json.RawMessage(exists)); len(ws) != 0 {
		t.Errorf("single link: %+v", ws)
	}
}
