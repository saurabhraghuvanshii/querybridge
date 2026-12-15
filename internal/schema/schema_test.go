package schema

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func col(name string, cat Category, nullable bool) Column {
	return Column{Name: name, Type: string(cat), Category: cat, Nullable: nullable}
}

// fixture: customers(id PK, tenant_id, email UNIQUE(tenant_id,email)),
// orders(id PK, tenant_id, customer_id, status enum, note json),
// profiles(customer_id PK) -- one-to-one with customers.
func fixture() Snapshot {
	return Snapshot{
		Format: FormatV1,
		Enums:  []Enum{{Schema: "shop", Name: "order_status", Values: []string{"pending", "paid"}}},
		Resources: []Resource{
			{Schema: "shop", Name: "orders", Kind: KindTable,
				Columns: []Column{
					{Name: "status", Position: 4, Type: "shop.order_status", Category: CategoryEnum, Enum: "shop.order_status"},
					{Name: "id", Position: 1, Type: "bigint", Category: CategoryInteger},
					{Name: "tenant_id", Position: 2, Type: "text", Category: CategoryText},
					{Name: "customer_id", Position: 3, Type: "bigint", Category: CategoryInteger, Nullable: true},
					{Name: "note", Position: 9, Type: "jsonb", Category: CategoryJSON, Nullable: true},
				},
				PrimaryKey: &Key{Name: "orders_pkey", Columns: []string{"id"}},
				Indexes: []Index{{Name: "z_idx", Columns: []string{"tenant_id", "customer_id"}, Method: "btree"},
					{Name: "a_idx", Columns: []string{"id"}, Unique: true, Method: "btree"}},
			},
			{Schema: "shop", Name: "customers", Kind: KindTable,
				Columns:    []Column{col("id", CategoryInteger, false), col("tenant_id", CategoryText, false), col("email", CategoryText, false)},
				PrimaryKey: &Key{Name: "customers_pkey", Columns: []string{"id"}},
				UniqueKeys: []Key{{Name: "customers_tenant_id_email_key", Columns: []string{"tenant_id", "email"}},
					{Name: "customers_tenant_id_id_key", Columns: []string{"tenant_id", "id"}}},
				Indexes: []Index{{Name: "customers_email_lower_idx", Columns: []string{"email"}, HasExpressions: true, Method: "btree"}},
				Checks:  []Check{{Name: "customers_email_check", Columns: []string{"email"}, Expression: "CHECK (email ~ '@')"}},
			},
			{Schema: "shop", Name: "profiles", Kind: KindTable,
				Columns:    []Column{col("customer_id", CategoryInteger, false), col("bio", CategoryText, true)},
				PrimaryKey: &Key{Name: "profiles_pkey", Columns: []string{"customer_id"}},
			},
		},
		Relationships: []Relationship{
			{Name: "orders_customer_fkey",
				From: Endpoint{Resource: "shop.orders", Columns: []string{"tenant_id", "customer_id"}},
				To:   Endpoint{Resource: "shop.customers", Columns: []string{"tenant_id", "id"}}},
			{Name: "profiles_customer_fkey",
				From: Endpoint{Resource: "shop.profiles", Columns: []string{"customer_id"}},
				To:   Endpoint{Resource: "shop.customers", Columns: []string{"id"}}},
		},
	}
}

