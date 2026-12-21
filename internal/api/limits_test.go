package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/breaker"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/limits"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// engineFunc is an engine of one function.
type engineFunc func(context.Context, query.GenerateInput) (query.GenerateResponse, error)

func (engineFunc) Name() string { return "stub" }
func (f engineFunc) Generate(ctx context.Context, in query.GenerateInput) (query.GenerateResponse, error) {
	return f(ctx, in)
}

func wantLater(t *testing.T, r result, status int, code string) {
	t.Helper()
	after, err := strconv.Atoi(r.header.Get("Retry-After"))
	if r.status != status || r.errorCode(t) != code || err != nil || after < 1 {
		t.Errorf("%d %s, Retry-After %q; want %d %s", r.status, r.body, r.header.Get("Retry-After"), status, code)
	}
}

func TestRequestRateLimit(t *testing.T) {
	h := newHarness(t, harnessOpts{edit: func(d *api.Deps) { d.Requests = limits.NewRate(3, nil) }})
	whoami := func(key, tenant string) result {
		return h.do(call{method: "GET", path: "/v1/whoami", key: key, tenant: tenant})
	}
	for range 5 { // a request without a valid key is nobody's
		if r := whoami("", alpha); r.status != 401 {
			t.Fatal(r.status)
		}
	}
	for range 3 {
		if r := whoami(h.keys.full, alpha); r.status != 200 || r.header.Get("Retry-After") != "" {
			t.Fatal(r.status)
		}
	}
	// Every key of the tenant and every endpoint shares the budget.
	wantLater(t, whoami(h.keys.readOnly, alpha), 429, "rate_limited")
	wantLater(t, h.do(call{method: "GET", path: "/v1/datasources", key: h.keys.full, tenant: alpha}), 429, "rate_limited")
	if r := whoami(h.keys.full, "beta_books"); r.status != 200 {
		t.Errorf("another tenant: %d", r.status)
	}
}

func TestGenerationRateLimit(t *testing.T) {
	gate := limits.NewGate(1, 1)
	h := newHarness(t, harnessOpts{edit: func(d *api.Deps) { d.GenerationRate, d.Generations = limits.NewRate(2, nil), gate }})
	ds := h.createShop(alpha, "shop", "tenant_id")
	for range 2 {
		if r := h.generate(ds, "orders"); r.status != 200 {
			t.Fatalf("%d %s", r.status, r.body)
		}
	}
	wantLater(t, h.generate(ds, "orders"), 429, "rate_limited")
	if n, _ := gate.Usage(); n != 0 {
		t.Error("the refused question kept its slot")
	}
	if r := h.query("validate", ds, "", `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}]}`, nil); r.status != 200 {
		t.Errorf("validate shares the budget of generate: %d", r.status)
	}
}

func TestGenerationConcurrency(t *testing.T) {
	entered, release := make(chan struct{}, 8), make(chan struct{})
	gate := limits.NewGate(3, 2)
	h := newHarness(t, harnessOpts{
		engine: engineFunc(func(ctx context.Context, in query.GenerateInput) (query.GenerateResponse, error) {
			entered <- struct{}{}
			<-release
			return query.FakeEngine{}.Generate(ctx, in)
		}),
		edit: func(d *api.Deps) { d.Generations = gate },
	})
	a, b := h.createShop(alpha, "shop", "tenant_id"), h.createShop("beta_books", "shop", "tenant_id")
	ask := func(tenant, ds string) result {
		return h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: tenant,
			body: map[string]any{"datasource_id": ds, "question": "orders"}})
	}
	done := make(chan int)
	for _, q := range [][2]string{{alpha, a}, {alpha, a}, {"beta_books", b}} {
		go func() { done <- ask(q[0], q[1]).status }()
		<-entered
	}
	wantLater(t, ask(alpha, a), 429, "rate_limited")
	wantLater(t, ask("beta_books", b), 503, "generation_busy")
	close(release)
	for range 3 {
		if status := <-done; status != 200 {
			t.Errorf("a question that had a slot got %d", status)
		}
	}
	if n, _ := gate.Usage(); n != 0 {
		t.Errorf("%d slots still taken", n)
	}
}

