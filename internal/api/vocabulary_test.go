package api_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

func term(resource, column, value string, aliases ...string) map[string]any {
	return map[string]any{"resource": resource, "column": column, "value": value, "aliases": aliases}
}

func (h *harness) putVocabulary(ds string, revision int, terms ...map[string]any) result {
	h.t.Helper()
	if terms == nil {
		terms = []map[string]any{}
	}
	c := call{method: "PUT", path: "/v1/datasources/" + ds + "/vocabulary", key: h.keys.full, tenant: alpha,
		body: map[string]any{"revision": revision, "terms": terms}}
	return h.do(c)
}

func (h *harness) index(method, ds string) result {
	h.t.Helper()
	path := "/v1/datasources/" + ds + "/search-index"
	if method == "POST" {
		path += "/refresh"
	}
	return h.do(call{method: method, path: path, key: h.keys.full, tenant: alpha})
}

func TestVocabularyLifecycle(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createShop(alpha, "shop", "tenant_id")
	get := func() map[string]any {
		return h.do(call{method: "GET", path: "/v1/datasources/" + ds + "/vocabulary", key: h.keys.full, tenant: alpha}).json(t)
	}
	if m := get(); m["revision"] != float64(0) || len(m["terms"].([]any)) != 0 {
		t.Fatalf("empty: %v", m)
	}
	res := h.putVocabulary(ds, 0,
		term("shop.orders", "status", "cancelled", "called off"),
		term("shop.orders", "status", "teleported"),                 // not an enum label
		term("shop.customers", "tenant_id", "beta_books", "rivals")) // the tenant column has no vocabulary
	m := res.json(t)
	if res.status != 200 || m["revision"] != float64(1) || len(m["issues"].([]any)) != 2 {
		t.Fatalf("%d %s", res.status, res.body)
	}
	// What GET returns, IDs included, can be sent back.
	stored := get()["terms"].([]any)
	if id := stored[1].(map[string]any)["id"]; id != vocab.ID("shop.orders", "status", "cancelled") {
		t.Fatalf("id %v", id)
	}
	c := call{method: "PUT", path: "/v1/datasources/" + ds + "/vocabulary", key: h.keys.full, tenant: alpha,
		body: map[string]any{"revision": 1, "terms": stored}}
	h.validRequest(c)
	if res := h.do(c); res.status != 200 || res.json(t)["revision"] != float64(2) {
		t.Fatalf("round trip: %d %s", res.status, res.body)
	}
	if res := h.putVocabulary(ds, 1); res.status != 409 || res.errorCode(t) != string(apierror.CodeConflict) {
		t.Fatalf("old revision: %d %s", res.status, res.body)
	}
	for name, body := range map[string]any{
		"no revision":  map[string]any{"terms": []any{}},
		"no terms":     map[string]any{"revision": 2},
		"bad term":     map[string]any{"revision": 2, "terms": []any{term("orders", "status", "x")}},
		"unknown key":  map[string]any{"revision": 2, "terms": []any{map[string]any{"resource": "a.b", "column": "c", "value": "d", "sql": "1=1"}}},
		"tenant field": map[string]any{"revision": 2, "terms": []any{}, "tenant_id": beta},
	} {
		c.body = body
		if res := h.do(c); res.status != 400 {
			t.Errorf("%s: %d %s", name, res.status, res.body)
		}
	}
	// Without a schema terms are stored, but cannot be checked yet.
	bare := h.createDatasource(alpha, "bare")
	if res := h.putVocabulary(bare, 0, term("a.b", "c", "d")); res.status != 200 || len(res.json(t)["issues"].([]any)) != 0 {
		t.Fatalf("%d %s", res.status, res.body)
	}
	if res := h.index("POST", bare); res.status != 409 || res.errorCode(t) != string(apierror.CodeSchemaNotRegistered) {
		t.Fatalf("index without schema: %d %s", res.status, res.body)
	}
}

func TestSearchIndexLifecycle(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createShop(alpha, "shop", "tenant_id")
	if m := h.index("GET", ds).json(t); m["status"] != "missing" || m["embedded"] != float64(0) || m["source"] != nil {
		t.Fatalf("%v", m)
	}
	res := h.index("POST", ds)
	m := res.json(t)
	if res.status != 200 || m["status"] != "ready" || m["computed"] != m["chunks"] || m["chunks"] == float64(0) {
		t.Fatalf("%d %s", res.status, res.body)
	}
	if m := h.index("POST", ds).json(t); m["computed"] != float64(0) {
		t.Fatalf("second refresh recomputed: %v", m)
	}
	h.putVocabulary(ds, 0, term("shop.orders", "status", "cancelled", "called off"))
	if m := h.index("GET", ds).json(t); m["status"] != "stale" {
		t.Fatalf("after a vocabulary change: %v", m)
	}
	m = h.index("POST", ds).json(t)
	if m["computed"] != float64(1) || m["source"].(map[string]any)["vocabulary_revision"] != float64(1) {
		t.Fatalf("%v", m)
	}
}

