package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

var update = flag.Bool("update", false, "rewrite testdata/golden files")

func compile(t *testing.T, f *conformance.Fixture, raw, tenant string) (*adapter.Output, error) {
	t.Helper()
	req := adapter.Request{Query: f.Parse(t, raw), Schema: f.Schema, Now: conformance.Now}
	if tenant != "" {
		req.Tenant = &adapter.TenantScope{Column: "tenant_id", Value: tenant}
	}
	return Adapter{}.Compile(context.Background(), req)
}

// TestGolden pins the pipelines for the IR's reference documents.
func TestGolden(t *testing.T) {
	files, err := filepath.Glob("../ir/testdata/valid/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no IR corpus: %v", err)
	}
	f := conformance.Load(t, "shop")
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		out, err := compile(t, f, string(raw), "alpha_outfitters")
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		got, err := json.MarshalIndent(struct {
			Text   json.RawMessage `json:"text"`
			Params []adapter.Param `json:"parameters"`
		}{json.RawMessage(out.Text), out.Params}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, '\n')
		golden := filepath.Join("testdata/golden", filepath.Base(file))
		if *update {
			if err := os.MkdirAll("testdata/golden", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(golden, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s changed; review and run with -update\ngot:\n%s", golden, got)
		}
	}
}

// readStages are the only stages the compiler may emit.
var readStages = map[string]bool{"$match": true, "$lookup": true, "$set": true, "$unset": true, "$group": true, "$facet": true,
	"$replaceWith": true, "$project": true, "$sort": true, "$skip": true, "$limit": true}

// checkPipeline verifies that p has only read stages and that it and every
// $lookup in it start by selecting the tenant.
func checkPipeline(t *testing.T, p []any, scoped bool) (lookups int) {
	t.Helper()
	for i, s := range p {
		stage := s.(map[string]any)
		for name, arg := range stage {
			if len(stage) != 1 || !readStages[name] {
				t.Fatalf("stage %v", stage)
			}
			if i == 0 && scoped {
				b, _ := json.Marshal(stage)
				const tenant = `{"$eq":["$tenant_id","$$p1"]}`
				if s := string(b); !strings.HasPrefix(s, `{"$match":{"$expr":`+tenant) && !strings.HasPrefix(s, `{"$match":{"$expr":{"$and":[`+tenant) {
					t.Fatalf("pipeline does not start with the tenant: %s", b)
				}
			}
			switch name {
			case "$lookup":
				lookups += 1 + checkPipeline(t, arg.(map[string]any)["pipeline"].([]any), scoped)
			case "$facet":
				checkPipeline(t, arg.(map[string]any)["r"].([]any), false)
			}
		}
	}
	return lookups
}

