package api_test

// Contract tests: every response produced by the real handlers is validated
// against api/openapi.yaml (status code, headers, body schema), and the
// security-relevant behaviours required by phase 02 are asserted:
// missing identity and spoofed tenants are rejected on every endpoint.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/health"
	"github.com/saurabhraghuvanshii/querybridge/internal/httpserver"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

const (
	specPath = "../../api/openapi.yaml"
	// baseURL must match servers[0] in the spec so routes resolve.
	baseURL = "http://127.0.0.1:8080"
)

type keys struct {
	full, readOnly, betaOnly string
	// app is what a host application needs to serve end users.
	app string
	// noExecute may do everything but run queries.
	noExecute string
}

type harness struct {
	t       *testing.T
	doc     *openapi3.T
	router  routers.Router
	handler http.Handler
	keys    keys
	// validated counts responses checked against an OpenAPI operation.
	validated atomic.Int32
	disc      *fakeDiscoverer
	trail     *audit.MemoryLog
}

// fakeDiscoverer records calls and returns a canned result.
type fakeDiscoverer struct {
	calls []string // tenant|ref|schemas
	fn    func(tenant, ref string, schemas []string) (schema.Snapshot, error)
}

func (f *fakeDiscoverer) Discover(_ context.Context, tenant, ref string, schemas []string) (schema.Snapshot, error) {
	f.calls = append(f.calls, tenant+"|"+ref+"|"+strings.Join(schemas, ","))
	if f.fn != nil {
		return f.fn(tenant, ref, schemas)
	}
	var doc schema.Snapshot
	b, _ := json.Marshal(sampleSnapshot(false))
	_ = json.Unmarshal(b, &doc)
	if err := schema.Normalize(&doc); err != nil {
		return schema.Snapshot{}, err
	}
	return doc, nil
}

func loadSpec(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile(specPath)
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("spec is not valid OpenAPI: %v", err)
	}
	return doc
}

func newKey(t *testing.T, tenants []string, scopes ...auth.Scope) (string, auth.KeyRecord) {
	t.Helper()
	k, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k.Token, auth.KeyRecord{ID: k.KeyID, ApplicationID: "host_app", SecretSHA256: k.SecretSHA256,
		Tenants: tenants, Scopes: scopes}
}

type harnessOpts struct {
	engine   query.Engine
	noStore  bool
	embedder embed.Embedder // embed.Local when nil
	noIndex  bool           // no embedding provider
	// vectors is the search index; a fresh one when nil.
	vectors *retrieval.MemoryStore
	// requirePolicy is QB_REQUIRE_POLICY.
	requirePolicy bool
	logger        *slog.Logger
	// executor enables execution.
	executor  adapter.Executor
	telemetry *telemetry.Telemetry
	// edit changes the dependencies last.
	edit func(*api.Deps)
}

func newHarness(t *testing.T, opts harnessOpts) *harness {
	t.Helper()
	doc := loadSpec(t)
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	full, r1 := newKey(t, []string{"alpha_outfitters", "beta_books"}, auth.AllScopes()...)
	ro, r2 := newKey(t, []string{"alpha_outfitters"}, auth.ScopeDatasourcesRead)
	beta, r3 := newKey(t, []string{"beta_books"}, auth.ScopeDatasourcesRead, auth.ScopeQueryGenerate)
	app, r4 := newKey(t, []string{"alpha_outfitters", "beta_books"}, auth.ScopeDatasourcesRead, auth.ScopeDatasourcesWrite,
		auth.ScopeSchemaRead, auth.ScopeSchemaWrite, auth.ScopeQueryGenerate, auth.ScopeQueryExecute)
	noExec, r5 := newKey(t, []string{"alpha_outfitters"}, slices.DeleteFunc(auth.AllScopes(), func(s auth.Scope) bool { return s == auth.ScopeQueryExecute })...)
	kf := auth.KeyFile{Version: auth.KeyFileVersion, Keys: []auth.KeyRecord{r1, r2, r3, r4, r5}}
	if err := kf.Validate(); err != nil {
		t.Fatal(err)
	}
	if opts.engine == nil {
		opts.engine = query.FakeEngine{}
	}
	disc := &fakeDiscoverer{}
	deps := api.Deps{Auth: auth.NewAuthenticator(kf, nil), Engine: opts.engine, RequirePolicy: opts.requirePolicy, Logger: opts.logger}
	trail := &audit.MemoryLog{}
	if opts.executor != nil {
		deps.ExecutionEnabled, deps.Audit = true, trail
	}
	if deps.Adapters, err = builtin.New(disc, opts.executor); err != nil {
		t.Fatal(err)
	}
	if !opts.noStore {
		store := datasource.NewMemoryStore()
		deps.Datasources = store
		deps.Schemas = schema.NewMemoryRegistry(func(ctx context.Context, tenant, id string) bool {
			_, err := store.Get(ctx, tenant, id)
			return err == nil
		})
		deps.Vocabulary = vocab.NewMemoryStore(func(ctx context.Context, tenant, id string) bool {
			_, err := store.Get(ctx, tenant, id)
			return err == nil
		})
		deps.Policies = policy.NewMemoryStore(func(ctx context.Context, tenant, id string) bool {
			_, err := store.Get(ctx, tenant, id)
			return err == nil
		})
		if !opts.noIndex {
			if opts.embedder == nil {
				opts.embedder = embed.Local{}
			}
			if opts.vectors == nil {
				opts.vectors = retrieval.NewMemoryStore()
			}
			deps.Indexer = retrieval.NewIndexer(opts.embedder, opts.vectors, time.Minute, nil)
			deps.Indexer.Sleep = func(context.Context, time.Duration) error { return nil }
		}
	}
	if opts.edit != nil {
		opts.edit(&deps)
	}
	ok := health.CheckFunc{CheckName: "metadata_store", Fn: func(context.Context) error { return nil }}
	hh := health.NewHandler("querybridge-gateway", "test", time.Second, nil, ok)
	return &harness{
		t: t, doc: doc, router: router,
		handler: httpserver.NewHandler(hh, opts.telemetry.Middleware(api.NewHandler(deps)), opts.logger),
		keys:    keys{full: full, readOnly: ro, betaOnly: beta, app: app, noExecute: noExec},
		disc:    disc,
		trail:   trail,
	}
}

