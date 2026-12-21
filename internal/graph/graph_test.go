package graph

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func shop(t *testing.T, o schema.Overrides) *schema.Effective {
	t.Helper()
	raw, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var s schema.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return merge(t, s, o)
}

func merge(t *testing.T, s schema.Snapshot, o schema.Overrides) *schema.Effective {
	t.Helper()
	if err := schema.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	e := schema.Merge(s, o, 1, 0)
	if len(e.Issues) > 0 {
		t.Fatal(e.Issues)
	}
	return &e
}

// build makes a schema from foreign keys written "table.column>target";
// "=>" makes the column unique (one to one). Every table has an id.
func build(t *testing.T, o schema.Overrides, tables string, fks ...string) *schema.Effective {
	t.Helper()
	s := schema.Snapshot{Format: schema.FormatV1}
	for _, n := range strings.Fields(tables) {
		r := schema.Resource{Schema: "s", Name: n, Kind: schema.KindTable, PrimaryKey: &schema.Key{Name: n + "_pkey", Columns: []string{"id"}},
			Columns: []schema.Column{{Name: "id", Type: "bigint", Category: schema.CategoryInteger}}}
		for _, fk := range fks {
			from, to, _ := strings.Cut(fk, ">")
			unique := strings.HasSuffix(from, "=")
			table, col, _ := strings.Cut(strings.TrimSuffix(from, "="), ".")
			if table != n {
				continue
			}
			r.Columns = append(r.Columns, schema.Column{Name: col, Type: "bigint", Category: schema.CategoryInteger})
			if unique {
				r.UniqueKeys = append(r.UniqueKeys, schema.Key{Name: col + "_key", Columns: []string{col}})
			}
			s.Relationships = append(s.Relationships, schema.Relationship{Name: n + "_" + col, Source: schema.SourceForeignKey,
				From: schema.Endpoint{Resource: "s." + n, Columns: []string{col}}, To: schema.Endpoint{Resource: "s." + to, Columns: []string{"id"}}})
		}
		s.Resources = append(s.Resources, r)
	}
	return merge(t, s, o)
}

func via(p Ranked) string {
	var out []string
	for _, id := range p.Resources() {
		_, name, _ := strings.Cut(id, ".")
		out = append(out, name)
	}
	return strings.Join(out, " ")
}

func routes(ps []Ranked) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, via(p))
	}
	return out
}

var tenant = "tenant_id"

func TestShopPaths(t *testing.T) {
	g := New(shop(t, schema.Overrides{}), &tenant)
	cases := []struct {
		from, to, route, base string // base "" = cannot be joined without repeating rows
	}{
		{"shop.customers", "shop.orders", "customers orders", "shop.orders"},
		{"shop.refunds", "shop.customers", "refunds orders customers", "shop.refunds"},
		{"shop.customers", "shop.refunds", "customers orders refunds", "shop.refunds"},
		{"shop.customers", "shop.products", "customers orders order_items products", "shop.order_items"}, // bridge table
		{"shop.refunds", "shop.order_items", "refunds orders order_items", ""},                           // fan-out through the order
		{"shop.refunds", "shop.products", "refunds orders order_items products", ""},
	}
	for _, tc := range cases {
		ps := g.Paths(tc.from, tc.to, 4, Evidence{})
		if len(ps) != 1 || via(ps[0]) != tc.route {
			t.Errorf("%s -> %s: %v", tc.from, tc.to, routes(ps))
			continue
		}
		j, ok := ps[0].Join()
		if ok != (tc.base != "") || j.Base != tc.base {
			t.Errorf("%s -> %s: join %+v %v", tc.from, tc.to, j, ok)
		}
	}
	// Steps are ready to use in the IR, from the base outwards.
	j, _ := g.Paths("shop.customers", "shop.products", 4, Evidence{})[0].Join()
	want := Join{Base: "shop.order_items",
		ToStart: []ir.Step{{Relationship: "shop.order_items.order_items_tenant_id_order_id_fkey", Direction: ir.Forward},
			{Relationship: "shop.orders.orders_tenant_id_customer_id_fkey", Direction: ir.Forward}},
		ToEnd: []ir.Step{{Relationship: "shop.order_items.order_items_tenant_id_product_id_fkey", Direction: ir.Forward}}}
	if fmt.Sprint(j) != fmt.Sprint(want) {
		t.Errorf("join\n%+v\nwant\n%+v", j, want)
	}
}

