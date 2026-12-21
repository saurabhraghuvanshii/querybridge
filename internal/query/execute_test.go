package query

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
)

type recorder struct{ ran []adapter.Execution }

func (r *recorder) Execute(_ context.Context, x adapter.Execution) (*adapter.Result, error) {
	r.ran = append(r.ran, x)
	return &adapter.Result{}, nil
}

// TestOnlyAuthorizedPlansRun: a valid plan is not enough.
func TestOnlyAuthorizedPlansRun(t *testing.T) {
	ctx, x := context.Background(), &recorder{}
	p := planner(t)
	var err error
	if p.Adapters, err = builtin.New(nil, x); err != nil {
		t.Fatal(err)
	}
	setPolicy(t, p, ds.ID, `{"format":"qb.policy/v1","rules":[{"id":"all","roles":["*"],"resources":{"shop.orders":{"columns":["id"]}}}]}`)
	raw := json.RawMessage(`{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}]}`)
	plan, err := p.Plan(ctx, load(t, p, ds), raw)
	if err != nil || !plan.Valid {
		t.Fatalf("%+v %v", plan.Issues, err)
	}
	changed, changedErr := p.Authorize(ctx, principal, ds, raw, "plan_of_someone_else")
	if changedErr == nil {
		t.Fatal("foreign plan ID accepted")
	}
	for name, refused := range map[string]Plan{"empty": {}, "only validated": plan, "changed": changed} {
		if _, err := p.Execute(ctx, refused); err == nil || len(x.ran) != 0 {
			t.Errorf("%s: %v, ran %v", name, err, x.ran)
		}
	}

	own, ref := ds, "env:QB_DSN_ALPHA_OUTFITTERS__SHOP"
	own.CredentialRef = &ref
	if plan, err = p.Authorize(ctx, principal, own, raw, plan.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Execute(ctx, plan); err != nil || len(x.ran) != 1 {
		t.Fatalf("%v, ran %v", err, x.ran)
	}
	if got := x.ran[0]; got.Tenant != principal.Tenant || got.Subject != principal.Subject || got.CredentialRef != ref ||
		got.Text != plan.Query.Text || !slices.Equal(got.Schemas, []string{"shop"}) || len(got.Params) != 2 || len(got.Columns) != 1 {
		t.Errorf("%+v", got)
	}

	// Without an executor for the kind nothing runs either.
	if p.Adapters, err = builtin.New(nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Execute(ctx, plan); err == nil {
		t.Error("executed without an executor")
	}
}