type call struct {
	method, path string
	key          string // "" = no Authorization header
	tenant       string // "" = no QB-Tenant header
	subject      string
	headers      map[string][]string
	body         any // string sent raw; otherwise JSON-encoded
	contentType  string
}

type result struct {
	status int
	header http.Header
	body   []byte
}

func (r result) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("response is not JSON object: %v: %s", err, r.body)
	}
	return m
}

func (r result) errorCode(t *testing.T) string {
	t.Helper()
	e, _ := r.json(t)["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// do sends c through the full HTTP stack and validates the response against
// the OpenAPI document.
func (h *harness) do(c call) result {
	h.t.Helper()
	var payload []byte
	switch b := c.body.(type) {
	case nil:
	case string:
		payload = []byte(b)
	default:
		var err error
		if payload, err = json.Marshal(b); err != nil {
			h.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(c.method, baseURL+c.path, bytes.NewReader(payload))
	if payload != nil {
		ct := c.contentType
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	if c.tenant != "" {
		req.Header.Set(auth.HeaderTenant, c.tenant)
	}
	subject := c.subject
	if subject == "" {
		subject = "user-1"
	}
	req.Header.Set(auth.HeaderSubject, subject)
	for k, vs := range c.headers {
		req.Header.Del(k)
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	res := result{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}
	h.validateResponse(req, payload, res)
	return res
}

func (h *harness) validateResponse(req *http.Request, payload []byte, res result) {
	h.t.Helper()
	if req.Header.Get(httpserver.RequestIDHeader) == "" {
		h.t.Fatal("request id missing")
	}
	// Rebuild the request for the validator (body was consumed).
	vreq := req.Clone(context.Background())
	vreq.Body = io.NopCloser(bytes.NewReader(payload))
	route, params, err := h.router.FindRoute(vreq)
	if err != nil {
		// Only unknown paths and undocumented methods may skip operation-level
		// validation; they must still return a valid JSON error envelope.
		if !errors.Is(err, routers.ErrPathNotFound) && !errors.Is(err, routers.ErrMethodNotAllowed) {
			h.t.Fatalf("route lookup failed: %v", err)
		}
		h.validateErrorEnvelope(res)
		return
	}
	h.validated.Add(1)
	in := &openapi3filter.RequestValidationInput{
		Request: vreq, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	}
	out := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in,
		Status:                 res.status,
		Header:                 res.header,
		Body:                   io.NopCloser(bytes.NewReader(res.body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	}
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		h.t.Fatalf("%s %s -> %d violates OpenAPI: %v\nbody: %s", req.Method, req.URL.Path, res.status, err, res.body)
	}
	if strings.HasPrefix(req.URL.Path, "/v1/") && res.header.Get(api.VersionHeader) != api.CurrentVersion {
		h.t.Fatalf("missing %s header", api.VersionHeader)
	}
}

func (h *harness) validateErrorEnvelope(res result) {
	h.t.Helper()
	var v any
	if err := json.Unmarshal(res.body, &v); err != nil {
		h.t.Fatalf("error body is not JSON: %s", res.body)
	}
	schema := h.doc.Components.Schemas["Error"].Value
	if err := schema.VisitJSON(v); err != nil {
		h.t.Fatalf("error body violates Error schema: %v: %s", err, res.body)
	}
}

func (h *harness) validRequest(c call) {
	h.t.Helper()
	// Also check our "happy path" requests conform to the spec, so the
	// contract describes what real clients send.
	var payload []byte
	if c.body != nil {
		payload, _ = json.Marshal(c.body)
	}
	req := httptest.NewRequest(c.method, baseURL+c.path, bytes.NewReader(payload))
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set(auth.HeaderTenant, c.tenant)
	req.Header.Set(auth.HeaderSubject, "user-1")
	route, params, err := h.router.FindRoute(req)
	if err != nil {
		h.t.Fatalf("route not in spec: %v", err)
	}
	err = openapi3filter.ValidateRequest(context.Background(), &openapi3filter.RequestValidationInput{
		Request: req, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	})
	if err != nil {
		h.t.Fatalf("request violates OpenAPI: %v", err)
	}
}

const alpha, beta, gamma = "alpha_outfitters", "beta_books", "gamma_gadgets"

func (h *harness) createDatasource(tenant, name string) string {
	h.t.Helper()
	c := call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: tenant,
		body: map[string]any{"name": name, "kind": "postgresql", "description": "synthetic shop"}}
	h.validRequest(c)
	res := h.do(c)
	if res.status != 201 {
		h.t.Fatalf("create: %d %s", res.status, res.body)
	}
	return res.json(h.t)["id"].(string)
}

// createShop registers a tenant-scoped datasource and uploads the
// synthetic shop schema so generate and validate can plan against it.
func (h *harness) createShop(tenant, name string, tenantColumn any) string {
	h.t.Helper()
	body := map[string]any{"name": name, "kind": "postgresql"}
	if tenantColumn != nil {
		body["tenant_column"] = tenantColumn
	}
	return h.registerShop(tenant, body)
}

// registerShop is createShop for any registration body.
func (h *harness) registerShop(tenant string, body map[string]any) string {
	h.t.Helper()
	tenantColumn := body["tenant_column"]
	c := call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: tenant, body: body}
	h.validRequest(c)
	res := h.do(c)
	if res.status != 201 {
		h.t.Fatalf("create: %d %s", res.status, res.body)
	}
	id := res.json(h.t)["id"].(string)
	if tenantColumn != nil && res.json(h.t)["tenant_column"] != tenantColumn {
		h.t.Fatalf("tenant_column not stored: %s", res.body)
	}
	snap, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		h.t.Fatal(err)
	}
	res = h.do(call{method: "POST", path: "/v1/datasources/" + id + "/schema/snapshots", key: h.keys.full, tenant: tenant, body: string(snap)})
	if res.status != 201 {
		h.t.Fatalf("upload: %d %s", res.status, res.body)
	}
	return id
}

func v1IR(extra map[string]any) map[string]any {
	m := map[string]any{"version": ir.Version, "resource": "shop.orders", "limit": 5,
		"select": []any{map[string]any{"field": map[string]any{"column": "id"}}}}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func sampleBody(route api.Route, dsID string) any {
	ir := v1IR(nil)
	switch route.Path {
	case "/v1/datasources":
		if route.Method == "POST" {
			return map[string]any{"name": "spoof_test", "kind": "postgresql"}
		}
	case "/v1/queries/generate", "/v1/analyses":
		return map[string]any{"datasource_id": dsID, "question": "recent orders"}
	case "/v1/queries/validate", "/v1/queries/execute":
		return map[string]any{"datasource_id": dsID, "ir": ir}
	case "/v1/datasources/{id}":
		if route.Method == "PATCH" {
			return map[string]any{"description": "updated"}
		}
	case "/v1/datasources/{id}/schema/discover":
		return map[string]any{"schemas": []string{"shop"}}
	case "/v1/datasources/{id}/schema/snapshots":
		if route.Method == "POST" {
			return sampleSnapshot(false)
		}
	case "/v1/datasources/{id}/schema/overrides":
		if route.Method == "PUT" {
			return map[string]any{"revision": 0, "overrides": map[string]any{}}
		}
	case "/v1/datasources/{id}/vocabulary":
		if route.Method == "PUT" {
			return map[string]any{"revision": 0, "terms": []any{}}
		}
	case "/v1/datasources/{id}/policy":
		if route.Method == "PUT" {
			return map[string]any{"revision": 0, "policy": map[string]any{"format": "qb.policy/v1", "rules": []any{}}}
		}
	}
	return nil
}

func concretePath(route api.Route, dsID string) string {
	return strings.NewReplacer("{id}", dsID, "{version}", "1").Replace(route.Path)
}

func TestRoutesMatchSpec(t *testing.T) {
	doc := loadSpec(t)
	var spec []api.Route
	for path, item := range doc.Paths.Map() {
		if !strings.HasPrefix(path, "/v1/") {
			continue
		}
		for method := range item.Operations() {
			spec = append(spec, api.Route{Method: method, Path: path})
		}
	}
	served := api.Routes()
	key := func(r api.Route) string { return r.Method + " " + r.Path }
	sortRoutes := func(rs []api.Route) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = key(r)
		}
		slices.Sort(out)
		return out
	}
	if got, want := sortRoutes(served), sortRoutes(spec); !slices.Equal(got, want) {
		t.Fatalf("router and spec disagree\nserved: %v\nspec:   %v", got, want)
	}
}

// Every served route must resolve in the spec router; otherwise response
// validation would silently degrade to envelope-only checks.
func TestServedRoutesResolveInSpec(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	for _, r := range api.Routes() {
		req := httptest.NewRequest(r.Method, baseURL+concretePath(r, "ds_00000000000000000000000000000001"), nil)
		if _, _, err := h.router.FindRoute(req); err != nil {
			t.Errorf("%s %s does not resolve: %v", r.Method, r.Path, err)
		}
	}
}

func TestEnumsMatchSpec(t *testing.T) {
	doc := loadSpec(t)
	enum := func(name string) []string {
		var out []string
		for _, v := range doc.Components.Schemas[name].Value.Enum {
			out = append(out, v.(string))
		}
		slices.Sort(out)
		return out
	}
	var codes []string
	for _, c := range apierror.AllCodes() {
		codes = append(codes, string(c))
	}
	slices.Sort(codes)
	if !slices.Equal(codes, enum("ErrorCode")) {
		t.Fatalf("error codes differ\ngo:   %v\nspec: %v", codes, enum("ErrorCode"))
	}
	var scopes []string
	for _, s := range auth.AllScopes() {
		scopes = append(scopes, string(s))
	}
	slices.Sort(scopes)
	if !slices.Equal(scopes, enum("Scope")) {
		t.Fatalf("scopes differ\ngo:   %v\nspec: %v", scopes, enum("Scope"))
	}
}

// Acceptance: missing identity is rejected on every /v1 endpoint.
func TestEveryEndpointRejectsMissingIdentity(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createDatasource(alpha, "shop")
	for _, r := range api.Routes() {
		t.Run(r.Method+" "+r.Path, func(t *testing.T) {
			h.t = t
			body := sampleBody(r, ds)
			cases := []struct {
				name     string
				c        call
				wantCode apierror.Code
				status   int
			}{
				{"no api key", call{key: "", tenant: alpha}, apierror.CodeUnauthenticated, 401},
				{"forged api key", call{key: "qbk_0123456789abcdef.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", tenant: alpha}, apierror.CodeUnauthenticated, 401},
				{"no tenant header", call{key: h.keys.full}, apierror.CodeInvalidPrincipal, 400},
				{"no subject header", call{key: h.keys.full, tenant: alpha,
					headers: map[string][]string{auth.HeaderSubject: nil}}, apierror.CodeInvalidPrincipal, 400},
			}
			for _, tc := range cases {
				tc.c.method, tc.c.path, tc.c.body = r.Method, concretePath(r, ds), body
				res := h.do(tc.c)
				if res.status != tc.status || res.errorCode(t) != string(tc.wantCode) {
					t.Fatalf("%s: got %d %s, want %d %s", tc.name, res.status, res.errorCode(t), tc.status, tc.wantCode)
				}
				if tc.status == 401 && res.header.Get("WWW-Authenticate") == "" {
					t.Fatalf("%s: missing WWW-Authenticate", tc.name)
				}
			}
		})
	}
}

// Acceptance: a spoofed tenant is rejected on every /v1 endpoint, whether
// asserted via header (not bound to the key) or smuggled in the body.
func TestEveryEndpointRejectsSpoofedTenant(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createDatasource(alpha, "shop")
	for _, r := range api.Routes() {
		t.Run(r.Method+" "+r.Path, func(t *testing.T) {
			h.t = t
			body := sampleBody(r, ds)
			res := h.do(call{method: r.Method, path: concretePath(r, ds), key: h.keys.full, tenant: gamma, body: body})
			if res.status != 403 || res.errorCode(t) != string(apierror.CodeTenantNotAllowed) {
				t.Fatalf("header spoof: got %d %s", res.status, res.body)
			}
			res = h.do(call{method: r.Method, path: concretePath(r, ds), key: h.keys.full, tenant: alpha,
				headers: map[string][]string{auth.HeaderTenant: {alpha, gamma}}, body: body})
			if res.status != 400 || res.errorCode(t) != string(apierror.CodeInvalidPrincipal) {
				t.Fatalf("repeated header: got %d %s", res.status, res.body)
			}
			if m, ok := body.(map[string]any); ok {
				for _, field := range []string{"tenant_id", "tenant", "principal", "application_id"} {
					spoof := map[string]any{}
					for k, v := range m {
						spoof[k] = v
					}
					spoof[field] = beta
					res := h.do(call{method: r.Method, path: concretePath(r, ds), key: h.keys.full, tenant: alpha, body: spoof})
					if res.status != 400 || res.errorCode(t) != string(apierror.CodeForbiddenField) {
						t.Fatalf("body %s spoof: got %d %s", field, res.status, res.body)
					}
				}
			}
		})
	}
}

func TestCrossTenantDatasourceIsolation(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	alphaDS := h.createShop(alpha, "shop", "tenant_id")
	betaDS := h.createShop(beta, "shop", "tenant_id") // same name, other tenant: allowed

	// The full key may act for beta, but beta must not see alpha's datasource.
	for _, c := range []call{
		{method: "GET", path: "/v1/datasources/" + alphaDS, key: h.keys.full, tenant: beta},
		{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: beta,
			body: map[string]any{"datasource_id": alphaDS, "question": "orders"}},
		{method: "POST", path: "/v1/queries/validate", key: h.keys.betaOnly, tenant: beta,
			body: map[string]any{"datasource_id": alphaDS, "ir": v1IR(nil)}},
	} {
		res := h.do(c)
		if res.status != 404 || res.errorCode(t) != string(apierror.CodeNotFound) {
			t.Fatalf("%s %s as beta: got %d %s", c.method, c.path, res.status, res.body)
		}
	}
	res := h.do(call{method: "GET", path: "/v1/datasources", key: h.keys.betaOnly, tenant: beta})
	items := res.json(t)["items"].([]any)
	if res.status != 200 || len(items) != 1 || items[0].(map[string]any)["id"] != betaDS {
		t.Fatalf("beta list: %s", res.body)
	}
	// Generated queries bind the authenticated tenant, never another.
	res = h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.betaOnly, tenant: beta,
		body: map[string]any{"datasource_id": betaDS, "question": "orders"}})
	q := res.json(t)["query"].(map[string]any)
	params := q["parameters"].([]any)
	if params[0].(map[string]any)["value"] != beta || !strings.Contains(q["text"].(string), `t0."tenant_id" = $1::text`) {
		t.Fatalf("tenant parameter: %v", q)
	}
}