// TestGenerationSlotIsGivenBack in every way a generation can end.
func TestGenerationSlotIsGivenBack(t *testing.T) {
	gate := limits.NewGate(1, 1)
	var do func(context.Context) error
	called := false
	h := newHarness(t, harnessOpts{
		engine: engineFunc(func(ctx context.Context, _ query.GenerateInput) (query.GenerateResponse, error) {
			called = true
			return query.GenerateResponse{}, do(ctx)
		}),
		edit: func(d *api.Deps) { d.Generations = gate },
	})
	ds := h.createShop(alpha, "shop", "tenant_id")
	for name, f := range map[string]func(context.Context) error{
		"error": func(context.Context) error { return context.DeadlineExceeded },
		"panic": func(context.Context) error { panic("x") },
	} {
		do, called = f, false
		// Not with h.generate: the answer to a panic is not in the contract.
		req := httptest.NewRequest("POST", "/v1/queries/generate", strings.NewReader(`{"datasource_id":"`+ds+`","question":"orders"}`))
		for k, v := range map[string]string{"Authorization": "Bearer " + h.keys.full, "QB-Tenant": alpha, "QB-Subject": "u", "Content-Type": "application/json"} {
			req.Header.Set(k, v)
		}
		h.handler.ServeHTTP(httptest.NewRecorder(), req)
		if !called {
			t.Fatal("the engine was not called")
		}
		if n, _ := gate.Usage(); n != 0 {
			t.Fatalf("%s: slot not given back", name)
		}
	}
	if r := h.generate("ds_ffffffffffffffffffffffffffffffff", "orders"); r.status != 404 {
		t.Error(r.status)
	}
	if n, _ := gate.Usage(); n != 0 {
		t.Error("not found: slot not given back")
	}
}

// hungRegistry answers when its context ends, as a store without a free
// connection does.
type hungRegistry struct{ schema.Registry }

func (hungRegistry) GetSnapshot(ctx context.Context, _, _ string, _ int) (schema.SnapshotRecord, error) {
	<-ctx.Done()
	return schema.SnapshotRecord{}, ctx.Err()
}

func TestHungMetadataStore(t *testing.T) {
	h := newHarness(t, harnessOpts{edit: func(d *api.Deps) {
		d.MetadataTimeout, d.Schemas = 50*time.Millisecond, hungRegistry{d.Schemas}
	}})
	ds := h.createShop(alpha, "shop", "tenant_id")
	start := time.Now()
	wantLater(t, h.generate(ds, "orders"), 503, "service_unavailable")
	wantLater(t, h.query("validate", ds, "", `{"version":"qb.ir/v1","resource":"shop.orders","limit":1}`, nil), 503, "service_unavailable")
	wantLater(t, h.do(call{method: "GET", path: "/v1/datasources/" + ds + "/schema/snapshots/1", key: h.keys.full, tenant: alpha}), 503, "service_unavailable")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("answered after %v", d)
	}
}

// strictStore fails the test when it is used without a deadline.
type strictStore struct {
	datasource.Store
	used func(hasDeadline bool)
}

func (s strictStore) note(ctx context.Context) {
	_, ok := ctx.Deadline()
	s.used(ok)
}

func (s strictStore) Create(ctx context.Context, ds datasource.Datasource) (datasource.Datasource, error) {
	s.note(ctx)
	return s.Store.Create(ctx, ds)
}

func (s strictStore) Get(ctx context.Context, tenant, id string) (datasource.Datasource, error) {
	s.note(ctx)
	return s.Store.Get(ctx, tenant, id)
}

func (s strictStore) List(ctx context.Context, tenant string, o datasource.ListOptions) ([]datasource.Datasource, string, error) {
	s.note(ctx)
	return s.Store.List(ctx, tenant, o)
}

func (s strictStore) Update(ctx context.Context, tenant, id string, u datasource.Update) (datasource.Datasource, error) {
	s.note(ctx)
	return s.Store.Update(ctx, tenant, id, u)
}

