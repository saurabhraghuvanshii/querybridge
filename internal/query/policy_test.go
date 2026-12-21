package query

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/filterurl"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func setPolicy(t *testing.T, p *Planner, id, doc string) {
	t.Helper()
	d, err := policy.Decode([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	cur, err := p.Policies.Get(context.Background(), principal.Tenant, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Policies.Put(context.Background(), principal.Tenant, id, cur.Revision, d, schema.Actor{}); err != nil {
		t.Fatal(err)
	}
}

func TestPlannerNeedsPolicyStore(t *testing.T) {
	p := planner(t)
	p.Policies = nil
	if _, err := p.Load(context.Background(), principal, ds); err == nil {
		t.Fatal("a missing policy store must not mean that there are no policies")
	}
}

type brokenStore struct{ policy.Store }

func (brokenStore) Get(context.Context, string, string) (policy.Record, error) {
	return policy.Record{}, policy.ErrIntegrity
}

func TestUnreadablePolicyFailsClosed(t *testing.T) {
	p := planner(t)
	p.Policies = brokenStore{}
	if _, err := p.Load(context.Background(), principal, ds); !errors.Is(err, policy.ErrIntegrity) {
		t.Fatalf("got %v", err)
	}
	if _, err := p.Authorize(context.Background(), principal, ds, json.RawMessage(`{}`), ""); !errors.Is(err, policy.ErrIntegrity) {
		t.Fatalf("got %v", err)
	}
}

// TestRowConditionsReachEveryAdapter: also through a hidden column, and an
// adapter that cannot apply them gets no query.
func TestRowConditionsReachEveryAdapter(t *testing.T) {
	p := planner(t) // hides customers.email
	setPolicy(t, p, ds.ID, `{"format":"qb.policy/v1","rules":[{"id":"a","roles":["*"],"resources":{"shop.customers":{"columns":["id"],
		"rows":{"op":"eq","field":{"column":"email"},"value":"a@example.com"}}}}]}`)
	raw := json.RawMessage(`{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"id"}}]}`)
	for kind, want := range map[string]string{
		"postgresql": `t0."email" = $2`, "mongodb": `{"$eq":["$email","$$p2"]}`, "efl": "email = :2",
	} {
		d := ds
		d.Kind = datasource.Kind(kind)
		plan, err := p.Plan(context.Background(), load(t, p, d), raw)
		if err != nil || !plan.Valid || !strings.Contains(plan.Query.Text, want) || plan.Query.Parameters[1].Value != "a@example.com" {
			t.Errorf("%s: %v %+v %+v", kind, err, plan.Issues, plan.Query)
		}
	}
	reg, err := adapter.NewRegistry(filterurl.Adapter{})
	if err != nil {
		t.Fatal(err)
	}
	p.Adapters = reg
	d := ds
	d.Kind = datasource.Kind(reg.Kinds()[0])
	plan, err := p.Plan(context.Background(), load(t, p, d), raw)
	if err != nil || plan.Valid || plan.Query != nil || len(plan.Issues) != 1 || plan.Issues[0].Code != adapter.CodeUnsupported ||
		strings.Contains(plan.Issues[0].Message, "email") {
		t.Errorf("adapter without row filters: %v %+v", err, plan)
	}
}

func TestPlanIDLeavesOutTheTime(t *testing.T) {
	p := planner(t)
	setPolicy(t, p, ds.ID, `{"format":"qb.policy/v1","rules":[{"id":"a","roles":["*"],"resources":{"*":{"columns":["*"]}}}]}`)
	raw := json.RawMessage(`{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}],
		"where":{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":-1}}}}`)
	plan, err := p.Plan(context.Background(), load(t, p, ds), raw)
	if err != nil || !plan.Valid {
		t.Fatal(err, plan.Issues)
	}
	p.Now = func() time.Time { return fixedNow.Add(48 * time.Hour) }
	later, err := p.Authorize(context.Background(), principal, ds, raw, plan.ID)
	if err != nil || later.ID != plan.ID || later.Query.Parameters[1].Value == plan.Query.Parameters[1].Value {
		t.Fatalf("%v: %s, %s", err, plan.ID, later.ID)
	}
	other := principal
	other.Subject = "someone-else"
	var ae *apierror.Error
	if _, err := p.Authorize(context.Background(), other, ds, raw, plan.ID); !errors.As(err, &ae) || ae.Code != apierror.CodePlanChanged {
		t.Fatalf("plan of another subject: %v", err)
	}
}