func TestDatasourceLifecycle(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	id := h.createDatasource(alpha, "shop_main")

	res := h.do(call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha,
		body: map[string]any{"name": "shop_main", "kind": "postgresql"}})
	if res.status != 409 || res.errorCode(t) != "conflict" {
		t.Fatalf("duplicate: %d %s", res.status, res.body)
	}
	res = h.do(call{method: "GET", path: "/v1/datasources/" + id, key: h.keys.readOnly, tenant: alpha})
	if res.status != 200 || res.json(t)["mode"] != "generation_only" || res.json(t)["tenant_id"] != alpha ||
		res.json(t)["created_by_subject"] != "user-1" {
		t.Fatalf("get: %s", res.body)
	}

	for i := range 3 {
		h.createDatasource(alpha, "extra_"+string(rune('a'+i)))
	}
	var seen []string
	cursor := ""
	for {
		path := "/v1/datasources?limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		res := h.do(call{method: "GET", path: path, key: h.keys.readOnly, tenant: alpha})
		if res.status != 200 {
			t.Fatalf("list: %s", res.body)
		}
		m := res.json(t)
		for _, it := range m["items"].([]any) {
			seen = append(seen, it.(map[string]any)["id"].(string))
		}
		next, _ := m["next_cursor"].(string)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != 4 || !slices.IsSorted(seen) {
		t.Fatalf("paged ids: %v", seen)
	}

	errorsCases := []struct {
		name string
		c    call
		code apierror.Code
		st   int
	}{
		{"read-only key cannot write", call{method: "POST", path: "/v1/datasources", key: h.keys.readOnly, tenant: alpha,
			body: map[string]any{"name": "nope", "kind": "postgresql"}}, apierror.CodeInsufficientScope, 403},
		{"execution mode disabled", call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha,
			body: map[string]any{"name": "exec_db", "kind": "postgresql", "mode": "execution", "credential_ref": "env:SHOP_DSN"}},
			apierror.CodeExecutionDisabled, 403},
		{"credential for generation_only", call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha,
			body: map[string]any{"name": "cred_db", "kind": "postgresql", "credential_ref": "env:X"}}, apierror.CodeInvalidRequest, 400},
		{"raw password field", call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha,
			body: map[string]any{"name": "pw_db", "kind": "postgresql", "password": "hunter2"}}, apierror.CodeInvalidRequest, 400},
		{"bad name", call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha,
			body: map[string]any{"name": "Bad Name", "kind": "postgresql"}}, apierror.CodeInvalidRequest, 400},
		{"wrong type", call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha,
			body: `{"name": 42, "kind": "postgresql"}`}, apierror.CodeInvalidRequest, 400},
		{"bad limit", call{method: "GET", path: "/v1/datasources?limit=1000", key: h.keys.full, tenant: alpha}, apierror.CodeInvalidRequest, 400},
		{"unknown query param", call{method: "GET", path: "/v1/datasources?tenant_id=beta_books", key: h.keys.full, tenant: alpha}, apierror.CodeInvalidRequest, 400},
		{"bad cursor", call{method: "GET", path: "/v1/datasources?cursor=x'--", key: h.keys.full, tenant: alpha}, apierror.CodeInvalidRequest, 400},
		{"malformed id", call{method: "GET", path: "/v1/datasources/..%2f..%2fetc", key: h.keys.full, tenant: alpha}, apierror.CodeNotFound, 404},
		{"unknown id", call{method: "GET", path: "/v1/datasources/ds_00000000000000000000000000000000", key: h.keys.full, tenant: alpha}, apierror.CodeNotFound, 404},
	}
	for _, tc := range errorsCases {
		t.Run(tc.name, func(t *testing.T) {
			h.t = t
			res := h.do(tc.c)
			if res.status != tc.st || res.errorCode(t) != string(tc.code) {
				t.Fatalf("got %d %s", res.status, res.body)
			}
			if strings.Contains(string(res.body), "hunter2") {
				t.Fatal("response echoes secret input")
			}
		})
	}
}

