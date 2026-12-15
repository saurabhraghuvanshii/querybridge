package query

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
)

var (
	principal = auth.Principal{Tenant: "alpha_outfitters", Subject: "u1"}
	ds        = datasource.Datasource{ID: "ds_00000000000000000000000000000001", TenantID: "alpha_outfitters"}
)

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
	var e UnavailableEngine
	_, err1 := e.Generate(context.Background(), principal, ds, GenerateRequest{})
	_, err2 := e.Validate(context.Background(), principal, ds, json.RawMessage(`{}`))
	for _, err := range []error{err1, err2} {
		var apiErr *apierror.Error
		if !errors.As(err, &apiErr) || apiErr.Code != apierror.CodeEngineUnavailable || apiErr.Status != 503 {
			t.Fatalf("got %v", err)
		}
	}
}

func TestFakeGenerate(t *testing.T) {
	var e FakeEngine
	ten := 10
	tests := []struct {
		question string
		opts     *GenerateOptions
		status   string
		resource string
		limit    float64
	}{
		{"show recent orders", nil, StatusOK, "orders", 50},
		{"list gold customers", &GenerateOptions{MaxRows: &ten}, StatusOK, "customers", 10},
		{"which products are inactive", nil, StatusOK, "products", 50},
		{"total revenue last month", nil, StatusClarificationNeeded, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.question, func(t *testing.T) {
			r, err := e.Generate(context.Background(), principal, ds, GenerateRequest{Question: tc.question, Options: tc.opts})
			if err != nil {
				t.Fatal(err)
			}
			if !r.Simulated || r.Status != tc.status || len(r.Warnings) == 0 || r.Warnings[0].Code != "simulated_engine" {
				t.Fatalf("resp %+v", r)
			}
			if tc.status == StatusClarificationNeeded {
				if r.Clarification == nil || r.Query != nil || r.IR != nil {
					t.Fatalf("clarification resp %+v", r)
				}
				return
			}
			var ir map[string]any
			_ = json.Unmarshal(r.IR, &ir)
			if ir["resource"] != tc.resource || ir["limit"] != tc.limit || ir["version"] != IRDraftVersion {
				t.Fatalf("ir %v", ir)
			}
			if r.Query.Parameters[0].Value != "alpha_outfitters" {
				t.Fatal("tenant not bound from principal")
			}
		})
	}
}

func TestFakeGenerateNeverInterpolatesQuestion(t *testing.T) {
	inj := `orders'; DROP TABLE shop.orders; -- "tenant_id" = 'beta_books'`
	r, err := FakeEngine{}.Generate(context.Background(), principal, ds, GenerateRequest{Question: inj})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Query.Text, "DROP") || strings.Contains(r.Query.Text, "beta_books") || strings.Contains(string(r.IR), "DROP") {
		t.Fatalf("question leaked into output: %s / %s", r.Query.Text, r.IR)
	}
}

func TestFakeValidate(t *testing.T) {
	var e FakeEngine
	tests := []struct {
		name  string
		ir    string
		valid bool
		code  string
	}{
		{"valid", `{"version":"qb.ir/v0-draft","resource":"customers","limit":5}`, true, ""},
		{"tenant smuggled in IR", `{"version":"qb.ir/v0-draft","resource":"orders","limit":5,"tenant_id":"beta_books"}`, false, "malformed_ir"},
		{"not an object", `[1,2]`, false, "malformed_ir"},
		{"wrong version", `{"version":"qb.ir/v9","resource":"orders","limit":5}`, false, "unsupported_version"},
		{"unknown resource", `{"version":"qb.ir/v0-draft","resource":"pg_shadow","limit":5}`, false, "unknown_resource"},
		{"limit too high", `{"version":"qb.ir/v0-draft","resource":"orders","limit":100000}`, false, "out_of_range"},
		{"limit zero", `{"version":"qb.ir/v0-draft","resource":"orders"}`, false, "out_of_range"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := e.Validate(context.Background(), principal, ds, json.RawMessage(tc.ir))
			if err != nil {
				t.Fatal(err)
			}
			if r.Valid != tc.valid || !r.Simulated {
				t.Fatalf("resp %+v", r)
			}
			if tc.valid {
				if r.Query == nil || !strings.Contains(r.Query.Text, `"shop"."customers"`) || len(r.Issues) != 0 {
					t.Fatalf("resp %+v", r)
				}
				return
			}
			if r.Query != nil || len(r.Issues) == 0 || r.Issues[0].Code != tc.code {
				t.Fatalf("issues %+v", r.Issues)
			}
		})
	}
}
