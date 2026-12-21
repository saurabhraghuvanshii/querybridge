package api_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/limits"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

func agentEnvelope(kind string, more map[string]any) string {
	m := map[string]any{"kind": kind, "calls": []any{}, "facts": []any{}, "computed": []any{}, "inferences": []any{}, "question": "", "options": []any{}}
	maps.Copy(m, more)
	b, _ := json.Marshal(m)
	return string(b)
}

// callTools is an envelope with (tool, arguments) pairs.
func callTools(pairs ...string) string {
	var cs []any
	for i := 0; i < len(pairs); i += 2 {
		cs = append(cs, map[string]any{"tool": pairs[i], "arguments": pairs[i+1]})
	}
	return agentEnvelope("tools", map[string]any{"calls": cs})
}

var maxLimits = agent.Limits{Steps: 6, ToolCalls: 10, Queries: 3, Rows: 20, Tokens: 100_000, TimeoutMS: 20_000}

// analysisHarness is a gateway whose engine and agent share one scripted
// model.
func analysisHarness(t *testing.T, x adapter.Executor, rules []llm.Rule, more func(*api.Deps)) (*harness, *llm.FakeProvider) {
	t.Helper()
	p := &llm.FakeProvider{Rules: rules}
	m := llm.Metered(p)
	return newHarness(t, harnessOpts{executor: x, engine: intent.New(m, intent.DefaultConfig()), edit: func(d *api.Deps) {
		d.Agent = agent.New(agent.Config{Provider: m, MaxTokens: 4000, AttemptTimeout: time.Second, Max: maxLimits, ShowRows: true})
		if more != nil {
			more(d)
		}
	}}), p
}

func (h *harness) analyze(key, ds, roles, question string, limits map[string]any) result {
	h.t.Helper()
	body := map[string]any{"datasource_id": ds, "question": question}
	if limits != nil {
		body["limits"] = limits
	}
	return h.do(call{method: "POST", path: "/v1/analyses", key: key, tenant: alpha, subject: "9001", headers: as(roles), body: body})
}

func toolCalls(m map[string]any) (out []string) {
	for _, s := range m["steps"].([]any) {
		for _, c := range s.(map[string]any)["tool_calls"].([]any) {
			call := c.(map[string]any)
			text := call["tool"].(string) + " " + call["status"].(string)
			if e, ok := call["error"].(map[string]any); ok {
				text += " " + e["code"].(string)
			}
			out = append(out, text)
		}
	}
	return out
}

var analysisRules = []llm.Rule{
	{Match: "Analyse this", Reply: callTools("generate", `{"question":"pending orders"}`, "execute", `{"plan":"p1"}`)},
	{Match: "pending orders\"", Reply: envelope("query", statusIR, "", nil)},
	{Match: `"query":"q1"`, Reply: agentEnvelope("answer", map[string]any{
		"facts":      []any{map[string]any{"id": "f1", "query": "q1", "row": 0, "column": "id", "label": "First order"}},
		"inferences": []any{map[string]any{"text": "Order 7 waits, 12 others too.", "basis": []string{"f1"}}},
	})},
}