func mustNormalize(t *testing.T, s Snapshot) Snapshot {
	t.Helper()
	if err := Normalize(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNormalizeDerivesAndSorts(t *testing.T) {
	s := mustNormalize(t, fixture())
	ids := []string{}
	for _, r := range s.Resources {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"shop.customers", "shop.orders", "shop.profiles"}) {
		t.Fatalf("resources: %v", ids)
	}
	orders := s.Index()["shop.orders"]
	var names []string
	for i, c := range orders.Columns {
		names = append(names, c.Name)
		if c.Position != i+1 {
			t.Fatalf("position not dense: %+v", c)
		}
	}
	if !slices.Equal(names, []string{"id", "tenant_id", "customer_id", "status", "note"}) {
		t.Fatalf("column order by position: %v", names)
	}
	if orders.Indexes[0].Name != "a_idx" || orders.UniqueKeys == nil || orders.Checks == nil {
		t.Fatalf("indexes not sorted / nil slices: %+v", orders)
	}
	// Capabilities are derived from category.
	byName := map[string]Column{}
	for _, c := range orders.Columns {
		byName[c.Name] = c
	}
	if c := byName["id"].Capabilities; !c.Filter || !slices.Contains(c.Aggregations, AggSum) {
		t.Fatalf("integer capabilities: %+v", c)
	}
	if c := byName["status"].Capabilities; !c.Filter || slices.Contains(c.Aggregations, AggSum) {
		t.Fatalf("enum capabilities: %+v", c)
	}
	if c := byName["note"].Capabilities; c.Filter || c.Sort {
		t.Fatalf("json must not be filterable/sortable: %+v", c)
	}
	// Cardinality: composite FK to a unique key is many_to_one from orders;
	// profiles.customer_id is its PK, so one_to_one. Optional follows nullability.
	rels := map[string]Relationship{}
	for _, r := range s.Relationships {
		rels[r.ID] = r
	}
	o, p := rels["shop.orders.orders_customer_fkey"], rels["shop.profiles.profiles_customer_fkey"]
	if o.Cardinality != ManyToOne || !o.Optional || o.Source != SourceForeignKey {
		t.Fatalf("orders fk: %+v", o)
	}
	if p.Cardinality != OneToOne || p.Optional {
		t.Fatalf("profiles fk: %+v", p)
	}
}

func TestContentHashIsDeterministicAndOrderIndependent(t *testing.T) {
	a := mustNormalize(t, fixture())
	f := fixture()
	slices.Reverse(f.Resources)
	slices.Reverse(f.Relationships)
	f.Warnings = []string{"different warnings do not change the hash"}
	f.Source = &Source{ServerVersion: "18", Schemas: []string{"shop"}}
	b := mustNormalize(t, f)
	if ContentHash(a) != ContentHash(b) {
		t.Fatal("hash depends on input order, warnings or source")
	}
	ja, _ := json.Marshal(a.Resources)
	jb, _ := json.Marshal(b.Resources)
	if string(ja) != string(jb) {
		t.Fatal("normalized documents differ")
	}
	c := fixture()
	c.Resources[1].Columns[2].Nullable = true
	if ContentHash(mustNormalize(t, c)) == ContentHash(a) {
		t.Fatal("hash ignores a nullability change")
	}
	// Derived fields from input are ignored.
	d := fixture()
	d.Resources[0].Columns[0].Capabilities = Capabilities{Filter: true, Sort: true, Aggregations: []Aggregation{AggSum}}
	d.Relationships[0].Cardinality = OneToOne
	d.Resources[0].ID = "spoofed.id"
	if ContentHash(mustNormalize(t, d)) != ContentHash(a) {
		t.Fatal("client-supplied derived fields were trusted")
	}
}

func TestNormalizeRejectsInvalid(t *testing.T) {
	cases := map[string]func(*Snapshot){
		"format":             func(s *Snapshot) { s.Format = "v2" },
		"dot in name":        func(s *Snapshot) { s.Resources[0].Name = "a.b" },
		"control char":       func(s *Snapshot) { s.Resources[0].Columns[0].Name = "a\x00b" },
		"long identifier":    func(s *Snapshot) { s.Resources[0].Name = strings.Repeat("x", 64) },
		"duplicate resource": func(s *Snapshot) { s.Resources[1].Name = "orders" },
		"duplicate column":   func(s *Snapshot) { s.Resources[1].Columns[1].Name = "id" },
		"unknown kind":       func(s *Snapshot) { s.Resources[0].Kind = "synonym" },
		"unknown category":   func(s *Snapshot) { s.Resources[0].Columns[0].Category = "money" },
		"enum ref missing":   func(s *Snapshot) { s.Resources[0].Columns[0].Enum = "shop.nope" },
		"enum on non-enum":   func(s *Snapshot) { s.Resources[0].Columns[1].Enum = "shop.order_status" },
		"pk unknown column":  func(s *Snapshot) { s.Resources[0].PrimaryKey.Columns = []string{"nope"} },
		"index unknown col":  func(s *Snapshot) { s.Resources[0].Indexes[0].Columns = []string{"nope"} },
		"rel unknown res":    func(s *Snapshot) { s.Relationships[0].To.Resource = "shop.nope" },
		"rel col mismatch":   func(s *Snapshot) { s.Relationships[0].To.Columns = []string{"id"} },
		"rel type mismatch":  func(s *Snapshot) { s.Relationships[1].To.Columns = []string{"email"} },
		"declared in snap":   func(s *Snapshot) { s.Relationships[0].Source = SourceDeclared },
		"dup enum value":     func(s *Snapshot) { s.Enums[0].Values = []string{"a", "a"} },
		"long description":   func(s *Snapshot) { s.Resources[0].Description = strings.Repeat("x", MaxDescription+1) },
		"bad type":           func(s *Snapshot) { s.Resources[0].Columns[0].Type = "" },
		"dup constraint":     func(s *Snapshot) { s.Resources[1].UniqueKeys[1].Name = "customers_pkey" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := fixture()
			mutate(&s)
			err := Normalize(&s)
			var ve *ValidationError
			if !errors.As(err, &ve) || len(ve.Problems) == 0 {
				t.Fatalf("expected validation error, got %v", err)
			}
		})
	}
}

