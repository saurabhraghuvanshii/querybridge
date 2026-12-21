package query

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

var (
	principal  = auth.Principal{Tenant: "alpha_outfitters", Subject: "u1"}
	tenantCol  = "tenant_id"
	ds         = datasource.Datasource{ID: "ds_00000000000000000000000000000001", TenantID: "alpha_outfitters", Kind: datasource.KindPostgreSQL, TenantColumn: &tenantCol}
	unscopedDS = datasource.Datasource{ID: "ds_00000000000000000000000000000002", TenantID: "alpha_outfitters", Kind: datasource.KindPostgreSQL}
	fixedNow   = time.Date(2026, 3, 15, 10, 30, 0, 0, time.UTC)
)

func shopSnapshot(t *testing.T) schema.Snapshot {
	t.Helper()
	raw, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var s schema.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// planner returns a Planner whose registry holds the shop snapshot for ds
// and unscopedDS, plus overrides hiding customers.email for ds.
func planner(t *testing.T) *Planner {
	t.Helper()
	reg := schema.NewMemoryRegistry(func(_ context.Context, tenant, id string) bool {
		return tenant == "alpha_outfitters" && (id == ds.ID || id == unscopedDS.ID || id == "ds_00000000000000000000000000000003")
	})
	ctx := context.Background()
	for _, id := range []string{ds.ID, unscopedDS.ID} {
		if _, _, err := reg.PutSnapshot(ctx, "alpha_outfitters", id, schema.MethodUpload, shopSnapshot(t), schema.Actor{App: "a", Subject: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	o := schema.Overrides{Resources: map[string]schema.ResourceOverride{
		"shop.customers": {Columns: map[string]schema.ColumnOverride{"email": {Hidden: true}}}}}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.PutOverrides(ctx, "alpha_outfitters", ds.ID, 0, o, schema.Actor{}); err != nil {
		t.Fatal(err)
	}
	adapters, err := builtin.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	policies := policy.NewMemoryStore(func(_ context.Context, tenant, _ string) bool { return tenant == "alpha_outfitters" })
	return &Planner{Registry: reg, Policies: policies, Adapters: adapters, Now: func() time.Time { return fixedNow }}
}

func load(t *testing.T, p *Planner, d datasource.Datasource) *SchemaContext {
	t.Helper()
	sc, err := p.Load(context.Background(), principal, d)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func TestNewEngine(t *testing.T) {
	for name, want := range map[string]string{"": EngineUnavailable, "unavailable": EngineUnavailable, "fake": EngineFake} {
		e, err := NewEngine(name)
		if err != nil || e.Name() != want {
			t.Fatalf("NewEngine(%q) = %v, %v", name, e, err)
		}
	}
	if _, err := NewEngine("openai"); err == nil {
		t.Fatal("unknown engine accepted")
	}
}

func TestUnavailableEngineFailsClosed(t *testing.T) {
	_, err := UnavailableEngine{}.Generate(context.Background(), GenerateInput{Principal: principal, Datasource: ds, Schema: &schema.Effective{}})
	var apiErr *apierror.Error
	if !errors.As(err, &apiErr) || apiErr.Code != apierror.CodeEngineUnavailable || apiErr.Status != 503 {
		t.Fatalf("got %v", err)
	}
}

func TestLoadRequiresRegisteredSchema(t *testing.T) {
	p := planner(t)
	_, err := p.Load(context.Background(), principal, datasource.Datasource{ID: "ds_00000000000000000000000000000003"})
	var apiErr *apierror.Error
	if !errors.As(err, &apiErr) || apiErr.Code != apierror.CodeSchemaNotRegistered || apiErr.Status != 409 {
		t.Fatalf("got %v", err)
	}
	sc := load(t, p, ds)
	if sc.Ref.SnapshotVersion != 1 || sc.Ref.OverridesRevision != 1 || len(sc.Ref.SnapshotSHA256) != 64 || sc.Ref.EffectiveSHA256 == sc.Ref.SnapshotSHA256 {
		t.Fatalf("schema ref %+v", sc.Ref)
	}
}

func TestFakeGenerateProducesValidIR(t *testing.T) {
	p := planner(t)
	sc := load(t, p, ds)
	ten := 10
	tests := []struct {
		question string
		opts     *GenerateOptions
		status   string
		resource string
		limit    float64
	}{
		{"show recent orders", nil, StatusOK, "shop.orders", 50},
		{"list gold customers", &GenerateOptions{MaxRows: &ten}, StatusOK, "shop.customers", 10},
		{"which products are inactive", nil, StatusOK, "shop.products", 50},
		{"anything at all", nil, StatusOK, "shop.order_items", 50},
		{"total revenue last month", nil, StatusClarificationNeeded, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.question, func(t *testing.T) {
			r, err := FakeEngine{}.Generate(context.Background(), GenerateInput{Principal: principal, Datasource: ds, Schema: &sc.Effective, Request: GenerateRequest{Question: tc.question, Options: tc.opts}})
			if err != nil {
				t.Fatal(err)
			}
			if !r.Simulated || r.Status != tc.status || len(r.Warnings) == 0 || r.Warnings[0].Code != "simulated_engine" {
				t.Fatalf("resp %+v", r)
			}
			if tc.status == StatusClarificationNeeded {
				if r.Clarification == nil || r.IR != nil {
					t.Fatalf("clarification resp %+v", r)
				}
				return
			}
			var doc map[string]any
			_ = json.Unmarshal(r.IR, &doc)
			if doc["resource"] != tc.resource || doc["limit"] != tc.limit || doc["version"] != ir.Version {
				t.Fatalf("ir %v", doc)
			}
			if strings.Contains(string(r.IR), "tenant_id") {
				t.Fatalf("fake engine projected the tenant column: %s", r.IR)
			}
			plan, err := p.Plan(context.Background(), sc, r.IR)
			if err != nil || !plan.Valid {
				t.Fatalf("fake IR invalid: %v %+v", err, plan.Issues)
			}
			if plan.Query.Parameters[0].Value != "alpha_outfitters" {
				t.Fatal("tenant not bound from principal")
			}
		})
	}
}

func TestFakeGenerateNeverInterpolatesQuestion(t *testing.T) {
	p := planner(t)
	sc := load(t, p, ds)
	inj := `orders'; DROP TABLE shop.orders; -- "tenant_id" = 'beta_books'`
	r, err := FakeEngine{}.Generate(context.Background(), GenerateInput{Principal: principal, Datasource: ds, Schema: &sc.Effective, Request: GenerateRequest{Question: inj}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := p.Plan(context.Background(), sc, r.IR)
	if err != nil || !plan.Valid {
		t.Fatal(err, plan.Issues)
	}
	if strings.Contains(plan.Query.Text, "DROP") || strings.Contains(plan.Query.Text, "beta_books") || strings.Contains(string(r.IR), "DROP") {
		t.Fatalf("question leaked into output: %s / %s", plan.Query.Text, r.IR)
	}
}

func TestPlan(t *testing.T) {
	p := planner(t)
	sc := load(t, p, ds)
	tests := []struct {
		name  string
		ir    string
		valid bool
		code  string
	}{
		{"valid", `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"id"}}]}`, true, ""},
		{"draft IR is no longer accepted", `{"version":"qb.ir/v0-draft","resource":"customers","limit":5}`, false, ir.CodeUnsupportedVersion},
		{"tenant smuggled in IR", `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"tenant_id":"beta_books","select":[{"field":{"column":"id"}}]}`, false, ir.CodeForbiddenField},
		{"not an object", `[1,2]`, false, ir.CodeMalformed},
		{"hidden column", `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"email"}}]}`, false, ir.CodeUnknownColumn},
		{"limit too high", `{"version":"qb.ir/v1","resource":"shop.orders","limit":100000,"select":[{"field":{"column":"id"}}]}`, false, ir.CodeOutOfRange},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := p.Plan(context.Background(), sc, json.RawMessage(tc.ir))
			if err != nil {
				t.Fatal(err)
			}
			if r.Valid != tc.valid {
				t.Fatalf("plan %+v", r)
			}
			if tc.valid {
				if r.Query == nil || !strings.Contains(r.Query.Text, `"shop"."customers"`) || len(r.Issues) != 0 ||
					len(r.Query.Columns) != 1 || r.Query.Columns[0].Name != "id" || !strings.Contains(string(r.IR), `"timezone":"UTC"`) {
					t.Fatalf("plan %+v", r)
				}
				return
			}
			if r.Query != nil || r.IR != nil || len(r.Issues) == 0 || r.Issues[0].Code != tc.code {
				t.Fatalf("issues %+v", r.Issues)
			}
		})
	}
}

func TestPlanTenantScoping(t *testing.T) {
	p := planner(t)
	plan := `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}]}`
	scoped, err := p.Plan(context.Background(), load(t, p, ds), json.RawMessage(plan))
	if err != nil || !scoped.Valid || !strings.Contains(scoped.Query.Text, `t0."tenant_id" = $1::text`) || len(scoped.Warnings) != 1 || scoped.Warnings[0].Code != WarnNoPolicy {
		t.Fatalf("scoped: %v %+v", err, scoped)
	}
	unscoped, err := p.Plan(context.Background(), load(t, p, unscopedDS), json.RawMessage(plan))
	if err != nil || !unscoped.Valid || strings.Contains(unscoped.Query.Text, "tenant_id") ||
		len(unscoped.Warnings) != 2 || unscoped.Warnings[0].Code != WarnNotTenantScoped {
		t.Fatalf("unscoped: %v %+v", err, unscoped)
	}
	// A tenant column the resource does not have fails closed as an issue.
	other := "org_id"
	odd := ds
	odd.TenantColumn = &other
	r, err := p.Plan(context.Background(), load(t, p, odd), json.RawMessage(plan))
	if err != nil || r.Valid || r.Issues[0].Code != "tenant_scope_unavailable" || r.Query != nil {
		t.Fatalf("missing tenant column: %v %+v", err, r)
	}
}

func TestPlanRelativeTimeUsesClock(t *testing.T) {
	p := planner(t)
	r, err := p.Plan(context.Background(), load(t, p, ds), json.RawMessage(`{"version":"qb.ir/v1","resource":"shop.orders","limit":5,
		"select":[{"field":{"column":"id"}}],"where":{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":-1}}}}`))
	if err != nil || !r.Valid || r.Query.Parameters[1].Value != "2026-03-14T00:00:00Z" {
		t.Fatalf("%v %+v", err, r.Query)
	}
}

func TestIRLimitMatchesAPI(t *testing.T) {
	if ir.MaxLimit != MaxRowsLimit {
		t.Fatalf("ir.MaxLimit %d != MaxRowsLimit %d", ir.MaxLimit, MaxRowsLimit)
	}
}

// TestPlanUsesTheAdapterOfTheKind: the same IR and schema give the query
// language of the datasource, and refusals come back as issues.
func TestPlanUsesTheAdapterOfTheKind(t *testing.T) {
	p := planner(t)
	const rows = `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}]}`
	const count = `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"aggregates":[{"fn":"count","as":"n"}]}`
	for _, tc := range []struct {
		kind    datasource.Kind
		ir      string
		dialect string // "" = refused
		text    string
	}{
		{"postgresql", rows, "postgresql", `t0."tenant_id" = $1::text`},
		{"mongodb", rows, "mongodb", `{"$eq":["$tenant_id","$$p1"]}`},
		{"efl", rows, "efl/1", "WHERE tenant_id = :1"},
		{"mongodb", count, "mongodb", `"$facet"`},
		{"efl", count, "", ""},
	} {
		d := ds
		d.Kind = tc.kind
		r, err := p.Plan(context.Background(), load(t, p, d), json.RawMessage(tc.ir))
		if err != nil {
			t.Fatalf("%s: %v", tc.kind, err)
		}
		if tc.dialect == "" {
			if r.Valid || r.Query != nil || r.IR != nil || len(r.Issues) != 1 || r.Issues[0].Code != "unsupported_by_adapter" {
				t.Errorf("%s: %+v", tc.kind, r)
			}
			continue
		}
		if !r.Valid || r.Query.Dialect != tc.dialect || !strings.Contains(r.Query.Text, tc.text) ||
			r.Query.Parameters[0].Value != principal.Tenant || len(r.Query.Columns) != 1 {
			t.Errorf("%s: %+v", tc.kind, r.Query)
		}
	}

	// A datasource whose adapter was removed from the gateway.
	d := ds
	d.Kind = "gone"
	_, err := p.Plan(context.Background(), load(t, p, d), json.RawMessage(rows))
	var ae *apierror.Error
	if !errors.As(err, &ae) || ae.Status != 503 || ae.Code != apierror.CodeServiceUnavailable {
		t.Errorf("unknown kind: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Plan(ctx, load(t, p, ds), json.RawMessage(rows)); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}