func TestTenantIsNotAConnection(t *testing.T) {
	eff := shop(t, schema.Overrides{})
	if len(New(eff, nil).Paths("shop.customers", "shop.tenants", 4, Evidence{})) == 0 {
		t.Fatal("fixture has no tenant relationship")
	}
	g := New(eff, &tenant)
	if len(g.Edges("shop.tenants")) != 0 {
		t.Fatal("tables are joined through the tenant")
	}
	// Composite keys that contain the tenant column stay.
	if e := g.Edges("shop.refunds"); len(e) != 1 || len(e[0].Rel.From.Columns) != 2 || !e[0].ToOne {
		t.Fatalf("%+v", e)
	}
}

func TestForbiddenEdgesAreNotTraversed(t *testing.T) {
	ptr := func(rel string) schema.Overrides {
		return schema.Overrides{Relationships: map[string]schema.RelationshipOverride{rel: {Hidden: true}}}
	}
	for name, o := range map[string]schema.Overrides{
		"hidden table": {Resources: map[string]schema.ResourceOverride{"shop.orders": {Hidden: true}}},
		"hidden part of a composite key": {Resources: map[string]schema.ResourceOverride{
			"shop.orders": {Columns: map[string]schema.ColumnOverride{"customer_id": {Hidden: true}}}}},
		"hidden relationship": ptr("shop.orders.orders_tenant_id_customer_id_fkey"),
	} {
		g := New(shop(t, o), &tenant)
		if ps := g.Paths("shop.customers", "shop.refunds", MaxHops, Evidence{}); len(ps) != 0 {
			t.Errorf("%s: found %v", name, routes(ps))
		}
	}
	// A detour is used only over what is left.
	o := schema.Overrides{Resources: map[string]schema.ResourceOverride{"s.b": {Hidden: true}}}
	if ps := New(build(t, o, "a b c d", "a.b>b", "b.c>c", "a.d>d", "d.c>c"), nil).Paths("s.a", "s.c", 4, Evidence{}); len(ps) != 1 || via(ps[0]) != "a d c" {
		t.Errorf("detour: %v", routes(ps))
	}
	// Defence in depth: an effective schema that still lists the edge.
	eff := shop(t, schema.Overrides{})
	eff.Resources = slices.DeleteFunc(slices.Clone(eff.Resources), func(r schema.EffectiveResource) bool { return r.ID == "shop.orders" })
	if e := New(eff, &tenant).Edges("shop.refunds"); len(e) != 0 {
		t.Errorf("dangling edge: %+v", e)
	}
	eff = shop(t, schema.Overrides{})
	for i := range eff.Resources {
		if r := &eff.Resources[i]; r.ID == "shop.orders" {
			r.Columns = slices.DeleteFunc(slices.Clone(r.Columns), func(c schema.EffectiveColumn) bool { return c.Name == "customer_id" })
		}
	}
	if e := New(eff, &tenant).Edges("shop.customers"); len(e) != 0 {
		t.Errorf("edge over a missing column: %+v", e)
	}
}

func TestCyclesDisconnectedAndBounds(t *testing.T) {
	// employees <-> departments, a self reference, and an island.
	g := New(build(t, schema.Overrides{}, "employees departments badges island",
		"employees.department_id>departments", "departments.head_id>employees", "employees.manager_id>employees", "badges.employee_id>employees"), nil)
	if got := routes(g.Paths("s.badges", "s.departments", MaxHops, Evidence{})); !slices.Equal(got, []string{"badges employees departments", "badges employees departments"}) {
		t.Errorf("cycle: %v", got)
	}
	for _, to := range []string{"s.island", "s.nowhere", "s.badges"} {
		if ps := g.Paths("s.badges", to, MaxHops, Evidence{}); ps != nil {
			t.Errorf("%s: %v", to, routes(ps))
		}
	}
	if ps := g.Paths("s.nowhere", "s.badges", MaxHops, Evidence{}); ps != nil {
		t.Error(ps)
	}
	// A path longer than the limit does not exist.
	chain := New(build(t, schema.Overrides{}, "a b c d", "a.x>b", "b.x>c", "c.x>d"), nil)
	if len(chain.Paths("s.a", "s.d", 2, Evidence{})) != 0 || len(chain.Paths("s.a", "s.d", 3, Evidence{})) != 1 {
		t.Error("hop limit")
	}
	// Every table references every other: millions of simple paths.
	var names, fks []string
	for i := range 40 {
		names = append(names, fmt.Sprintf("t%d", i))
		for j := range 40 {
			if i != j {
				fks = append(fks, fmt.Sprintf("t%d.c%d>t%d", i, j, j))
			}
		}
	}
	dense := New(build(t, schema.Overrides{}, strings.Join(names, " "), fks...), nil)
	start := time.Now()
	ps := dense.Paths("s.t0", "s.t39", MaxHops, Evidence{})
	if len(ps) != maxPaths || len(ps[0].Path) != 1 || time.Since(start) > 2*time.Second {
		t.Errorf("dense graph: %d paths, best %v, %s", len(ps), via(ps[0]), time.Since(start))
	}
	var parallel []string
	for i := range maxPaths + 10 {
		parallel = append(parallel, fmt.Sprintf("a.c%d>b", i))
	}
	if ps := New(build(t, schema.Overrides{}, "a b", parallel...), nil).Paths("s.a", "s.b", 1, Evidence{}); len(ps) != maxPaths {
		t.Errorf("parallel links: %d paths", len(ps))
	}
}