func TestTruncateAndIdentifiers(t *testing.T) {
	if got := Truncate("ab\x01c\nd", 100); got != "abc\nd" {
		t.Fatalf("control chars: %q", got)
	}
	if got := Truncate(strings.Repeat("é", 10), 5); got != "éééé…" {
		t.Fatalf("truncate: %q", got)
	}
	for _, ok := range []string{"orders", "Ordèrs", "with space", strings.Repeat("x", 63)} {
		if !ValidIdentifier(ok) {
			t.Fatalf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "a.b", "a\nb", strings.Repeat("x", 64), "\xff"} {
		if ValidIdentifier(bad) {
			t.Fatalf("%q should be invalid", bad)
		}
	}
}

func TestCompare(t *testing.T) {
	a := mustNormalize(t, fixture())
	f := fixture()
	f.Resources[0].Columns = slices.DeleteFunc(f.Resources[0].Columns, func(c Column) bool { return c.Name == "note" })
	f.Resources[0].Columns = append(f.Resources[0].Columns, Column{Name: "placed_at", Position: 10, Type: "timestamptz", Category: CategoryTimestampTZ})
	f.Resources[0].Columns[0].Nullable = true // status
	f.Resources[1].Description = "changed"    // customers
	f.Resources = slices.DeleteFunc(f.Resources, func(r Resource) bool { return r.Name == "profiles" })
	f.Relationships = f.Relationships[:1]
	f.Resources = append(f.Resources, Resource{Schema: "shop", Name: "refunds", Kind: KindTable,
		Columns: []Column{col("id", CategoryInteger, false)}})
	f.Enums[0].Values = append(f.Enums[0].Values, "shipped")
	b := mustNormalize(t, f)

	d := Compare(a, b)
	if !slices.Equal(d.AddedResources, []string{"shop.refunds"}) || !slices.Equal(d.RemovedResources, []string{"shop.profiles"}) {
		t.Fatalf("resources: %+v", d)
	}
	if !slices.Equal(d.RemovedRelationships, []string{"shop.profiles.profiles_customer_fkey"}) {
		t.Fatalf("relationships: %+v", d)
	}
	if !slices.Equal(d.ChangedEnums, []string{"shop.order_status"}) {
		t.Fatalf("enums: %+v", d)
	}
	changed := map[string]ResourceChange{}
	for _, c := range d.ChangedResources {
		changed[c.ID] = c
	}
	o := changed["shop.orders"]
	if !slices.Equal(o.AddedColumns, []string{"placed_at"}) || !slices.Equal(o.RemovedColumns, []string{"note"}) ||
		len(o.ChangedColumns) != 1 || o.ChangedColumns[0].Name != "status" ||
		!slices.Equal(o.ChangedColumns[0].Changed, []string{"nullable"}) {
		t.Fatalf("orders change: %+v", o)
	}
	if !slices.Equal(changed["shop.customers"].Changed, []string{"description"}) {
		t.Fatalf("customers change: %+v", changed["shop.customers"])
	}
	if !Compare(a, a).Empty() {
		t.Fatal("self diff not empty")
	}
	// Dropping a column renumbers later ones; positions alone are not changes.
	g := fixture()
	g.Resources[0].Columns = slices.DeleteFunc(g.Resources[0].Columns, func(c Column) bool { return c.Name == "id" })
	g.Resources[0].PrimaryKey = nil
	g.Resources[0].Indexes = g.Resources[0].Indexes[:1] // keep z_idx; a_idx uses id
	g.Relationships = g.Relationships[1:]
	if ch := Compare(a, mustNormalize(t, g)).ChangedResources[0]; len(ch.ChangedColumns) != 0 {
		t.Fatalf("position-only changes reported: %+v", ch.ChangedColumns)
	}
}

func str(s string) *string { return &s }

func TestMergeOverrides(t *testing.T) {
	s := mustNormalize(t, fixture())
	o := Overrides{
		Resources: map[string]ResourceOverride{
			"shop.customers": {Description: str("Shoppers"), Synonyms: []string{" buyer ", "shopper", "buyer"},
				Columns: map[string]ColumnOverride{"email": {Hidden: true}, "id": {Description: str("Customer number")}, "gone": {}}},
			"shop.profiles": {Hidden: true},
			"shop.missing":  {Description: str("x")},
		},
		Relationships: map[string]RelationshipOverride{
			"shop.orders.orders_customer_fkey": {Description: str("placed by")},
			"shop.orders.nope":                 {Hidden: true},
		},
		DeclaredRelationships: []DeclaredRelationship{
			{Name: "orders_to_customer_simple", Cardinality: ManyToOne,
				From: Endpoint{Resource: "shop.orders", Columns: []string{"customer_id"}},
				To:   Endpoint{Resource: "shop.customers", Columns: []string{"id"}}},
			{Name: "to_hidden", Cardinality: ManyToOne, // references a hidden resource: issue
				From: Endpoint{Resource: "shop.orders", Columns: []string{"customer_id"}},
				To:   Endpoint{Resource: "shop.profiles", Columns: []string{"customer_id"}}},
			{Name: "to_hidden_col", Cardinality: OneToOne, // references a hidden column: issue
				From: Endpoint{Resource: "shop.orders", Columns: []string{"tenant_id"}},
				To:   Endpoint{Resource: "shop.customers", Columns: []string{"email"}}},
			{Name: "orders_customer_fkey", Cardinality: ManyToOne, // collides with FK id: issue
				From: Endpoint{Resource: "shop.orders", Columns: []string{"customer_id"}},
				To:   Endpoint{Resource: "shop.customers", Columns: []string{"id"}}},
		},
	}
	if err := ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	if got := o.Resources["shop.customers"].Synonyms; !slices.Equal(got, []string{"buyer", "shopper"}) {
		t.Fatalf("synonyms not normalized: %v", got)
	}
	e := Merge(s, o, 3, 7)
	if e.SnapshotVersion != 3 || e.OverridesRevision != 7 || e.SnapshotSHA256 != ContentHash(s) {
		t.Fatalf("versions: %+v", e)
	}
	raw, _ := json.Marshal(e)
	body := string(raw)
	for _, leaked := range []string{`"email"`, "customers_tenant_id_email_key", "customers_email_lower_idx",
		"customers_email_check", "shop.profiles", "profiles_customer_fkey"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("hidden object %q leaked into the effective view", leaked)
		}
	}
	var ids []string
	for _, r := range e.Resources {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"shop.customers", "shop.orders"}) {
		t.Fatalf("hidden resource present: %v", ids)
	}
	cust := e.Resources[0]
	if cust.Description != "Shoppers" || cust.DescriptionSource != "override" || len(cust.Columns) != 2 ||
		cust.Columns[0].Description != "Customer number" || len(cust.UniqueKeys) != 1 {
		t.Fatalf("customers: %+v", cust)
	}
	var relIDs []string
	for _, r := range e.Relationships {
		relIDs = append(relIDs, r.ID+":"+r.Source+":"+r.DescriptionSource)
	}
	want := []string{"shop.orders.orders_customer_fkey:foreign_key:override", "shop.orders.orders_to_customer_simple:declared:override"}
	if !slices.Equal(relIDs, want) {
		t.Fatalf("relationships: %v", relIDs)
	}
	var paths []string
	for _, p := range e.Issues {
		paths = append(paths, p.Path)
	}
	for _, want := range []string{"resources.shop.missing", "resources.shop.customers.columns.gone",
		"relationships.shop.orders.nope", "declared_relationships[1]", "declared_relationships[2]",
		"declared_relationships[3].name"} {
		if !slices.Contains(paths, want) {
			t.Fatalf("issue %q missing from %v", want, paths)
		}
	}
	if e2 := Merge(s, o, 3, 7); e2.EffectiveSHA256 != e.EffectiveSHA256 {
		t.Fatal("effective hash not deterministic")
	}
	o.Resources["shop.customers"] = ResourceOverride{}
	if Merge(s, o, 3, 8).EffectiveSHA256 == e.EffectiveSHA256 {
		t.Fatal("effective hash ignores overrides")
	}
}