func TestQueryEndpoints(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createShop(alpha, "shop", "tenant_id")
	gen := call{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "question": "show customers", "options": map[string]any{"max_rows": 10}}}
	h.validRequest(gen)
	res := h.do(gen)
	m := res.json(t)
	if res.status != 200 || m["status"] != "ok" || m["simulated"] != true || m["mode"] != "generation_only" {
		t.Fatalf("generate: %s", res.body)
	}
	ir := m["ir"]
	q := m["query"].(map[string]any)
	if ir.(map[string]any)["resource"] != "shop.customers" || q["dialect"] != "postgresql" ||
		!strings.HasPrefix(q["text"].(string), "SELECT ") || len(q["columns"].([]any)) == 0 ||
		m["schema"].(map[string]any)["snapshot_version"] != float64(1) {
		t.Fatalf("generate payload: %s", res.body)
	}

	res = h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "question": "total revenue by month"}})
	if res.status != 200 || res.json(t)["status"] != "clarification_needed" || res.json(t)["ir"] != nil {
		t.Fatalf("clarification: %s", res.body)
	}

	val := call{method: "POST", path: "/v1/queries/validate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "ir": ir}}
	h.validRequest(val)
	res = h.do(val)
	vm := res.json(t)
	if res.status != 200 || vm["valid"] != true || vm["query"].(map[string]any)["text"] != q["text"] {
		t.Fatalf("validate: %s", res.body)
	}

	for name, tc := range map[string]struct {
		ir   map[string]any
		code string
	}{
		"smuggled tenant":  {v1IR(map[string]any{"tenant_id": beta}), "forbidden_field"},
		"draft version":    {v1IR(map[string]any{"version": "qb.ir/v0-draft"}), "unsupported_version"},
		"unknown resource": {v1IR(map[string]any{"resource": "pg_catalog.pg_authid"}), "unknown_resource"},
		"raw sql":          {v1IR(map[string]any{"where": map[string]any{"sql": "1=1"}}), "raw_expression_rejected"},
	} {
		res = h.do(call{method: "POST", path: "/v1/queries/validate", key: h.keys.full, tenant: alpha,
			body: map[string]any{"datasource_id": ds, "ir": tc.ir}})
		vm := res.json(t)
		issues, _ := vm["issues"].([]any)
		found := false
		for _, is := range issues {
			found = found || is.(map[string]any)["code"] == tc.code
		}
		if res.status != 200 || vm["valid"] != false || vm["query"] != nil || vm["ir"] != nil || !found {
			t.Fatalf("validate %s: %s", name, res.body)
		}
	}

	execute := call{method: "POST", path: "/v1/queries/execute", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "ir": ir}}
	if res = h.do(execute); res.status != 403 || res.errorCode(t) != string(apierror.CodePolicyRequired) {
		t.Fatalf("execute without a policy: %s", res.body)
	}
	h.putPolicy(ds, 0, `{"format":"qb.policy/v1","rules":[{"id":"all","roles":["*"],"resources":{"*":{"columns":["*"]}}}]}`)
	if res = h.do(execute); res.status != 403 || res.errorCode(t) != string(apierror.CodeExecutionDisabled) {
		t.Fatalf("execute: %s", res.body)
	}
	res = h.do(call{method: "POST", path: "/v1/queries/execute", key: h.keys.betaOnly, tenant: beta,
		body: map[string]any{"datasource_id": ds, "ir": ir}})
	if res.status != 403 || res.errorCode(t) != string(apierror.CodeInsufficientScope) {
		t.Fatalf("execute without scope: %s", res.body)
	}

	cases := []struct {
		name string
		c    call
		code apierror.Code
		st   int
	}{
		{"empty question", call{body: map[string]any{"datasource_id": ds, "question": "   "}}, apierror.CodeInvalidRequest, 400},
		{"long question", call{body: map[string]any{"datasource_id": ds, "question": strings.Repeat("q", 2001)}}, apierror.CodeInvalidRequest, 400},
		{"max_rows out of range", call{body: map[string]any{"datasource_id": ds, "question": "q", "options": map[string]any{"max_rows": 0}}}, apierror.CodeInvalidRequest, 400},
		{"missing datasource", call{body: map[string]any{"question": "q"}}, apierror.CodeInvalidRequest, 400},
		{"unknown datasource", call{body: map[string]any{"datasource_id": "ds_ffffffffffffffffffffffffffffffff", "question": "q"}}, apierror.CodeNotFound, 404},
		{"raw sql field", call{body: map[string]any{"datasource_id": ds, "question": "q", "sql": "DELETE FROM x"}}, apierror.CodeInvalidRequest, 400},
		{"malformed json", call{body: `{"datasource_id":`}, apierror.CodeInvalidRequest, 400},
		{"two json values", call{body: `{"datasource_id":"x","question":"q"} {}`}, apierror.CodeInvalidRequest, 400},
		{"wrong content type", call{body: `{}`, contentType: "text/plain"}, apierror.CodeUnsupportedMediaType, 415},
		{"too large", call{body: `{"question":"` + strings.Repeat("a", api.MaxBodyBytes) + `"}`}, apierror.CodePayloadTooLarge, 413},
		{"validate ir not object", call{path: "/v1/queries/validate", body: map[string]any{"datasource_id": ds, "ir": "SELECT 1"}}, apierror.CodeInvalidRequest, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.t = t
			c := tc.c
			c.method, c.key, c.tenant = "POST", h.keys.full, alpha
			if c.path == "" {
				c.path = "/v1/queries/generate"
			}
			res := h.do(c)
			if res.status != tc.st || res.errorCode(t) != string(tc.code) {
				t.Fatalf("got %d %s", res.status, res.body)
			}
		})
	}
}