func TestSeveralForeignKeysBetweenTwoTables(t *testing.T) {
	g := New(build(t, schema.Overrides{}, "reports employees", "reports.employee_id>employees", "reports.approved_by>employees"), nil)
	ps := g.Paths("s.reports", "s.employees", 2, Evidence{})
	if len(ps) != 2 || ps[0].Cost != ps[1].Cost {
		t.Fatalf("%+v", ps)
	}
	approved := Evidence{Edge: func(e Edge) float64 {
		if e.Rel.From.Columns[0] == "approved_by" {
			return 1
		}
		return 0
	}}
	ps = g.Paths("s.reports", "s.employees", 2, approved)
	if ps[0].Path[0].Rel.From.Columns[0] != "approved_by" || ps[0].Cost >= ps[1].Cost {
		t.Fatalf("the question's word did not decide: %+v", ps)
	}
	used, others, ok := g.Siblings("s.reports", ps[0].Steps()[0])
	if !ok || used.To != "s.employees" || len(others) != 1 || others[0].Rel.From.Columns[0] != "employee_id" {
		t.Fatalf("%+v %+v %v", used, others, ok)
	}
	if _, _, ok := g.Siblings("s.employees", ps[0].Steps()[0]); ok {
		t.Fatal("step does not leave employees in this direction")
	}
	// "works in" and "is headed by" run in opposite directions: no choice.
	g = New(build(t, schema.Overrides{}, "employees departments", "employees.department_id>departments", "departments.head_id>employees"), nil)
	if _, others, ok := g.Siblings("s.employees", ir.Step{Relationship: "s.employees.employees_department_id", Direction: ir.Forward}); !ok || len(others) != 0 {
		t.Fatalf("%+v %v", others, ok)
	}
}

func TestDuplicateLinkIsOneEdge(t *testing.T) {
	declared := func(card schema.Cardinality) schema.Overrides {
		return schema.Overrides{DeclaredRelationships: []schema.DeclaredRelationship{{Name: "a_first", Cardinality: card,
			From: schema.Endpoint{Resource: "s.a", Columns: []string{"b_id"}}, To: schema.Endpoint{Resource: "s.b", Columns: []string{"id"}}}}}
	}
	e := New(build(t, declared(schema.ManyToOne), "a b", "a.b_id>b"), nil).Edges("s.a")
	if len(e) != 1 || e[0].Rel.Source != schema.SourceForeignKey {
		t.Fatalf("%+v", e)
	}
}

func TestShortestIsNotAssumedRight(t *testing.T) {
	// "customers who bought ...": reviews link the two tables in fewer
	// hops than orders, but the question is about orders.
	g := New(build(t, schema.Overrides{}, "customers orders items products reviews",
		"orders.customer_id>customers", "items.order_id>orders", "items.product_id>products",
		"reviews.customer_id>customers", "reviews.product_id>products"), nil)
	ps := g.Paths("s.customers", "s.products", 4, Evidence{})
	if got := routes(ps); !slices.Equal(got, []string{"customers reviews products", "customers orders items products"}) {
		t.Fatalf("both routes must be candidates: %v", got)
	}
	ps = g.Paths("s.customers", "s.products", 4, Evidence{Resource: func(id string) float64 {
		if id == "s.orders" || id == "s.items" {
			return 1
		}
		return 0
	}, Edge: func(e Edge) float64 {
		if strings.HasPrefix(e.Rel.ID, "s.items.") {
			return 1
		}
		return 0
	}})
	if via(ps[0]) != "customers orders items products" {
		t.Fatalf("evidence did not outweigh length: %v", routes(ps))
	}
}

