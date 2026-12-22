//go:build integration

package integration

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// Query mode from question to rows: the scripted provider in place of a
// model, everything else real, over HTTP.

const (
	orderCustomer = `{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}`
	refundOrder   = `{"relationship":"shop.refunds.refunds_tenant_id_order_id_fkey"}`

	shippedIR = `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}},{"field":{"column":"total_amount"}}],
	  "where":{"op":"eq","field":{"column":"status"},"value":"shipped"},"order_by":[{"field":{"column":"id"}}]}`
	goldIR = `{"version":"qb.ir/v1","resource":"shop.orders","limit":20,"select":[{"field":{"column":"id"}},{"field":{"via":[` + orderCustomer + `],"column":"full_name"}}],
	  "where":{"op":"eq","field":{"via":[` + orderCustomer + `],"column":"tier"},"value":"gold"},"order_by":[{"field":{"column":"id"}}]}`
	refundIR = `{"version":"qb.ir/v1","resource":"shop.refunds","limit":10,"group_by":[{"field":{"via":[` + refundOrder + `,` + orderCustomer + `],"column":"tier"}}],
	  "aggregates":[{"fn":"sum","field":{"column":"amount"},"as":"refunded"},{"fn":"count","as":"n"}],"order_by":[{"ref":"tier"}]}`
)

func modelAnswer(kind, irDoc, question string, options ...string) string {
	b, _ := json.Marshal(map[string]any{"kind": kind, "ir": irDoc, "question": question, "options": append([]string{}, options...), "reason": ""})
	return string(b)
}

func modelSettings(t *testing.T, rules []llm.Rule, more map[string]string) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "script.json")
	script, _ := json.Marshal(llm.Script{Rules: rules})
	if err := os.WriteFile(path, script, 0o600); err != nil {
		t.Fatal(err)
	}
	s := map[string]string{"QB_ENGINE": "model", "QB_LLM_PROVIDER": "fake", "QB_LLM_FAKE_SCRIPT": path,
		"QB_LLM_TIMEOUT": "5s", "QB_LLM_ATTEMPT_TIMEOUT": "4s", "QB_LLM_MAX_RETRIES": "0", "QB_LLM_MAX_REPAIRS": "1", "QB_EXECUTION": "enabled"}
	maps.Copy(s, more)
	return s
}

// shopPolicy lets analysts read what the examples need, and no email.
const shopPolicy = `{"format":"qb.policy/v1","limits":{"max_rows":100},"rules":[{"id":"analysts","roles":["analyst"],"resources":{
  "shop.orders":{"columns":["*"]},"shop.refunds":{"columns":["*"]},"shop.customers":{"columns":["*"],"except":["email"]}}}]}`

// shop registers the shop fixture, read as qb_readonly.
func (g *execGateway) shop(mode string) string {
	g.t.Helper()
	g.set(alphaRef[4:], mustEnv(g.t, envReadonlyDSN))
	id := g.must(201, "POST", "/v1/datasources", `{"name":"`+uniqueName("shop")+`","kind":"postgresql","mode":"`+mode+`",
	  "credential_ref":`+map[bool]string{true: `"` + alphaRef + `"`, false: "null"}[mode == "execution"]+`,
	  "introspection_credential_ref":"`+alphaRef+`","tenant_column":"tenant_id"}`)["id"].(string)
	g.must(201, "POST", "/v1/datasources/"+id+"/schema/discover", `{"schemas":["shop"]}`)
	g.must(200, "PUT", "/v1/datasources/"+id+"/policy", `{"revision":0,"policy":`+shopPolicy+`}`)
	return id
}

func generateBody(ds, question string, execute bool) string {
	b, _ := json.Marshal(map[string]any{"datasource_id": ds, "question": question, "options": map[string]any{"execute": execute}})
	return string(b)
}

// reference runs hand-written SQL as an administrator, for the result the
// gateway should have come to. Each row is a JSON array.
func (g *execGateway) reference(sql string) string {
	g.t.Helper()
	var out string
	if err := g.admin.QueryRow(ctx(g.t), `SELECT coalesce(json_agg(r.a ORDER BY r.n), '[]')::text FROM (`+sql+`) r(n, a)`).Scan(&out); err != nil {
		g.t.Fatal(err)
	}
	return compactJSON(g.t, out)
}