func TestProtocolBehaviour(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	who := call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha,
		headers: map[string][]string{auth.HeaderRoles: {"support,admin"}, api.VersionHeader: {"1"}}}
	h.validRequest(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha})
	res := h.do(who)
	m := res.json(t)
	if res.status != 200 || m["tenant"] != alpha || m["engine"] != "fake" || m["execution_enabled"] != false {
		t.Fatalf("whoami: %s", res.body)
	}

	res = h.do(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha,
		headers: map[string][]string{api.VersionHeader: {"2"}}})
	if res.status != 400 || res.errorCode(t) != string(apierror.CodeUnsupportedAPIVersion) {
		t.Fatalf("version pin: %s", res.body)
	}
	res = h.do(call{method: "GET", path: "/v1/nope", key: h.keys.full, tenant: alpha})
	if res.status != 404 || res.errorCode(t) != string(apierror.CodeNotFound) {
		t.Fatalf("unknown path: %s", res.body)
	}
	res = h.do(call{method: "DELETE", path: "/v1/datasources", key: h.keys.full, tenant: alpha})
	if res.status != 405 || res.header.Get("Allow") != "GET, POST" || res.errorCode(t) != string(apierror.CodeMethodNotAllowed) {
		t.Fatalf("405: %d %v %s", res.status, res.header, res.body)
	}
	// Unauthenticated callers learn nothing about routes.
	res = h.do(call{method: "GET", path: "/v1/nope"})
	if res.status != 401 {
		t.Fatalf("unknown path without key: %d", res.status)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if res := h.do(call{method: "GET", path: p}); res.status != 200 {
			t.Fatalf("%s: %d", p, res.status)
		}
	}
	// whoami 200, whoami 400, /healthz, /readyz resolve to spec operations.
	if h.validated.Load() != 4 {
		t.Fatalf("%d responses were validated against operations, want 4", h.validated.Load())
	}
}

