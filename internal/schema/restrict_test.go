package schema

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func shopEffective(t *testing.T, o Overrides) Effective {
	t.Helper()
	raw, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if err := ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	return Merge(s, o, 3, 2)
}

func TestRestrictEverythingVisible(t *testing.T) {
	e := shopEffective(t, Overrides{})
	got := Restrict(e, func(string, string) bool { return true })
	if len(got.Resources) != len(e.Resources) || len(got.Relationships) != len(e.Relationships) || len(got.Enums) != len(e.Enums) ||
		got.SnapshotVersion != 3 || got.OverridesRevision != 2 {
		t.Fatalf("lost something: %d resources, %d relationships, %d enums", len(got.Resources), len(got.Relationships), len(got.Enums))
	}
}

// TestRestrictLeavesNoTrace: nothing in the result names a removed object,
// apart from descriptions, which are free text and not analyzed.
func TestRestrictLeavesNoTrace(t *testing.T) {
	plain := "Purchases."
	// The overrides issue names a removed table.
	e := shopEffective(t, Overrides{Resources: map[string]ResourceOverride{"shop.orders": {Description: &plain},
		"shop.refunds": {Columns: map[string]ColumnOverride{"gone": {Hidden: true}}}}})
	if len(e.Issues) != 1 {
		t.Fatalf("issues %+v", e.Issues)
	}
	before, _ := json.Marshal(e)
	got := Restrict(e, func(resource, column string) bool {
		switch resource {
		case "shop.orders":
			return column != "total_amount" && column != "status" && column != "customer_id"
		case "shop.customers":
			return column != "email" && column != "tier"
		}
		return false
	})
	out, _ := json.Marshal(got)
	for _, name := range []string{"total_amount", "order_status", "customer_id", "email", "tier", "refunds", "products", "order_items", "shop.tenants", "gone"} {
		if strings.Contains(string(out), name) {
			t.Errorf("result contains %q", name)
		}
	}
	if len(got.Resources) != 2 || len(got.Relationships) != 0 || len(got.Enums) != 0 || got.Enums == nil || got.Relationships == nil || got.Issues == nil {
		t.Fatalf("%d resources, %d relationships, %d enums", len(got.Resources), len(got.Relationships), len(got.Enums))
	}
	for _, r := range got.Resources {
		for i, c := range r.Columns {
			if c.Position != i+1 {
				t.Errorf("%s.%s has position %d: the gap shows that columns are missing", r.ID, c.Name, c.Position)
			}
		}
		if r.PrimaryKey == nil || !slices.Equal(r.PrimaryKey.Columns, []string{"id"}) {
			t.Errorf("%s lost its primary key", r.ID)
		}
	}
	if after, _ := json.Marshal(e); string(after) != string(before) {
		t.Error("Restrict changed its input")
	}
	if got.EffectiveSHA256 == e.EffectiveSHA256 {
		t.Error("hash did not change")
	}
}

func TestRestrictKeepsRelationshipsBetweenVisibleColumns(t *testing.T) {
	e := shopEffective(t, Overrides{})
	keep := func(cols ...string) func(string, string) bool {
		return func(resource, column string) bool { return slices.Contains(cols, resource+"."+column) }
	}
	all := []string{"shop.orders.id", "shop.orders.tenant_id", "shop.orders.customer_id", "shop.customers.id", "shop.customers.tenant_id"}
	if got := Restrict(e, keep(all...)); len(got.Relationships) != 1 {
		t.Fatalf("relationships %+v", got.Relationships)
	}
	for i := range all {
		if all[i] == "shop.orders.id" {
			continue
		}
		if got := Restrict(e, keep(slices.Delete(slices.Clone(all), i, i+1)...)); len(got.Relationships) != 0 {
			t.Errorf("relationship kept without %s", all[i])
		}
	}
}

func TestRestrictDropsExpressions(t *testing.T) {
	e := Effective{Resources: []EffectiveResource{{Resource: Resource{ID: "s.t", Schema: "s", Name: "t",
		Checks:  []Check{{Name: "opaque", Expression: "secret > 0"}, {Name: "a", Columns: []string{"a"}}},
		Indexes: []Index{{Name: "ix", Columns: []string{"a"}, HasExpressions: true}, {Name: "ia", Columns: []string{"a"}}}},
		Columns: []EffectiveColumn{{Column: Column{Name: "a"}}, {Column: Column{Name: "secret"}}}}}}
	r := Restrict(e, func(_, c string) bool { return c == "a" }).Resources[0]
	if len(r.Checks) != 1 || r.Checks[0].Name != "a" || len(r.Indexes) != 1 || r.Indexes[0].Name != "ia" {
		t.Fatalf("checks %+v, indexes %+v", r.Checks, r.Indexes)
	}
}