func TestMergeDropsEnumsOfHiddenColumns(t *testing.T) {
	s := mustNormalize(t, fixture())
	o := Overrides{Resources: map[string]ResourceOverride{
		"shop.orders": {Columns: map[string]ColumnOverride{"status": {Hidden: true}}}}}
	if err := ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	if e := Merge(s, o, 1, 1); len(e.Enums) != 0 {
		t.Fatalf("enum of hidden column leaked: %+v", e.Enums)
	}
}

func TestValidateOverridesRejects(t *testing.T) {
	cases := map[string]Overrides{
		"bad resource key":  {Resources: map[string]ResourceOverride{"nodot": {}}},
		"bad column key":    {Resources: map[string]ResourceOverride{"a.b": {Columns: map[string]ColumnOverride{"x.y": {}}}}},
		"long synonym":      {Resources: map[string]ResourceOverride{"a.b": {Synonyms: []string{strings.Repeat("s", 65)}}}},
		"too many synonyms": {Resources: map[string]ResourceOverride{"a.b": {Synonyms: slices.Repeat([]string{"x"}, 21)}}},
		"bad rel key":       {Relationships: map[string]RelationshipOverride{"a.b": {}}},
		"bad cardinality":   {DeclaredRelationships: []DeclaredRelationship{{Name: "r", Cardinality: "many_to_many", From: Endpoint{"a.b", []string{"x"}}, To: Endpoint{"a.c", []string{"y"}}}}},
		"length mismatch":   {DeclaredRelationships: []DeclaredRelationship{{Name: "r", Cardinality: ManyToOne, From: Endpoint{"a.b", []string{"x", "y"}}, To: Endpoint{"a.c", []string{"y"}}}}},
		"duplicate declared": {DeclaredRelationships: []DeclaredRelationship{
			{Name: "r", Cardinality: ManyToOne, From: Endpoint{"a.b", []string{"x"}}, To: Endpoint{"a.c", []string{"y"}}},
			{Name: "r", Cardinality: ManyToOne, From: Endpoint{"a.b", []string{"x"}}, To: Endpoint{"a.c", []string{"y"}}}}},
		"long description": {Resources: map[string]ResourceOverride{"a.b": {Description: str(strings.Repeat("d", MaxDescription+1))}}},
	}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateOverrides(&o); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestMemoryRegistry(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryRegistry(func(_ context.Context, tenant, id string) bool { return tenant == "alpha" && id == "ds1" })
	s := mustNormalize(t, fixture())
	by := Actor{App: "app", Subject: "u"}
	m, created, err := r.PutSnapshot(ctx, "alpha", "ds1", MethodUpload, s, by)
	if err != nil || !created || m.Version != 1 {
		t.Fatalf("put: %v %v %+v", err, created, m)
	}
	if _, created, _ := r.PutSnapshot(ctx, "alpha", "ds1", MethodUpload, s, by); created {
		t.Fatal("duplicate content created a version")
	}
	if _, _, err := r.PutSnapshot(ctx, "beta", "ds1", MethodUpload, s, by); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other tenant: %v", err)
	}
	rec, err := r.GetSnapshot(ctx, "alpha", "ds1", 0)
	if err != nil || rec.Version != 1 || ContentHash(rec.Document) != m.ContentSHA256 {
		t.Fatalf("get latest: %v %+v", err, rec.SnapshotMeta)
	}
	if _, err := r.GetSnapshot(ctx, "alpha", "ds1", 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
	rec.Document.Resources[0].Name = "mutated" // callers cannot mutate stored data
	again, _ := r.GetSnapshot(ctx, "alpha", "ds1", 1)
	if again.Document.Resources[0].Name == "mutated" {
		t.Fatal("stored snapshot was mutated through a returned value")
	}
	ov, err := r.GetOverrides(ctx, "alpha", "ds1")
	if err != nil || ov.Revision != 0 || ov.Overrides.Resources == nil {
		t.Fatalf("empty overrides: %v %+v", err, ov)
	}
	o := Overrides{}
	_ = ValidateOverrides(&o)
	if rec, err := r.PutOverrides(ctx, "alpha", "ds1", 0, o, by); err != nil || rec.Revision != 1 {
		t.Fatalf("put overrides: %v %+v", err, rec)
	}
	if _, err := r.PutOverrides(ctx, "alpha", "ds1", 0, o, by); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("conflict: %v", err)
	}
}

func TestIntegrityCheckDetectsTampering(t *testing.T) {
	s := mustNormalize(t, fixture())
	body, _ := json.Marshal(s)
	m := metaFor("ds1", 1, MethodUpload, s, Actor{})
	if _, err := decodeStored(m, body); err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(body), `"customers"`, `"custoners"`, 1)
	if _, err := decodeStored(m, []byte(tampered)); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("tampering not detected: %v", err)
	}
}