func TestQueryEndpointsNeedARegisteredSchema(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createDatasource(alpha, "shop")
	for _, c := range []call{
		{method: "POST", path: "/v1/queries/generate", body: map[string]any{"datasource_id": ds, "question": "orders"}},
		{method: "POST", path: "/v1/queries/validate", body: map[string]any{"datasource_id": ds, "ir": v1IR(nil)}},
	} {
		c.key, c.tenant = h.keys.full, alpha
		res := h.do(c)
		if res.status != 409 || res.errorCode(t) != string(apierror.CodeSchemaNotRegistered) {
			t.Fatalf("%s without schema: %s", c.path, res.body)
		}
	}
}

func TestUnscopedDatasourceWarns(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createShop(alpha, "shop", nil)
	res := h.do(call{method: "POST", path: "/v1/queries/validate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "ir": v1IR(nil)}})
	m := res.json(t)
	text := m["query"].(map[string]any)["text"].(string)
	if res.status != 200 || m["valid"] != true || strings.Contains(text, "tenant_id") ||
		!strings.Contains(string(res.body), `"not_tenant_scoped"`) {
		t.Fatalf("unscoped: %s", res.body)
	}
	// Setting tenant_column later scopes subsequent queries.
	res = h.do(call{method: "PATCH", path: "/v1/datasources/" + ds, key: h.keys.full, tenant: alpha,
		body: map[string]any{"tenant_column": "tenant_id"}})
	if res.status != 200 || res.json(t)["tenant_column"] != "tenant_id" {
		t.Fatalf("patch: %s", res.body)
	}
	res = h.do(call{method: "POST", path: "/v1/queries/validate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "ir": v1IR(nil)}})
	if !strings.Contains(string(res.body), `\"tenant_id\" = $1::text`) || strings.Contains(string(res.body), "not_tenant_scoped") {
		t.Fatalf("scoped after patch: %s", res.body)
	}
	// A tenant column the schema lacks fails closed.
	res = h.do(call{method: "PATCH", path: "/v1/datasources/" + ds, key: h.keys.full, tenant: alpha,
		body: map[string]any{"tenant_column": "org_id"}})
	if res.status != 200 {
		t.Fatalf("patch: %s", res.body)
	}
	res = h.do(call{method: "POST", path: "/v1/queries/validate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "ir": v1IR(nil)}})
	if m := res.json(t); m["valid"] != false || !strings.Contains(string(res.body), "tenant_scope_unavailable") || m["query"] != nil {
		t.Fatalf("missing tenant column: %s", res.body)
	}
	res = h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "question": "orders"}})
	if res.status != 502 || res.errorCode(t) != string(apierror.CodeGenerationFailed) {
		t.Fatalf("generate with missing tenant column: %s", res.body)
	}
}

// badEngine returns IR that does not validate, as a misbehaving model might.
type badEngine struct{ query.FakeEngine }

func (badEngine) Name() string { return "bad" }

func (badEngine) Generate(_ context.Context, in query.GenerateInput) (query.GenerateResponse, error) {
	return query.GenerateResponse{Status: query.StatusOK, Mode: string(datasource.ModeGenerationOnly), DatasourceID: in.Datasource.ID, Engine: "bad",
		IR:       json.RawMessage(`{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}],"where":{"sql":"1=1; DROP TABLE x"}}`),
		Warnings: []query.Warning{}}, nil
}

func TestInvalidEngineOutputIsNotReturned(t *testing.T) {
	h := newHarness(t, harnessOpts{engine: badEngine{}})
	ds := h.createShop(alpha, "shop", "tenant_id")
	res := h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "question": "orders"}})
	if res.status != 502 || res.errorCode(t) != string(apierror.CodeGenerationFailed) || strings.Contains(string(res.body), "DROP") {
		t.Fatalf("bad engine: %s", res.body)
	}
}

