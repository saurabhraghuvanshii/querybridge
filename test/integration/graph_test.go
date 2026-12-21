//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgsql"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func liveGraph(t *testing.T) (*schema.Effective, *graph.Graph) {
	t.Helper()
	eff := schema.Merge(discover(t, mustEnv(t, envReadonlyDSN), "shop"), schema.Overrides{}, 1, 0)
	col := "tenant_id"
	return &eff, graph.New(&eff, &col)
}

func steps(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every route the graph calls joinable is executed: the joined query must
// see each row of the base table exactly once.
func TestJoinRoutesNeverRepeatRows(t *testing.T) {
	eff, g := liveGraph(t)
	lc, tx := newLiveCompiler(t), readonlyConn(t)
	n := 0
	for _, a := range eff.Resources {
		for _, b := range eff.Resources {
			for _, p := range g.Paths(a.ID, b.ID, graph.MaxHops, graph.Evidence{}) {
				j, ok := p.Join()
				if !ok {
					continue
				}
				n++
				c := lc.compile(t, fmt.Sprintf(`{"version":"qb.ir/v1","resource":%q,"aggregates":[{"fn":"count","as":"n"},
				  {"fn":"count","field":{"via":%s,"column":%q},"as":"a"},{"fn":"count","field":{"via":%s,"column":%q},"as":"b"}],"limit":1}`,
					j.Base, steps(t, j.ToStart), a.PrimaryKey.Columns[0], steps(t, j.ToEnd), b.PrimaryKey.Columns[0]), "alpha_outfitters")
				got := rowsOf(t, tx, c.Text, params(c)...)
				i := slices.IndexFunc(eff.Resources, func(r schema.EffectiveResource) bool { return r.ID == j.Base })
				table := pgsql.QuoteIdent(eff.Resources[i].Schema) + "." + pgsql.QuoteIdent(eff.Resources[i].Name)
				want := rowsOf(t, tx, `SELECT count(*), count(*), count(*) FROM `+table+` WHERE tenant_id = 'alpha_outfitters'`)
				if !slices.Equal(got, want) || want[0] == "0 | 0 | 0" {
					t.Errorf("%v via %s: got %v, table has %v", p.Resources(), j.Base, got, want)
				}
			}
		}
	}
	if n < 10 {
		t.Fatalf("only %d joinable routes checked", n)
	}
}

// Customers, orders and refunds: the graph's route gives the right sum, and
// the route it rejects would really have inflated it.
func TestRefundTotalsAreNotInflated(t *testing.T) {
	_, g := liveGraph(t)
	lc, tx := newLiveCompiler(t), readonlyConn(t)
	ps := g.Paths("shop.customers", "shop.refunds", 4, graph.Evidence{})
	if len(ps) != 1 {
		t.Fatalf("%d paths", len(ps))
	}
	j, ok := ps[0].Join()
	if !ok || j.Base != "shop.refunds" || len(j.ToStart) != 2 {
		t.Fatalf("%+v %v", j, ok)
	}
	c := lc.compile(t, `{"version":"qb.ir/v1","resource":"shop.refunds","group_by":[{"field":{"via":`+steps(t, j.ToStart)+`,"column":"tier"}}],
	  "aggregates":[{"fn":"sum","field":{"column":"amount"},"as":"refunded"}],"order_by":[{"ref":"tier"}],"limit":10}`, "alpha_outfitters")
	got := rowsOf(t, tx, c.Text, params(c)...)
	want := rowsOf(t, tx, `SELECT c.tier, sum(r.amount) FROM shop.refunds r JOIN shop.orders o ON o.id = r.order_id
	  JOIN shop.customers c ON c.id = o.customer_id WHERE r.tenant_id = 'alpha_outfitters' GROUP BY c.tier ORDER BY c.tier`)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	ps = g.Paths("shop.refunds", "shop.order_items", 4, graph.Evidence{})
	if len(ps) != 1 {
		t.Fatalf("%d paths", len(ps))
	}
	if j, ok := ps[0].Join(); ok {
		t.Fatalf("refunds and order lines reported as joinable: %+v", j)
	}
	naive := rowsOf(t, tx, `SELECT sum(r.amount) FROM shop.refunds r JOIN shop.order_items i ON i.order_id = r.order_id WHERE r.tenant_id = 'alpha_outfitters'`)
	real := rowsOf(t, tx, `SELECT sum(amount) FROM shop.refunds WHERE tenant_id = 'alpha_outfitters'`)
	if slices.Equal(naive, real) {
		t.Fatalf("fixture does not show the fan-out: both %v", real)
	}
	t.Logf("refund total %v; joined with order lines it would read %v", real, naive)
}