func TestPipelineStructure(t *testing.T) {
	lookups := 0
	for _, c := range conformance.Cases() {
		out, err := Adapter{}.Compile(context.Background(), conformance.Load(t, c.Fixture).Request(t, c))
		var ae *adapter.Error
		if errors.As(err, &ae) && ae.Code == adapter.CodeUnsupported {
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		var q struct{ Pipeline []any }
		if err := json.Unmarshal([]byte(out.Text), &q); err != nil {
			t.Fatal(err)
		}
		lookups += checkPipeline(t, q.Pipeline, c.Tenant != "")
	}
	if lookups < 15 {
		t.Errorf("corpus only exercised %d lookups", lookups)
	}
}

// custom builds a two-table schema whose names and keys the test controls.
func custom(t *testing.T, edit func(*schema.Snapshot, *schema.Overrides)) *conformance.Fixture {
	t.Helper()
	col := func(name string, c schema.Category) schema.Column {
		return schema.Column{Name: name, Type: string(c), Category: c, Nullable: true}
	}
	snap := schema.Snapshot{Format: schema.FormatV1, Resources: []schema.Resource{
		{Schema: "crm", Name: "people", Kind: schema.KindTable, Columns: []schema.Column{
			col("tenant_id", schema.CategoryText), col("name", schema.CategoryText), col("city_code", schema.CategoryText)}},
		{Schema: "crm", Name: "cities", Kind: schema.KindTable, Columns: []schema.Column{
			col("tenant_id", schema.CategoryText), col("code", schema.CategoryText)},
			UniqueKeys: []schema.Key{{Name: "cities_code", Columns: []string{"code"}}}},
	}}
	o := schema.Overrides{DeclaredRelationships: []schema.DeclaredRelationship{{Name: "city",
		From: schema.Endpoint{Resource: "crm.people", Columns: []string{"city_code"}},
		To:   schema.Endpoint{Resource: "crm.cities", Columns: []string{"code"}}, Cardinality: "many_to_one"}}}
	edit(&snap, &o)
	if err := schema.Normalize(&snap); err != nil {
		t.Fatal(err)
	}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	eff := schema.Merge(snap, o, 1, 1)
	if len(eff.Issues) > 0 {
		t.Fatalf("%+v", eff.Issues)
	}
	s, err := adapter.NewSchema(&snap, &eff)
	if err != nil {
		t.Fatal(err)
	}
	return &conformance.Fixture{Catalog: ir.NewCatalog(&eff), Schema: s, Snapshot: snap}
}

func TestSchemaRefusals(t *testing.T) {
	same := func(*schema.Snapshot, *schema.Overrides) {}
	rename := func(name string) func(*schema.Snapshot, *schema.Overrides) {
		return func(s *schema.Snapshot, _ *schema.Overrides) { s.Resources[0].Columns[1].Name = name }
	}
	sel := func(resource, column string) string {
		return `{"version":"qb.ir/v1","resource":"` + resource + `","limit":1,"select":[{"field":{"column":"` + column + `"},"as":"x"}]}`
	}
	f := custom(t, same)
	const rel = "crm.people.city"
	join := `{"version":"qb.ir/v1","resource":"crm.people","limit":1,"select":[{"field":{"via":[{"relationship":"` + rel + `"}],"column":"code"}}]}`
	exists := `{"version":"qb.ir/v1","resource":"crm.people","limit":1,"select":[{"field":{"column":"name"}}],
		"where":{"op":"exists","path":[{"relationship":"` + rel + `"}]}}`
	if out, err := compile(t, f, join, "a"); err != nil || strings.Count(out.Text, `{"$eq":["$tenant_id","$$p1"]}`) != 2 {
		t.Fatalf("baseline join: %+v, %v", out, err)
	}

	for _, tc := range []struct {
		name string
		edit func(*schema.Snapshot, *schema.Overrides)
		ir   string
		code string
	}{
		{"field named like an operator", rename("$where"), sel("crm.people", "$where"), adapter.CodeUnsupported},
		{"field with the reserved prefix", rename("__qb_j1"), sel("crm.people", "__qb_j1"), adapter.CodeUnsupported},
		{"collection with a dollar sign", func(s *schema.Snapshot, o *schema.Overrides) {
			s.Resources[0].Name = "$cmd"
			o.DeclaredRelationships = nil
		}, sel("crm.$cmd", "name"), adapter.CodeUnsupported},
		{"join without a unique key", func(s *schema.Snapshot, _ *schema.Overrides) { s.Resources[1].UniqueKeys = nil }, join, adapter.CodeUnsafeJoin},
		{"join to another database", func(s *schema.Snapshot, o *schema.Overrides) {
			s.Resources[1].Schema = "geo"
			o.DeclaredRelationships[0].To.Resource = "geo.cities"
		}, join, adapter.CodeUnsupported},
		{"exists in another database", func(s *schema.Snapshot, o *schema.Overrides) {
			s.Resources[1].Schema = "geo"
			o.DeclaredRelationships[0].To.Resource = "geo.cities"
		}, exists, adapter.CodeUnsupported},
		{"join to a collection without the tenant column", func(s *schema.Snapshot, _ *schema.Overrides) {
			s.Resources[1].Columns = s.Resources[1].Columns[1:]
		}, join, adapter.CodeTenantScope},
		{"tenant column that is not text", func(s *schema.Snapshot, _ *schema.Overrides) {
			s.Resources[0].Columns[0].Category = schema.CategoryInteger
		}, sel("crm.people", "name"), adapter.CodeTenantScope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := compile(t, custom(t, tc.edit), tc.ir, "a")
			var ae *adapter.Error
			if out != nil || !errors.As(err, &ae) || ae.Code != tc.code {
				t.Fatalf("got %+v, %v; want %s", out, err, tc.code)
			}
		})
	}
	// exists does not need a unique key: it returns each row once anyway.
	if _, err := compile(t, custom(t, func(s *schema.Snapshot, _ *schema.Overrides) { s.Resources[1].UniqueKeys = nil }), exists, "a"); err != nil {
		t.Errorf("exists without a unique key: %v", err)
	}
	// A default output name comes from the schema and is checked as well.
	if _, err := compile(t, f, `{"version":"qb.ir/v1","resource":"crm.people","limit":1,"select":[{"field":{"column":"name"},"as":"__qb_x"}]}`, "a"); err == nil {
		t.Error("reserved alias accepted")
	}
}