func compactJSON(t *testing.T, s string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func field(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func ranStages(m map[string]any) string {
	var out []string
	list, _ := m["stages"].([]any)
	for _, s := range list {
		out = append(out, field(s, "name").(string))
	}
	return strings.Join(out, " ")
}

func TestQuestionToRows(t *testing.T) {
	g := newExecGateway(t, modelSettings(t, []llm.Rule{
		{Match: "shipped", Reply: modelAnswer("query", shippedIR, "")},
		{Match: "gold", Reply: modelAnswer("query", goldIR, "")},
		{Match: "refunded", Reply: modelAnswer("query", refundIR, "")},
		{Match: "revenue", Reply: modelAnswer("clarification", "", "Which currency?", "USD", "EUR")},
	}, nil))
	ds := g.shop("execution")
	for _, tc := range []struct{ name, question, sql string }{
		{"single table", "five shipped orders", `SELECT id, json_build_array(id, total_amount::text) FROM shop.orders
		  WHERE tenant_id = 'alpha_outfitters' AND status = 'shipped' ORDER BY id LIMIT 5`},
		{"joined", "orders of gold customers", `SELECT o.id, json_build_array(o.id, c.full_name) FROM shop.orders o, shop.customers c
		  WHERE c.id = o.customer_id AND o.tenant_id = 'alpha_outfitters' AND c.tier = 'gold' ORDER BY o.id LIMIT 20`},
		{"aggregated", "how much was refunded per tier", `SELECT min(c.tier), json_build_array(c.tier, sum(r.amount)::text, count(*))
		  FROM shop.refunds r JOIN shop.orders o ON o.id = r.order_id JOIN shop.customers c ON c.id = o.customer_id
		  WHERE r.tenant_id = 'alpha_outfitters' GROUP BY c.tier`},
	} {
		m := g.must(200, "POST", "/v1/queries/generate", generateBody(ds, tc.question, true))
		rows, _ := json.Marshal(field(m, "execution", "result", "rows"))
		if want := g.reference(tc.sql); string(rows) != want || want == "[]" {
			t.Errorf("%s: got %s, want %s", tc.name, rows, want)
		}
		if got := ranStages(m); got != "schema retrieval generation recheck validation policy compilation execution" {
			t.Errorf("%s: stages %s", tc.name, got)
		}
		if field(m, "policy", "revision") != 1.0 || field(m, "schema", "snapshot_version") != 1.0 ||
			field(m, "generation", "prompt_version") != "intent/v4" || field(m, "generation", "model") != "scripted" {
			t.Errorf("%s: provenance %v %v %v", tc.name, m["policy"], m["schema"], m["generation"])
		}
	}
	want := slices.Repeat([]string{"started", "finished ok"}, 3)
	if got := g.trail(ds); len(got) != 6 || !slices.EqualFunc(got, want, strings.HasPrefix) {
		t.Errorf("audit %v", got)
	}

	// Not asked for, or nothing to run.
	m := g.must(200, "POST", "/v1/queries/generate", generateBody(ds, "five shipped orders", false))
	if m["execution"] != nil || m["query"] == nil {
		t.Errorf("ran without being asked: %v", m)
	}
	c := g.must(200, "POST", "/v1/queries/generate", generateBody(ds, "total revenue", true))
	if c["status"] != "clarification_needed" || field(c, "clarification", "question") != "Which currency?" || c["execution"] != nil || c["query"] != nil {
		t.Errorf("clarification: %v", c)
	}
	if got := g.trail(ds); len(got) != 6 {
		t.Errorf("audit after answers without execution: %v", got)
	}

	// The user changes the filter: the old plan ID does not cover the new
	// plan, and after validation the new rows come back.
	edited := strings.Replace(shippedIR, `"shipped"`, `"pending"`, 1)
	body := func(ir string, planID any) string {
		return `{"datasource_id":"` + ds + `","ir":` + ir + `,"plan_id":"` + planID.(string) + `"}`
	}
	if e := g.must(409, "POST", "/v1/queries/execute", body(edited, m["plan_id"])); field(e, "error", "code") != "plan_changed" {
		t.Errorf("edited without validation: %v", e)
	}
	v := g.must(200, "POST", "/v1/queries/validate", `{"datasource_id":"`+ds+`","ir":`+edited+`}`)
	res := g.must(200, "POST", "/v1/queries/execute", body(edited, v["plan_id"]))
	rows, _ := json.Marshal(res["rows"])
	if want := g.reference(`SELECT id, json_build_array(id, total_amount::text) FROM shop.orders
	  WHERE tenant_id = 'alpha_outfitters' AND status = 'pending' ORDER BY id LIMIT 5`); string(rows) != want {
		t.Errorf("edited: got %s, want %s", rows, want)
	}
}

// TestPipelineFailures breaks one stage after the other. Except for the last
// ones, where the plan is fine, the caller gets a typed error and no plan.
func TestPipelineFailures(t *testing.T) {
	slowIR := `{"version":"qb.ir/v1","resource":"$ns.slow","limit":1,"select":[{"field":{"column":"id"}}]}`
	rules := []llm.Rule{
		{Match: "outage", Error: llm.KindUnavailable},
		{Match: "refused", Error: llm.KindRefused},
		{Match: "hangs", DelayMS: 60_000, Reply: modelAnswer("query", shippedIR, "")},
		{Match: "takes a while", DelayMS: 1500, Reply: modelAnswer("query", shippedIR, "")},
		{Match: "sql", Reply: "SELECT * FROM shop.orders"},
		{Match: "emails", Reply: modelAnswer("query", `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"email"}}]}`, "")},
		{Match: "too many", Reply: modelAnswer("query", strings.Replace(shippedIR, `"limit":5`, `"limit":101`, 1), "")},
		{Match: "shipped", Reply: modelAnswer("query", shippedIR, "")},
		{Match: "unknown_column", Reply: modelAnswer("query", `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"email"}}]}`, "")},
		{Match: "policy_limit_exceeded", Reply: modelAnswer("query", strings.Replace(shippedIR, `"limit":5`, `"limit":101`, 1), "")},
		{Match: "malformed_output", Reply: "SELECT 1"},
	}
	g := newExecGateway(t, modelSettings(t, rules, map[string]string{"QB_EXECUTION_STATEMENT_TIMEOUT": "300ms"}))
	ds := g.shop("execution")
	selecting := g.start(func() map[string]string {
		s := maps.Clone(g.settings)
		s["QB_RETRIEVAL"] = "always"
		return s
	}())
	empty := g.must(201, "POST", "/v1/datasources", `{"name":"`+uniqueName("empty")+`","kind":"postgresql"}`)["id"].(string)
	// Nothing of this one is for the caller, so there is nothing to select.
	hidden := g.shop("execution")
	g.must(200, "PUT", "/v1/datasources/"+hidden+"/policy", `{"revision":1,"policy":{"format":"qb.policy/v1","rules":[{"id":"others","roles":["nobody"],"resources":{"*":{"columns":["*"]}}}]}}`)
	for _, tc := range []struct {
		stage, url, ds, question string
		status                   int
		code                     string
	}{
		{"schema", g.url, empty, "shipped orders", 409, "schema_not_registered"},
		{"retrieval", selecting, hidden, "shipped orders", 422, "question_unsupported"},
		{"generation", g.url, ds, "outage", 503, "engine_unavailable"},
		{"generation", g.url, ds, "refused", 422, "question_unsupported"},
		{"generation", g.url, ds, "hangs", 504, "generation_timeout"},
		{"generation", g.url, ds, "sql", 502, "generation_failed"},
		{"validation", g.url, ds, "emails", 502, "generation_failed"},
		{"policy", g.url, ds, "too many", 502, "generation_failed"},
	} {
		code, m, err := g.call(ctx(t), tc.url, "POST", "/v1/queries/generate", generateBody(tc.ds, tc.question, true))
		raw, _ := json.Marshal(m)
		if err != nil || code != tc.status || field(m, "error", "code") != tc.code {
			t.Errorf("%s, %q: %d %s %v", tc.stage, tc.question, code, raw, err)
		}
		if strings.Contains(string(raw), "SELECT") || strings.Contains(string(raw), "email") || strings.Contains(string(raw), "qb.ir") {
			t.Errorf("%s, %q: the refused plan is in the answer: %s", tc.stage, tc.question, raw)
		}
	}
	if got := g.trail(ds); len(got) != 0 {
		t.Errorf("executed or recorded: %v", got)
	}

	// The policy changes while the model is thinking.
	done := make(chan map[string]any, 1)
	go func() {
		_, m, _ := g.call(ctx(t), g.url, "POST", "/v1/queries/generate", generateBody(ds, "takes a while", true))
		done <- m
	}()
	time.Sleep(500 * time.Millisecond) // the model has been asked and takes 1.5 seconds
	g.must(200, "PUT", "/v1/datasources/"+ds+"/policy", `{"revision":1,"policy":`+strings.Replace(shopPolicy, "100", "99", 1)+`}`)
	if m := <-done; field(m, "error", "code") != "plan_changed" {
		t.Errorf("recheck: %v", m)
	}
	if got := g.trail(ds); len(got) != 0 {
		t.Errorf("executed or recorded: %v", got)
	}

	// Compilation: EFL has no aggregates, and the model insists on one.
	eflRules := []llm.Rule{{Match: "", Reply: modelAnswer("query", `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"aggregates":[{"fn":"count","as":"n"}]}`, "")}}
	eflURL := g.start(func() map[string]string {
		s := maps.Clone(g.settings)
		s["QB_LLM_FAKE_SCRIPT"] = modelSettings(t, eflRules, nil)["QB_LLM_FAKE_SCRIPT"]
		return s
	}())
	eflDS := g.must(201, "POST", "/v1/datasources", `{"name":"`+uniqueName("efl")+`","kind":"efl","tenant_column":"tenant_id"}`)["id"].(string)
	golden, err := os.ReadFile("testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	g.must(201, "POST", "/v1/datasources/"+eflDS+"/schema/snapshots", string(golden))
	if code, m, err := g.call(ctx(t), eflURL, "POST", "/v1/queries/generate", generateBody(eflDS, "how many orders", false)); err != nil || code != 422 || field(m, "error", "code") != "question_unsupported" {
		t.Errorf("compilation: %d %v %v", code, m, err)
	}

	// Execution: the plan is returned, with what went wrong.
	g.set(alphaRef[4:], "")
	m := g.must(200, "POST", "/v1/queries/generate", generateBody(ds, "shipped orders", true))
	if m["query"] == nil || field(m, "execution", "status") != "error" || field(m, "execution", "error", "code") != "execution_failed" || field(m, "execution", "result") != nil {
		t.Errorf("no credential: %v", m)
	}
	g.set(alphaRef[4:], g.dsn)
	slow := g.datasource()
	slowURL := g.start(func() map[string]string {
		s := maps.Clone(g.settings)
		s["QB_LLM_FAKE_SCRIPT"] = modelSettings(t, []llm.Rule{{Reply: modelAnswer("query", strings.ReplaceAll(slowIR, "$ns", g.ns), "")}}, nil)["QB_LLM_FAKE_SCRIPT"]
		return s
	}())
	code, m, err := g.call(ctx(t), slowURL, "POST", "/v1/queries/generate", generateBody(slow, "slow ones", true))
	if err != nil || code != 200 || field(m, "execution", "error", "code") != "execution_timeout" || m["plan_id"] == nil {
		t.Errorf("timeout: %d %v %v", code, m, err)
	}
	if got := g.trail(slow); !slices.Equal(got, []string{"started", "finished timeout 0"}) {
		t.Errorf("audit: %v", got)
	}
	if n := g.active(); n != 0 {
		t.Errorf("%d statements still running", n)
	}
}
