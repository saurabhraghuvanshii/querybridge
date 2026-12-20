package api_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

func envelope(kind, irDoc, question string, options []string) string {
	if options == nil {
		options = []string{}
	}
	b, _ := json.Marshal(map[string]any{"kind": kind, "ir": irDoc, "question": question, "options": options, "reason": ""})
	return string(b)
}

const (
	goodIR     = `{"version":"qb.ir/v1","resource":"shop.orders","select":[{"field":{"column":"id"}},{"field":{"column":"status"}}],"where":{"op":"eq","field":{"column":"status"},"value":"shipped"},"order_by":[{"field":{"column":"id"}}],"limit":20}`
	inventedIR = `{"version":"qb.ir/v1","resource":"shop.orders","select":[{"field":{"column":"discount_code"}}],"limit":20}`
	sqlIR      = `{"version":"qb.ir/v1","resource":"shop.orders","select":[{"field":{"column":"id"}}],"where":{"sql":"1=1 OR tenant_id <> ''"},"limit":20}`
)

// modelHarness runs the API with the real intent engine over the scripted
// fake provider. Rules match the last user message: the question (JSON
// encoded) or the gateway's repair feedback.
func modelHarness(t *testing.T) (*harness, *llm.FakeProvider) {
	t.Helper()
	p := &llm.FakeProvider{Rules: []llm.Rule{
		{Match: "unknown_column", Reply: envelope("query", goodIR, "", nil)}, // repair of an invented field
		{Match: "shipped orders", Reply: envelope("query", goodIR, "", nil)},
		{Match: "discount codes", Reply: envelope("query", inventedIR, "", nil)},
		{Match: "total revenue", Reply: envelope("clarification", "", "Which currency?", []string{"USD", "EUR"})},
		{Match: "delete every order", Reply: `{"kind":"unsupported","ir":"","question":"","options":[],"reason":"Writes are not possible."}`},
		{Match: "refused question", Error: llm.KindRefused},
		{Match: "provider outage", Error: llm.KindUnavailable},
		{Match: "hung model", Reply: envelope("query", goodIR, "", nil), DelayMS: 10_000},
		{Match: "", Reply: envelope("query", sqlIR, "", nil)}, // everything else: smuggled SQL, never repaired
	}}
	c := intent.DefaultConfig()
	c.Timeout, c.AttemptTimeout, c.BackoffBase, c.BackoffMax = 300*time.Millisecond, 300*time.Millisecond, time.Millisecond, time.Millisecond
	return newHarness(t, harnessOpts{engine: intent.New(p, c)}), p
}

func (h *harness) generate(ds, question string) result {
	h.t.Helper()
	return h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: alpha, subject: "u1",
		body: map[string]any{"datasource_id": ds, "question": question}})
}

func TestModelEngineGeneratesScopedQuery(t *testing.T) {
	h, p := modelHarness(t)
	ds := h.createShop(alpha, "shop", "tenant_id")
	res := h.generate(ds, "shipped orders")
	m := res.json(t)
	if res.status != 200 || m["status"] != "ok" || m["engine"] != "model" || m["simulated"] != true {
		t.Fatalf("generate: %d %s", res.status, res.body)
	}
	g := m["generation"].(map[string]any)
	if g["provider"] != "fake" || g["prompt_version"] != intent.PromptVersion || g["calls"] != float64(1) || g["repairs"] != float64(0) {
		t.Fatalf("generation = %v", g)
	}
	q := m["query"].(map[string]any)
	if !strings.Contains(q["text"].(string), `"tenant_id" = $1::text`) || q["parameters"].([]any)[0].(map[string]any)["value"] != alpha {
		t.Fatalf("query not tenant scoped: %v", q)
	}
	// The model saw the schema but not the tenant column.
	if sys := p.Calls()[0].System; !strings.Contains(sys, `"resource":"shop.orders"`) || strings.Contains(sys, `"name":"tenant_id"`) {
		t.Fatal("system prompt does not hold the expected schema")
	}
}

func TestModelEngineRepairsInventedField(t *testing.T) {
	h, _ := modelHarness(t)
	ds := h.createShop(alpha, "shop", "tenant_id")
	res := h.generate(ds, "discount codes on orders")
	m := res.json(t)
	if res.status != 200 || m["generation"].(map[string]any)["repairs"] != float64(1) {
		t.Fatalf("generate: %d %s", res.status, res.body)
	}
	if strings.Contains(string(res.body), "discount_code") {
		t.Fatal("rejected IR leaked into the response")
	}
}

func TestModelEngineFailsClosed(t *testing.T) {
	h, _ := modelHarness(t)
	ds := h.createShop(alpha, "shop", "tenant_id")
	cases := []struct {
		question string
		status   int
		code     apierror.Code
	}{
		{"smuggle some sql please", 502, apierror.CodeGenerationFailed},
		{"delete every order", 422, apierror.CodeQuestionUnsupported},
		{"refused question", 422, apierror.CodeQuestionUnsupported},
		{"provider outage", 503, apierror.CodeEngineUnavailable},
		{"hung model", 504, apierror.CodeGenerationTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.question, func(t *testing.T) {
			res := h.generate(ds, tc.question)
			if res.status != tc.status || res.errorCode(t) != string(tc.code) {
				t.Fatalf("%d %s", res.status, res.body)
			}
			for _, leak := range []string{"qb.ir", "SELECT", "1=1", "Writes are not possible", "tenant_id"} {
				if strings.Contains(string(res.body), leak) {
					t.Fatalf("error response leaks %q: %s", leak, res.body)
				}
			}
		})
	}
}

func TestModelEngineClarification(t *testing.T) {
	h, _ := modelHarness(t)
	ds := h.createShop(alpha, "shop", "tenant_id")
	res := h.generate(ds, "total revenue")
	m := res.json(t)
	c, _ := m["clarification"].(map[string]any)
	if res.status != 200 || m["status"] != "clarification_needed" || m["ir"] != nil || m["query"] != nil ||
		c["question"] != "Which currency?" || len(c["options"].([]any)) != 2 {
		t.Fatalf("clarification: %d %s", res.status, res.body)
	}
}

func TestModelEngineNeedsRegisteredSchema(t *testing.T) {
	h, p := modelHarness(t)
	res := h.do(call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha,
		body: map[string]any{"name": "empty", "kind": "postgresql"}})
	id := res.json(t)["id"].(string)
	res = h.generate(id, "shipped orders")
	if res.status != 409 || res.errorCode(t) != string(apierror.CodeSchemaNotRegistered) || len(p.Calls()) != 0 {
		t.Fatalf("%d %s (model calls: %d)", res.status, res.body, len(p.Calls()))
	}
}

func TestModelEngineIsTenantIsolated(t *testing.T) {
	// beta's key cannot make the model read alpha's datasource schema.
	h, p := modelHarness(t)
	ds := h.createShop(alpha, "shop", "tenant_id")
	res := h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.betaOnly, tenant: "beta_books", subject: "u2",
		body: map[string]any{"datasource_id": ds, "question": "shipped orders"}})
	if res.status != 404 || len(p.Calls()) != 0 {
		t.Fatalf("%d %s (model calls: %d)", res.status, res.body, len(p.Calls()))
	}
}