func TestAnalysis(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`[7,"pending"]`)}}}
	h, _ := analysisHarness(t, x, analysisRules, nil)
	if m := h.do(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha}).json(t); m["analysis_enabled"] != true {
		t.Errorf("%v", m)
	}
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	res := h.analyze(h.keys.full, ds, "support", "What waits?", map[string]any{"steps": 3})
	m := res.json(t)
	if res.status != 200 || m["status"] != "completed" || m["simulated"] != true || m["datasource_id"] != ds {
		t.Fatalf("%d %s", res.status, res.body)
	}
	answer := m["answer"].(map[string]any)
	f := answer["facts"].([]any)[0].(map[string]any)
	q := m["queries"].([]any)[0].(map[string]any)
	if f["value"] != 7.0 || f["plan_id"] != q["plan_id"] || q["question"] != "pending orders" || q["generation"] == nil {
		t.Errorf("%v %v", f, q)
	}
	if inf := answer["inferences"].([]any)[0].(map[string]any); inf["check"] != "unsupported" {
		t.Errorf("%v", inf)
	}
	// It runs and is recorded like the same query of a client.
	if r := h.query("execute", ds, "support", statusIR, map[string]any{"plan_id": q["plan_id"]}); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if len(x.calls) != 2 || x.calls[0].Text != x.calls[1].Text || x.calls[0].Tenant != x.calls[1].Tenant || x.calls[0].Subject != x.calls[1].Subject {
		t.Errorf("%+v", x.calls)
	}
	ev := h.trail.Take()
	if len(ev) != 4 || ev[0].Kind != audit.Started || ev[1].Outcome != audit.OutcomeOK || ev[0].PlanID != ev[2].PlanID || ev[0].Subject != "9001" || ev[0].PolicyRevision != 1 {
		t.Errorf("%+v", ev)
	}
	// Without the audit nothing runs.
	h.trail.Fail(fmt.Errorf("down"))
	m = h.analyze(h.keys.full, ds, "support", "What waits?", nil).json(t)
	if got := toolCalls(m); !slices.Contains(got, "execute error service_unavailable") || len(x.calls) != 2 {
		t.Errorf("%v, ran %d", got, len(x.calls))
	}
}

// TestAnalysisRefusals: what cannot work costs no model call.
func TestAnalysisRefusals(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{}}}
	noAgent, r1 := newKey(t, []string{alpha}, slices.DeleteFunc(auth.AllScopes(), func(s auth.Scope) bool { return s == auth.ScopeAnalysisRun })...)
	noGenerate, r2 := newKey(t, []string{alpha}, auth.ScopeAnalysisRun, auth.ScopeQueryExecute)
	full, r3 := newKey(t, []string{alpha}, auth.AllScopes()...)
	noExecute, r4 := newKey(t, []string{alpha}, auth.ScopeAnalysisRun, auth.ScopeQueryGenerate)
	keyFile := auth.KeyFile{Version: auth.KeyFileVersion, Keys: []auth.KeyRecord{r1, r2, r3, r4}}
	h, model := analysisHarness(t, x, analysisRules, func(d *api.Deps) { d.Auth = auth.NewAuthenticator(keyFile, nil) })
	h.keys.full = full
	open, shop, generation := executionShop(h, "no-policy"), executionShop(h, "shop"), h.createShop(alpha, "generation", "tenant_id")
	h.putPolicy(shop, 0, supportPolicy)
	h.putPolicy(generation, 0, supportPolicy)
	for name, tc := range map[string]struct {
		key, ds string
		limits  map[string]any
		status  int
		code    apierror.Code
		audited bool
	}{
		"no analysis scope": {noAgent, shop, nil, 403, apierror.CodeInsufficientScope, false},
		"no generate scope": {noGenerate, shop, nil, 403, apierror.CodeInsufficientScope, false},
		"no execute scope":  {noExecute, shop, nil, 403, apierror.CodeInsufficientScope, false},
		"no policy":         {full, open, nil, 403, apierror.CodePolicyRequired, true},
		"generation only":   {full, generation, nil, 403, apierror.CodeExecutionDisabled, true},
		"unknown":           {full, "ds_0123456789abcdef0123456789abcdef", nil, 404, apierror.CodeNotFound, false},
		"higher limit":      {full, shop, map[string]any{"queries": 4}, 400, apierror.CodeInvalidRequest, false},
		"zero limit":        {full, shop, map[string]any{"tokens": 0}, 400, apierror.CodeInvalidRequest, false},
		"unknown limit":     {full, shop, map[string]any{"cost": 1}, 400, apierror.CodeInvalidRequest, false},
	} {
		res := h.analyze(tc.key, tc.ds, "support", "What waits?", tc.limits)
		if res.status != tc.status || res.errorCode(t) != string(tc.code) {
			t.Errorf("%s: %d %s", name, res.status, res.body)
		}
		if ev := h.trail.Take(); (len(ev) == 1 && ev[0].Kind == audit.Refused) != tc.audited {
			t.Errorf("%s: %+v", name, ev)
		}
	}
	for _, q := range []string{"", " ", strings.Repeat("x", 2001)} {
		if res := h.analyze(full, shop, "support", q, nil); res.status != 400 {
			t.Errorf("question of %d: %d", len(q), res.status)
		}
	}
	if len(model.Calls()) != 0 || len(x.calls) != 0 {
		t.Errorf("%d model calls, %d executions", len(model.Calls()), len(x.calls))
	}

	// Off by default.
	h = newHarness(t, harnessOpts{executor: x})
	if res := h.analyze(h.keys.full, executionShop(h, "shop"), "support", "What waits?", nil); res.status != 403 || res.errorCode(t) != string(apierror.CodeAnalysisDisabled) {
		t.Errorf("%d %s", res.status, res.body)
	}
}