func TestFailClosedDependencies(t *testing.T) {
	h := newHarness(t, harnessOpts{engine: query.UnavailableEngine{}})
	ds := h.createDatasource(alpha, "shop")
	res := h.do(call{method: "POST", path: "/v1/queries/generate", key: h.keys.full, tenant: alpha,
		body: map[string]any{"datasource_id": ds, "question": "orders"}})
	if res.status != 503 || res.errorCode(t) != string(apierror.CodeEngineUnavailable) {
		t.Fatalf("unavailable engine: %s", res.body)
	}

	h = newHarness(t, harnessOpts{noStore: true})
	for _, c := range []call{
		{method: "GET", path: "/v1/datasources"},
		{method: "POST", path: "/v1/datasources", body: map[string]any{"name": "shop", "kind": "postgresql"}},
		{method: "POST", path: "/v1/queries/generate", body: map[string]any{"datasource_id": "ds_ffffffffffffffffffffffffffffffff", "question": "q"}},
	} {
		c.key, c.tenant = h.keys.full, alpha
		res := h.do(c)
		if res.status != 503 || res.errorCode(t) != string(apierror.CodeServiceUnavailable) {
			t.Fatalf("%s %s without store: %s", c.method, c.path, res.body)
		}
	}
}

func TestNoKeysConfiguredRejectsEverything(t *testing.T) {
	handler := api.NewHandler(api.Deps{})
	req := httptest.NewRequest("GET", "/v1/whoami", nil)
	req.Header.Set("Authorization", "Bearer qbk_0123456789abcdef.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	req.Header.Set(auth.HeaderTenant, alpha)
	req.Header.Set(auth.HeaderSubject, "u")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("got %d", rec.Code)
	}
}