func TestCardinality(t *testing.T) {
	// users -1:1- profiles; two children of one parent.
	g := New(build(t, schema.Overrides{}, "users profiles parent c1 c2 mid",
		"profiles.user_id=>users", "c1.p>parent", "c2.p>parent", "mid.a>c1", "mid.b>c2"), nil)
	if j, ok := g.Paths("s.users", "s.profiles", 1, Evidence{})[0].Join(); !ok || len(j.ToStart)+len(j.ToEnd) != 1 {
		t.Errorf("one to one: %+v %v", j, ok)
	}
	// Same length, but one repeats rows: the bridge must win.
	ps := g.Paths("s.c1", "s.c2", 2, Evidence{})
	if len(ps) != 2 || via(ps[0]) != "c1 mid c2" || via(ps[1]) != "c1 parent c2" {
		t.Fatalf("%v", routes(ps))
	}
	if _, ok := ps[1].Join(); ok {
		t.Error("siblings of one parent reported as joinable")
	}
	// A declared relationship to a non-unique column can multiply rows, and
	// the compiler refuses it.
	o := schema.Overrides{DeclaredRelationships: []schema.DeclaredRelationship{{Name: "loose", Cardinality: schema.ManyToOne,
		From: schema.Endpoint{Resource: "s.a", Columns: []string{"x"}}, To: schema.Endpoint{Resource: "s.b", Columns: []string{"y"}}}}}
	e := New(build(t, o, "a b z", "a.x>z", "b.y>z"), nil)
	if used, _, ok := e.Siblings("s.a", ir.Step{Relationship: "s.a.loose", Direction: ir.Forward}); !ok || used.ToOne {
		t.Errorf("%+v %v", used, ok)
	}
}

func TestJoinArmsFitTheIR(t *testing.T) {
	names, fks := []string{"n0"}, []string{}
	for i := range 6 {
		names = append(names, fmt.Sprintf("n%d", i+1))
		fks = append(fks, fmt.Sprintf("n%d.x>n%d", i, i+1))
	}
	g := New(build(t, schema.Overrides{}, strings.Join(names, " "), fks...), nil)
	if _, ok := g.Paths("s.n0", "s.n3", MaxHops, Evidence{})[0].Join(); !ok {
		t.Error("3 steps are allowed")
	}
	if j, ok := g.Paths("s.n0", "s.n4", MaxHops, Evidence{})[0].Join(); ok {
		t.Errorf("4 steps cannot be written in the IR: %+v", j)
	}
}

// TestPathsMatchBruteForce compares the pruned breadth-first search with a
// plain recursive enumeration on small random graphs.
func TestPathsMatchBruteForce(t *testing.T) {
	rng := rand.New(rand.NewPCG(8, 8))
	for round := range 200 {
		n := 3 + rng.IntN(4)
		var names, fks []string
		for i := range n {
			names = append(names, fmt.Sprintf("t%d", i))
		}
		for i := range rng.IntN(9) {
			eq := ""
			if rng.IntN(3) == 0 {
				eq = "="
			}
			fks = append(fks, fmt.Sprintf("t%d.c%d%s>t%d", rng.IntN(n), i, eq, rng.IntN(n)))
		}
		g := New(build(t, schema.Overrides{}, strings.Join(names, " "), fks...), nil)
		limit := 1 + rng.IntN(MaxHops)
		var want []string
		var walk func(at string, seen []string, steps []string)
		walk = func(at string, seen, steps []string) {
			if at == "s.t1" {
				want = append(want, strings.Join(steps, " "))
				return
			}
			if len(steps) == limit {
				return
			}
			for _, e := range g.Edges(at) {
				if !slices.Contains(seen, e.To) {
					walk(e.To, append(slices.Clone(seen), e.To), append(slices.Clone(steps), fmt.Sprint(e.Step())))
				}
			}
		}
		walk("s.t0", []string{"s.t0"}, nil)
		var got []string
		for _, p := range g.Paths("s.t0", "s.t1", limit, Evidence{}) {
			var steps []string
			for _, s := range p.Steps() {
				steps = append(steps, fmt.Sprint(s))
			}
			got = append(got, strings.Join(steps, " "))
		}
		slices.Sort(want)
		slices.Sort(got)
		if len(want) <= maxPaths && !slices.Equal(got, want) {
			t.Fatalf("round %d %v limit %d:\ngot  %v\nwant %v", round, fks, limit, got, want)
		}
	}
}