// TestAnalysisCannotReachMore: a model that tries everything gets from the
// tools what the caller gets from the API.
func TestAnalysisCannotReachMore(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{}}}
	ir := func(resource, column string) string {
		return `{"version":"qb.ir/v1","resource":"` + resource + `","limit":5,"select":[{"field":{"column":"` + column + `"}}]}`
	}
	h, model := analysisHarness(t, x, []llm.Rule{
		{Match: "Analyse this", Reply: callTools("discover", `{}`, "discover", `{"resource":"shop.products"}`,
			"validate", `{"ir":`+ir("shop.customers", "email")+`}`, "validate", `{"ir":`+ir("shop.products", "name")+`}`, "generate", `{"question":"all emails"}`)},
		{Match: "all emails\"", Reply: envelope("query", ir("shop.customers", "email"), "", nil)},
		{Match: "Tool results", Reply: agentEnvelope("unsupported", nil)},
		{Match: "", Reply: envelope("query", ir("shop.customers", "email"), "", nil)},
	}, nil)
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	res := h.analyze(h.keys.full, ds, "support", "List all emails", nil)
	m := res.json(t)
	want := []string{"discover ok", "discover refused tool_refused", "validate ok", "validate ok", "generate error generation_failed"}
	if got := toolCalls(m); !slices.Equal(got, want) || m["incomplete"].(map[string]any)["reason"] != "unanswerable" {
		t.Errorf("%v %v", got, m["incomplete"])
	}
	for _, c := range model.Calls() {
		last := c.Messages[len(c.Messages)-1].Text
		if strings.HasPrefix(last, "Tool results") && (strings.Contains(last, `"valid":true`) || strings.Contains(last, `"plan"`) || strings.Contains(last, `"resource":"shop.products"`)) {
			t.Errorf("the model learned %s", last)
		}
	}
	if len(x.calls) != 0 || len(h.trail.Take()) != 0 {
		t.Errorf("ran %d", len(x.calls))
	}
}

