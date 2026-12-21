package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
)

// scripted is the model engine over a provider that answers "orders" with
// statusIR and "revenue" with a clarification.
func scripted() (*intent.Engine, *llm.FakeProvider) {
	p := &llm.FakeProvider{Rules: []llm.Rule{
		{Match: "orders", Reply: envelope("query", statusIR, "", nil)},
		{Match: "revenue", Reply: envelope("clarification", "", "Which currency?", []string{"USD", "EUR"})},
	}}
	return intent.New(p, intent.DefaultConfig()), p
}

func (h *harness) generateAs(key, ds, roles, question string, execute bool) result {
	h.t.Helper()
	body := map[string]any{"datasource_id": ds, "question": question}
	if execute {
		body["options"] = map[string]any{"execute": true}
	}
	return h.do(call{method: "POST", path: "/v1/queries/generate", key: key, tenant: alpha, subject: "9001", headers: as(roles), body: body})
}

func stageNames(m map[string]any) string {
	var out []string
	for _, s := range m["stages"].([]any) {
		out = append(out, s.(map[string]any)["name"].(string))
	}
	return strings.Join(out, " ")
}

func TestGenerateAndExecute(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`[7,"pending"]`)}}}
	engine, _ := scripted()
	h := newHarness(t, harnessOpts{executor: x, engine: engine})
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)

	// Nothing runs unless it is asked for.
	plain := h.generateAs(h.keys.full, ds, "support", "orders", false).json(t)
	const planned = "schema retrieval generation recheck validation policy compilation"
	if plain["execution"] != nil || plain["mode"] != "generation_only" || stageNames(plain) != planned || len(x.calls) != 0 || len(h.trail.Take()) != 0 {
		t.Fatalf("%v, ran %d", plain, len(x.calls))
	}

	res := h.generateAs(h.keys.full, ds, "support", "orders", true)
	m := res.json(t)
	if res.status != 200 || m["mode"] != "execution" || m["plan_id"] != plain["plan_id"] || stageNames(m) != planned+" execution" {
		t.Fatalf("%d %s", res.status, res.body)
	}
	exec := m["execution"].(map[string]any)
	set := exec["result"].(map[string]any)
	if rows, _ := json.Marshal(set["rows"]); exec["status"] != "ok" || exec["error"] != nil || string(rows) != `[[7,"pending"]]` ||
		set["row_count"] != 1.0 || len(set["columns"].([]any)) != 2 {
		t.Errorf("%s", res.body)
	}
	// It is the same execution as the one of a client that sends the plan.
	viaGenerate := h.trail.Take()
	if r := h.query("execute", ds, "support", statusIR, map[string]any{"plan_id": m["plan_id"]}); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	direct := h.trail.Take()
	if len(x.calls) != 2 || x.calls[0].Text != x.calls[1].Text || x.calls[0].Tenant != x.calls[1].Tenant || x.calls[0].CredentialRef != x.calls[1].CredentialRef {
		t.Fatalf("%+v", x.calls)
	}
	strip := func(evs []audit.Event) []audit.Event {
		for i := range evs {
			evs[i].ExecutionID, evs[i].RequestID, evs[i].KeyID, evs[i].Duration = "", "", "", 0
		}
		return evs
	}
	if a, b := mustJSON(t, strip(viaGenerate)), mustJSON(t, strip(direct)); a != b || len(direct) != 2 {
		t.Errorf("audited differently:\n%s\n%s", a, b)
	}

	// A clarification has nothing to run.
	m = h.generateAs(h.keys.full, ds, "support", "revenue", true).json(t)
	if m["status"] != "clarification_needed" || m["execution"] != nil || stageNames(m) != "schema retrieval generation recheck" || len(h.trail.Take()) != 0 {
		t.Errorf("%v", m)
	}

	// A failure while running does not take the plan away.
	x.err = &adapter.ExecError{Reason: adapter.ExecTimeout, Detail: "SQLSTATE 57014"}
	res = h.generateAs(h.keys.full, ds, "support", "orders", true)
	m = res.json(t)
	exec = m["execution"].(map[string]any)
	if res.status != 200 || m["query"] == nil || exec["status"] != "error" || exec["result"] != nil ||
		exec["error"].(map[string]any)["code"] != string(apierror.CodeExecutionTimeout) || strings.Contains(string(res.body), "57014") {
		t.Errorf("%d %s", res.status, res.body)
	}
	// Without an audit entry nothing runs here either.
	h.trail.Fail(errors.New("down"))
	n := len(x.calls)
	m = h.generateAs(h.keys.full, ds, "support", "orders", true).json(t)
	if m["execution"].(map[string]any)["error"].(map[string]any)["code"] != string(apierror.CodeServiceUnavailable) || len(x.calls) != n {
		t.Errorf("ran without an audit entry: %v", m)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestGenerateAndExecuteRefusals: what can never run costs no model call.
func TestGenerateAndExecuteRefusals(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{}}}
	engine, model := scripted()
	h := newHarness(t, harnessOpts{executor: x, engine: engine})
	open, generation := executionShop(h, "no-policy"), h.createShop(alpha, "generation", "tenant_id")
	h.putPolicy(generation, 0, supportPolicy)
	for name, tc := range map[string]struct {
		key, ds  string
		code     apierror.Code
		recorded bool
	}{
		"no scope":        {h.keys.noExecute, open, apierror.CodeInsufficientScope, false},
		"no policy":       {h.keys.full, open, apierror.CodePolicyRequired, true},
		"generation only": {h.keys.full, generation, apierror.CodeExecutionDisabled, true},
	} {
		res := h.generateAs(tc.key, tc.ds, "support", "orders", true)
		if res.status != 403 || res.errorCode(t) != string(tc.code) {
			t.Errorf("%s: %d %s", name, res.status, res.body)
		}
		ev := h.trail.Take()
		if (len(ev) == 1) != tc.recorded || tc.recorded && (ev[0].Kind != audit.Refused || ev[0].Outcome != string(tc.code) || ev[0].DatasourceID != tc.ds) {
			t.Errorf("%s: recorded %+v", name, ev)
		}
	}
	if len(model.Calls()) != 0 || len(x.calls) != 0 {
		t.Errorf("%d model calls, %d executions", len(model.Calls()), len(x.calls))
	}
	if res := h.generateAs(h.keys.noExecute, open, "support", "orders", false); res.status != 200 {
		t.Errorf("without execute: %d %s", res.status, res.body)
	}
	if !slices.Contains(auth.AllScopes(), auth.ScopeQueryExecute) {
		t.Fatal("scope missing")
	}
}