func TestValuesMongoCannotRepresent(t *testing.T) {
	f := conformance.Load(t, "lab")
	where := func(column, value string) string {
		return `{"version":"qb.ir/v1","resource":"lab.samples","limit":1,"select":[{"field":{"column":"id"}}],
			"where":{"op":"gt","field":{"column":"` + column + `"},"value":"` + value + `"}}`
	}
	digits34 := "1234567890123456789012345678901.234"
	for _, tc := range []struct {
		column, value string
		ok            bool
	}{
		{"price", digits34, true},
		{"price", "-0.000" + strings.ReplaceAll(digits34, ".", ""), true},
		{"price", digits34 + "5", false},
		{"seen_at", "2026-01-01T00:00:00.123Z", true},
		{"seen_at", "2026-01-01T00:00:00.123400Z", false},
	} {
		_, err := compile(t, f, where(tc.column, tc.value), "")
		var ae *adapter.Error
		if tc.ok && err != nil || !tc.ok && (!errors.As(err, &ae) || ae.Code != adapter.CodeUnsupported || ae.Path != "/where/value") {
			t.Errorf("%s: %v", tc.value, err)
		}
	}
}

// TestOutputNamedID: MongoDB adds _id to every $project unless excluded, so
// an output with that name must not be excluded too.
func TestOutputNamedID(t *testing.T) {
	out, err := compile(t, conformance.Load(t, "lab"),
		`{"version":"qb.ir/v1","resource":"lab.samples","limit":1,"select":[{"field":{"column":"id"},"as":"_id"}]}`, "")
	if err != nil || !strings.Contains(out.Text, `{"$project":{"_id":{"$ifNull":["$id",null]}}}`) {
		t.Fatalf("%+v, %v", out, err)
	}
}

// TestOwnConditionsRunBeforeLookups: conditions on the resource itself must
// narrow the documents before related ones are fetched.
func TestOwnConditionsRunBeforeLookups(t *testing.T) {
	out, err := compile(t, conformance.Load(t, "shop"), `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}],
		"where":{"op":"and","args":[
			{"op":"eq","field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"tier"},"value":"gold"},
			{"op":"eq","field":{"column":"status"},"value":"paid"}]}}`, "a")
	if err != nil {
		t.Fatal(err)
	}
	status, lookup, tier := strings.Index(out.Text, `"$status"`), strings.Index(out.Text, `"$lookup"`), strings.Index(out.Text, `"$__qb_j1.tier"`)
	if status < 0 || status > lookup || lookup > tier {
		t.Errorf("order of stages: %s", out.Text)
	}
}

// bindVector is shared with the SDK test of mongoCommand, so both bind
// parameters identically.
type bindVector struct {
	Query struct {
		Dialect    string          `json:"dialect"`
		Text       string          `json:"text"`
		Parameters []adapter.Param `json:"parameters"`
		Columns    []any           `json:"columns"`
	} `json:"query"`
	Database string          `json:"database"`
	Command  json.RawMessage `json:"command"`
}

func TestBindVector(t *testing.T) {
	raw, err := os.ReadFile("testdata/bind.json")
	if err != nil {
		t.Fatal(err)
	}
	var v bindVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for i, p := range v.Query.Parameters {
		if p.Type == "long" { // JSON numbers decode as float64
			v.Query.Parameters[i].Value = int64(p.Value.(float64))
		}
	}
	db, cmd, err := Bind(v.Query.Text, v.Query.Parameters)
	if err != nil || db != v.Database {
		t.Fatalf("%q, %v", db, err)
	}
	var got, want any
	if json.Unmarshal(cmd, &got) != nil || json.Unmarshal(v.Command, &want) != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got  %s\nwant %s", cmd, v.Command)
	}
}

func TestBindRefusesOtherValues(t *testing.T) {
	text := `{"database":"d","collection":"c","pipeline":[]}`
	for _, p := range []adapter.Param{{Position: 1, Type: "string", Value: 1.5}, {Position: 1, Type: "long", Value: "1"},
		{Position: 1, Type: "javascript", Value: "x"}, {Position: 1, Type: "string", Value: map[string]any{"$ne": nil}}} {
		if _, _, err := Bind(text, []adapter.Param{p}); err == nil {
			t.Errorf("%+v accepted", p)
		}
	}
	for _, bad := range []string{`SELECT 1`, `{}`, `{"database":"d","collection":"c"}`} {
		if _, _, err := Bind(bad, nil); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