// TestEveryRouteHasADeadline: a new endpoint must not wait forever for the
// metadata store.
func TestEveryRouteHasADeadline(t *testing.T) {
	const id = "ds_ffffffffffffffffffffffffffffffff"
	bodies := map[string]any{
		"POST /v1/datasources":                       map[string]any{"name": "shop", "kind": "postgresql"},
		"PATCH /v1/datasources/{id}":                 map[string]any{"description": "x"},
		"POST /v1/datasources/{id}/schema/discover":  map[string]any{"schemas": []string{"shop"}},
		"POST /v1/datasources/{id}/schema/snapshots": sampleSnapshot(false),
		"PUT /v1/datasources/{id}/schema/overrides":  map[string]any{"revision": 0, "overrides": map[string]any{}},
		"PUT /v1/datasources/{id}/vocabulary":        map[string]any{"revision": 0, "terms": []any{}},
		"PUT /v1/datasources/{id}/policy":            map[string]any{"revision": 0, "policy": json.RawMessage(supportPolicy)},
		"POST /v1/queries/generate":                  map[string]any{"datasource_id": id, "question": "orders"},
		"POST /v1/queries/validate":                  map[string]any{"datasource_id": id, "ir": v1IR(nil)},
		"POST /v1/queries/execute":                   map[string]any{"datasource_id": id, "ir": v1IR(nil)},
		"POST /v1/analyses":                          map[string]any{"datasource_id": id, "question": "orders"},
	}
	used, bounded := 0, true
	h := newHarness(t, harnessOpts{executor: &fakeExecutor{}, edit: func(d *api.Deps) {
		d.Datasources = strictStore{d.Datasources, func(ok bool) { used++; bounded = bounded && ok }}
		d.Agent = agent.New(agent.Config{Provider: llm.Metered(&llm.FakeProvider{}), Max: maxLimits})
	}})
	for _, r := range api.Routes() {
		name := r.Method + " " + r.Path
		path := strings.NewReplacer("{id}", id, "{version}", "1").Replace(r.Path)
		if strings.HasSuffix(path, "/diff") {
			path += "?from=1&to=2"
		}
		used, bounded = 0, true
		res := h.do(call{method: r.Method, path: path, key: h.keys.full, tenant: alpha, body: bodies[name]})
		if !bounded {
			t.Errorf("%s uses the metadata store without a deadline", name)
		}
		if used == 0 && r.Path != "/v1/whoami" && r.Path != "/v1/adapters" {
			t.Errorf("%s did not get to the metadata store: %d %s", name, res.status, res.body)
		}
	}
}

// TestOpenCircuits: during an outage of the model or the embedding server
// callers are told at once how long to wait.
func TestOpenCircuits(t *testing.T) {
	provider := &llm.FakeProvider{Rules: []llm.Rule{{Error: llm.KindUnavailable}}}
	c := intent.DefaultConfig()
	c.MaxRetries = 1
	c.BackoffBase, c.BackoffMax = time.Millisecond, time.Millisecond
	embedErr := error(&llm.Error{Kind: llm.KindUnavailable})
	h := newHarness(t, harnessOpts{
		engine:   intent.New(breaker.Provider(provider, breaker.New("model", 2, time.Minute, nil)), c),
		embedder: breaker.Embedder(moodyEmbedder{err: &embedErr}, breaker.New("embedder", 1, time.Minute, nil)),
	})
	ds := h.createShop(alpha, "shop", "tenant_id")
	if r := h.generate(ds, "orders"); r.status != 503 || r.header.Get("Retry-After") != "" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	before := len(provider.Calls())
	r := h.generate(ds, "orders")
	wantLater(t, r, 503, "engine_unavailable")
	if r.header.Get("Retry-After") != "60" || len(provider.Calls()) != before {
		t.Errorf("Retry-After %q, %d more calls", r.header.Get("Retry-After"), len(provider.Calls())-before)
	}
	wantLater(t, h.index("POST", ds), 502, "embedding_failed")
}