// swapPolicies serves another policy from the n-th read on.
type swapPolicies struct {
	policy.Store
	n     int
	reads int
	then  policy.Record
}

func (s *swapPolicies) Get(ctx context.Context, tenant, id string) (policy.Record, error) {
	if s.reads++; s.n > 0 && s.reads >= s.n {
		return s.then, nil
	}
	return s.Store.Get(ctx, tenant, id)
}

// TestPolicyChangesBeforeExecution: the query was generated and checked, and
// then the policy changes. It must not run.
func TestPolicyChangesBeforeExecution(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{}}}
	engine, _ := scripted()
	var store *swapPolicies
	h := newHarness(t, harnessOpts{executor: x, engine: engine, edit: func(d *api.Deps) {
		store = &swapPolicies{Store: d.Policies}
		d.Policies = store
	}})
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	next, err := store.Store.Get(context.Background(), alpha, ds)
	if err != nil {
		t.Fatal(err)
	}
	next.Revision, next.SHA256 = 2, strings.Repeat("0", 64)
	// Reads: for the model, after the model, for the execution.
	store.reads, store.n, store.then = 0, 3, next
	res := h.generateAs(h.keys.full, ds, "support", "orders", true)
	m := res.json(t)
	if res.status != 200 || store.reads != 3 || m["execution"].(map[string]any)["error"].(map[string]any)["code"] != string(apierror.CodePlanChanged) || len(x.calls) != 0 {
		t.Fatalf("%d %s, %d reads, ran %d", res.status, res.body, store.reads, len(x.calls))
	}
	if ev := h.trail.Take(); len(ev) != 1 || ev[0].Outcome != string(apierror.CodePlanChanged) {
		t.Errorf("recorded %+v", ev)
	}
}