func TestSearchIndexAndVocabularyAreTenantScoped(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createShop(alpha, "shop", "tenant_id")
	base := "/v1/datasources/" + ds
	for _, c := range []call{
		{method: "GET", path: base + "/vocabulary"},
		{method: "PUT", path: base + "/vocabulary", body: map[string]any{"revision": 0, "terms": []any{}}},
		{method: "GET", path: base + "/search-index"},
		{method: "POST", path: base + "/search-index/refresh"},
	} {
		c.key, c.tenant = h.keys.full, beta
		if res := h.do(c); res.status != 404 {
			t.Errorf("%s %s as beta: %d %s", c.method, c.path, res.status, res.body)
		}
		c.key, c.tenant = h.keys.readOnly, alpha
		if res := h.do(c); res.status != 403 || res.errorCode(t) != string(apierror.CodeInsufficientScope) {
			t.Errorf("%s %s without scope: %d %s", c.method, c.path, res.status, res.body)
		}
	}
}

type brokenEmbedder struct {
	embed.Local
	kind llm.Kind
}

func (b brokenEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, &llm.Error{Kind: b.kind, Err: context.DeadlineExceeded}
}

type rejectingEmbedder struct{ embed.Local }

func (rejectingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, &llm.Error{Kind: llm.KindMisconfigured, Status: 401}
}

func TestSearchIndexFailures(t *testing.T) {
	for name, e := range map[string]embed.Embedder{"outage": brokenEmbedder{kind: llm.KindUnavailable}, "rejected": rejectingEmbedder{}} {
		h := newHarness(t, harnessOpts{embedder: e})
		ds := h.createShop(alpha, "shop", "tenant_id")
		if res := h.index("POST", ds); res.status != 502 || res.errorCode(t) != string(apierror.CodeEmbeddingFailed) {
			t.Errorf("%s: %d %s", name, res.status, res.body)
		}
		if m := h.index("GET", ds).json(t); m["status"] != "missing" {
			t.Errorf("%s: %v", name, m)
		}
	}
	h := newHarness(t, harnessOpts{noIndex: true})
	ds := h.createShop(alpha, "shop", "tenant_id")
	for _, m := range []string{"GET", "POST"} {
		if res := h.index(m, ds); res.status != 503 || res.errorCode(t) != string(apierror.CodeServiceUnavailable) {
			t.Errorf("%s without provider: %d %s", m, res.status, res.body)
		}
	}
	if res := h.putVocabulary(ds, 0); res.status != 200 {
		t.Errorf("vocabulary needs no embedding provider: %s", res.body)
	}
}

// TestGenerateUsesVocabularyAndIndex drives the whole path: registered
// terms, a refreshed index, retrieval and the model prompt.
func TestGenerateUsesVocabularyAndIndex(t *testing.T) {
	vectors := retrieval.NewMemoryStore()
	p := &llm.FakeProvider{Rules: []llm.Rule{{Match: "", Reply: envelope("query", goodIR, "", nil)}}}
	c := intent.DefaultConfig()
	c.Retrieval.Mode, c.Retrieval.MaxResources = intent.RetrievalAlways, 2
	c.Retrieval.Retriever = retrieval.Retriever{Embedder: embed.Local{}, Store: vectors}
	h := newHarness(t, harnessOpts{engine: intent.New(p, c), vectors: vectors})
	ds := h.createShop(alpha, "shop", "tenant_id")
	h.putVocabulary(ds, 0, term("shop.orders", "status", "cancelled", "called off"))

	warnings := func(m map[string]any) (codes []string) {
		for _, w := range m["warnings"].([]any) {
			codes = append(codes, w.(map[string]any)["code"].(string))
		}
		return codes
	}
	m := h.generate(ds, "purchases that were called off").json(t)
	if !slices.Contains(warnings(m), retrieval.WarnStale) {
		t.Fatalf("no index yet: %v", warnings(m))
	}
	h.index("POST", ds)
	res := h.generate(ds, "purchases that were called off")
	m = res.json(t)
	r := m["generation"].(map[string]any)["retrieval"].(map[string]any)
	v := r["vocabulary"].([]any)[0].(map[string]any)
	if res.status != 200 || r["method"] != "hybrid" || r["schema_scope"] != "selected" || len(r["resources"].([]any)) != 2 ||
		v["id"] != vocab.ID("shop.orders", "status", "cancelled") || v["match"] != "alias" || slices.Contains(warnings(m), retrieval.WarnStale) {
		t.Fatalf("%d %s", res.status, res.body)
	}
	calls := p.Calls()
	if last := calls[len(calls)-1]; !strings.Contains(last.Messages[0].Text, `"value":"cancelled"`) || strings.Contains(last.System, `"name":"tenant_id"`) {
		t.Fatal("prompt lacks the resolved value or shows the tenant column")
	}

	// Hiding the column takes effect at once, before any refresh.
	hide := map[string]any{"revision": 0, "overrides": map[string]any{"resources": map[string]any{
		"shop.orders": map[string]any{"columns": map[string]any{"currency": map[string]any{"hidden": true}}}}}}
	if res := h.do(call{method: "PUT", path: "/v1/datasources/" + ds + "/schema/overrides", key: h.keys.full, tenant: alpha, body: hide}); res.status != 200 {
		t.Fatalf("%d %s", res.status, res.body)
	}
	h.generate(ds, "orders by currency")
	calls = p.Calls()
	if strings.Contains(calls[len(calls)-1].System, `"name":"currency"`) {
		t.Fatal("hidden column reached the model")
	}
}