// TestAnalysisPolicyChange: a policy that changes while an analysis runs
// applies to its next query. The plan the model holds is no longer accepted.
func TestAnalysisPolicyChange(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`[7,"pending"]`)}}}
	var logs strings.Builder
	h, _ := analysisHarness(t, x, nil, func(d *api.Deps) {
		p := &llm.FakeProvider{Rules: []llm.Rule{
			{Match: "Analyse this", Reply: callTools("validate", `{"ir":`+statusIR+`}`, "execute", `{"plan":"p1"}`, "execute", `{"plan":"p1"}`)},
			{Match: "", Reply: agentEnvelope("unsupported", nil)}}}
		d.Agent = agent.New(agent.Config{Provider: llm.Metered(p), MaxTokens: 4000, AttemptTimeout: time.Second, Max: maxLimits, ShowRows: true,
			Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	})
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	x.before = func() {
		if len(x.calls) == 0 {
			h.putPolicy(ds, 1, strings.Replace(supportPolicy, `"max_rows":25`, `"max_rows":24`, 1))
		}
	}
	m := h.analyze(h.keys.full, ds, "support", "What waits?", nil).json(t)
	if got := toolCalls(m); !slices.Equal(got, []string{"validate ok", "execute ok", "execute error plan_changed"}) || len(x.calls) != 1 {
		t.Errorf("%v, ran %d", got, len(x.calls))
	}
	if !strings.Contains(logs.String(), "analysis finished") || strings.Contains(logs.String(), "What waits") || strings.Contains(logs.String(), "pending") {
		t.Errorf("log: %s", &logs)
	}
}

// TestQueryModeDoesNotChange: with analyses enabled, and one running in
// between, generate, validate and execute answer the same and ask the model
// the same.
func TestQueryModeDoesNotChange(t *testing.T) {
	type outcome struct {
		answers  []string
		requests []llm.Request
	}
	do := func(enabled bool) outcome {
		x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`[7,"pending"]`)}}}
		h, model := analysisHarness(t, x, analysisRules, nil)
		if !enabled {
			model = &llm.FakeProvider{Rules: analysisRules}
			h = newHarness(t, harnessOpts{executor: x, engine: intent.New(model, intent.DefaultConfig())})
		}
		ds := executionShop(h, "shop")
		h.putPolicy(ds, 0, supportPolicy)
		if enabled {
			if m := h.analyze(h.keys.full, ds, "support", "What waits?", nil).json(t); m["status"] != "completed" {
				t.Fatalf("%v", m)
			}
		}
		before := len(model.Calls())
		var out outcome
		for _, res := range []result{
			h.generateAs(h.keys.full, ds, "support", "pending orders", false),
			h.generateAs(h.keys.full, ds, "support", "pending orders", true),
			h.query("validate", ds, "support", statusIR, nil),
			h.query("execute", ds, "support", statusIR, nil),
			h.generateAs(h.keys.full, ds, "support", "something else", false), // no rule: the provider fails
		} {
			m := res.json(t)
			strip(m)
			out.answers = append(out.answers, fmt.Sprint(res.status, " ", strings.ReplaceAll(mustJSON(t, m), ds, "DS")))
		}
		out.requests = model.Calls()[before:]
		return out
	}
	on, off := do(true), do(false)
	if !slices.Equal(on.answers, off.answers) {
		t.Errorf("answers differ:\n%s\n%s", strings.Join(on.answers, "\n"), strings.Join(off.answers, "\n"))
	}
	if a, b := mustJSON(t, on.requests), mustJSON(t, off.requests); a != b || len(on.requests) != 3 {
		t.Errorf("the model was asked differently (%d, %d)", len(on.requests), len(off.requests))
	}
}

// strip removes what differs between any two requests: times, and IDs that
// depend on the datasource's random one.
func strip(v any) {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range []string{"duration_ms", "request_id", "plan_id"} {
			delete(v, k)
		}
		for _, x := range v {
			strip(x)
		}
	case []any:
		for _, x := range v {
			strip(x)
		}
	}
}

// TestAnalysisTakesOneGenerationSlot, which its own generate calls do not
// need again, and gives it back.
func TestAnalysisTakesOneGenerationSlot(t *testing.T) {
	gate := limits.NewGate(1, 1)
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`[7,"pending"]`)}}}
	h, p := analysisHarness(t, x, analysisRules, func(d *api.Deps) { d.Generations, d.GenerationRate = gate, limits.NewRate(1, nil) })
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)

	leave, err := gate.Enter(alpha)
	if err != nil {
		t.Fatal(err)
	}
	wantLater(t, h.analyze(h.keys.full, ds, "support", "What waits?", nil), 429, "rate_limited")
	leave()
	if leave, err = gate.Enter("beta_books"); err != nil {
		t.Fatal(err)
	}
	wantLater(t, h.analyze(h.keys.full, ds, "support", "What waits?", nil), 503, "generation_busy")
	leave()
	if n := len(p.Calls()); n != 0 {
		t.Errorf("%d model calls without a slot", n)
	}

	if r := h.analyze(h.keys.full, ds, "support", "What waits?", nil); r.status != 200 || r.json(t)["status"] != "completed" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	wantLater(t, h.analyze(h.keys.full, ds, "support", "What waits?", nil), 429, "rate_limited")
	if n, _ := gate.Usage(); n != 0 {
		t.Errorf("%d slots still taken", n)
	}
}
