// Package api implements the versioned /v1 HTTP API described by
// api/openapi.yaml. Every /v1 request is authenticated first; handlers obtain
// tenant and identity only from the authenticated principal.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/limits"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// Versioning. The major API version is in the path; QB-API-Version lets a
// client pin it explicitly and is echoed on every /v1 response.
const (
	VersionHeader  = "QB-API-Version"
	CurrentVersion = "1"
	MaxBodyBytes   = 64 << 10
	// DefaultMetadataTimeout is far more than a healthy store needs.
	DefaultMetadataTimeout = 5 * time.Second
	defaultLimit           = 50
	maxLimit               = 100
)

// forbiddenBodyFields are identity fields a client might try to smuggle into
// a body. They get a specific error so integrators learn identity is derived
// from authentication, not request content.
var forbiddenBodyFields = []string{
	"tenant", "tenant_id", "tenantid", "principal", "subject", "roles",
	"application_id", "app_id", "user_id", "scopes",
}

// Deps are the API's injected dependencies.
type Deps struct {
	Auth *auth.Authenticator
	// Datasources may be nil when no metadata store is configured; dependent
	// endpoints then return 503 service_unavailable.
	Datasources datasource.Store
	Engine      query.Engine
	// ExecutionEnabled lets execute run queries, on datasources in execution
	// mode whose adapter implements adapter.Executor. It needs Audit.
	ExecutionEnabled bool
	// Audit records executions; without it nothing is executed.
	Audit  audit.Log
	Logger *slog.Logger
	// Schemas is the schema registry; nil (no metadata store) makes schema
	// endpoints return 503.
	Schemas schema.Registry
	// Vocabulary stores registered terms; nil (no metadata store) makes
	// vocabulary and search index endpoints return 503.
	Vocabulary vocab.Store
	// Policies stores access policies; required whenever Schemas is set
	// (without it nothing can be queried).
	Policies policy.Store
	// RequirePolicy refuses queries on datasources without a policy.
	RequirePolicy bool
	// Indexer maintains search embeddings; nil (no embedding provider)
	// makes search index endpoints return 503.
	Indexer *retrieval.Indexer
	// Adapters compile queries and define the datasource kinds. Without any,
	// no datasource can be registered or queried.
	Adapters *adapter.Registry
	// Clock supplies "now" for relative time values in IR; time.Now when nil.
	Clock func() time.Time
	// GenerateWriteTimeout, when positive, replaces the server's write
	// timeout for /v1/queries/generate responses, which wait on a model.
	GenerateWriteTimeout time.Duration
	// ExecuteWriteTimeout is the same for /v1/queries/execute.
	ExecuteWriteTimeout time.Duration
	// Agent answers /v1/analyses; nil disables it. It needs ExecutionEnabled
	// and a model engine.
	Agent *agent.Agent
	// AnalysisWriteTimeout is the write timeout for its responses.
	AnalysisWriteTimeout time.Duration
	// MetadataTimeout bounds each use of the metadata store, waiting for a
	// connection included, and whole requests that do nothing else;
	// DefaultMetadataTimeout when 0.
	MetadataTimeout time.Duration
	// Requests limits every tenant's requests, GenerationRate those that
	// generate, and Generations how many generate at once. Nil is no limit.
	Requests, GenerationRate *limits.Rate
	Generations              *limits.Gate
}

type server struct {
	Deps
	planner *query.Planner
	kinds   datasource.Kinds
}

// Route is one method+path the API serves (used by the contract test to
// check router and OpenAPI document agree).
type Route struct{ Method, Path string }

type route struct {
	method, pattern string     // pattern uses OpenAPI-compatible {param} syntax
	scope           auth.Scope // empty: authentication only
	handler         http.HandlerFunc
}

func (s *server) routes() []route {
	return []route{
		{http.MethodGet, "/v1/whoami", "", s.whoami},
		{http.MethodGet, "/v1/adapters", auth.ScopeDatasourcesRead, s.listAdapters},
		{http.MethodGet, "/v1/datasources", auth.ScopeDatasourcesRead, s.listDatasources},
		{http.MethodPost, "/v1/datasources", auth.ScopeDatasourcesWrite, s.createDatasource},
		{http.MethodGet, "/v1/datasources/{id}", auth.ScopeDatasourcesRead, s.getDatasource},
		{http.MethodPatch, "/v1/datasources/{id}", auth.ScopeDatasourcesWrite, s.updateDatasource},
		{http.MethodGet, "/v1/datasources/{id}/schema", auth.ScopeSchemaRead, s.getEffectiveSchema},
		{http.MethodPost, "/v1/datasources/{id}/schema/discover", auth.ScopeSchemaWrite, s.discoverSchema},
		{http.MethodGet, "/v1/datasources/{id}/schema/snapshots", auth.ScopeSchemaRead, s.listSnapshots},
		{http.MethodPost, "/v1/datasources/{id}/schema/snapshots", auth.ScopeSchemaWrite, s.uploadSnapshot},
		{http.MethodGet, "/v1/datasources/{id}/schema/snapshots/{version}", auth.ScopeSchemaRead, s.getSnapshot},
		{http.MethodGet, "/v1/datasources/{id}/schema/diff", auth.ScopeSchemaRead, s.diffSnapshots},
		{http.MethodGet, "/v1/datasources/{id}/schema/overrides", auth.ScopeSchemaRead, s.getOverrides},
		{http.MethodPut, "/v1/datasources/{id}/schema/overrides", auth.ScopeSchemaWrite, s.putOverrides},
		{http.MethodGet, "/v1/datasources/{id}/vocabulary", auth.ScopeSchemaRead, s.getVocabulary},
		{http.MethodPut, "/v1/datasources/{id}/vocabulary", auth.ScopeSchemaWrite, s.putVocabulary},
		{http.MethodGet, "/v1/datasources/{id}/policy", auth.ScopePolicyRead, s.getPolicy},
		{http.MethodPut, "/v1/datasources/{id}/policy", auth.ScopePolicyWrite, s.putPolicy},
		{http.MethodGet, "/v1/datasources/{id}/search-index", auth.ScopeSchemaRead, s.getSearchIndex},
		{http.MethodPost, "/v1/datasources/{id}/search-index/refresh", auth.ScopeSchemaWrite, s.refreshSearchIndex},
		{http.MethodPost, "/v1/queries/generate", auth.ScopeQueryGenerate, s.generate},
		{http.MethodPost, "/v1/queries/validate", auth.ScopeQueryGenerate, s.validate},
		{http.MethodPost, "/v1/queries/execute", auth.ScopeQueryExecute, s.execute},
		{http.MethodPost, "/v1/analyses", auth.ScopeAnalysisRun, s.analyze},
	}
}

// Routes lists every served method+path in OpenAPI path syntax.
func Routes() []Route {
	var out []Route
	for _, r := range (&server{}).routes() {
		out = append(out, Route{r.method, r.pattern})
	}
	return out
}

// NewHandler returns the /v1 handler. Mount it at "/v1/".
func NewHandler(d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.Engine == nil {
		d.Engine = query.UnavailableEngine{}
	}
	if d.Auth == nil {
		d.Auth = auth.NewAuthenticator(auth.KeyFile{Version: auth.KeyFileVersion}, nil)
	}
	s := &server{Deps: d, kinds: datasource.Kinds{}}
	for _, k := range d.Adapters.Kinds() {
		a := d.Adapters.Get(k)
		_, discovery := a.(adapter.SchemaDiscoverer)
		_, execution := a.(adapter.Executor)
		s.kinds[datasource.Kind(k)] = datasource.KindInfo{Discovery: discovery, Execution: execution && d.ExecutionEnabled, TenantScope: a.Manifest().Capabilities.TenantScope}
	}
	if d.Schemas != nil {
		s.planner = &query.Planner{Registry: d.Schemas, Policies: d.Policies, Adapters: d.Adapters,
			RequirePolicy: d.RequirePolicy, Now: d.Clock}
	}

	// Group by pattern so wrong methods get a JSON 405 with Allow.
	byPattern := map[string]map[string]http.HandlerFunc{}
	var order []string
	for _, r := range s.routes() {
		h := s.bounded(r.pattern, r.handler)
		if r.scope != "" {
			h = auth.RequireScope(r.scope, s.Logger, h)
		}
		if byPattern[r.pattern] == nil {
			byPattern[r.pattern] = map[string]http.HandlerFunc{}
			order = append(order, r.pattern)
		}
		byPattern[r.pattern][r.method] = h
	}
	mux := http.NewServeMux()
	for _, p := range order {
		mux.HandleFunc(p, s.dispatch(byPattern[p]))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, apierror.NotFound("no such API endpoint"))
	})
	// Version handling wraps authentication so every /v1 response, including
	// 401s, carries QB-API-Version.
	next := s.versioned(auth.Middleware(s.Auth, s.Logger, s.rateLimited(mux)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "/" {
			telemetry.SetRoute(r.Context(), pattern)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) dispatch(methods map[string]http.HandlerFunc) http.HandlerFunc {
	allow := make([]string, 0, len(methods))
	for m := range methods {
		allow = append(allow, m)
	}
	sort.Strings(allow)
	return func(w http.ResponseWriter, r *http.Request) {
		if h, ok := methods[r.Method]; ok {
			h(w, r)
			return
		}
		w.Header().Set("Allow", strings.Join(allow, ", "))
		s.fail(w, r, apierror.New(http.StatusMethodNotAllowed, apierror.CodeMethodNotAllowed, "method not allowed"))
	}
}

// versioned echoes the API version and rejects unsupported pins.
func (s *server) versioned(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(VersionHeader, CurrentVersion)
		if v := r.Header.Values(VersionHeader); len(v) > 1 || (len(v) == 1 && strings.TrimSpace(v[0]) != CurrentVersion) {
			s.fail(w, r, apierror.New(http.StatusBadRequest, apierror.CodeUnsupportedAPIVersion,
				"unsupported API version; this gateway supports "+CurrentVersion,
				apierror.Detail{Field: VersionHeader, Reason: "must be " + CurrentVersion}))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	apierror.Write(w, r, s.Logger, err)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decode enforces content type, a body size cap, strict field matching and a
// single JSON value. Identity fields in the body are explicitly forbidden.
func decode(w http.ResponseWriter, r *http.Request, dst any) *apierror.Error {
	return decodeLimit(w, r, dst, MaxBodyBytes)
}

// decodeLimit is decode with a route-specific body size cap.
func decodeLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) *apierror.Error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return apierror.New(http.StatusUnsupportedMediaType, apierror.CodeUnsupportedMediaType,
			"Content-Type must be application/json")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return apierror.New(http.StatusRequestEntityTooLarge, apierror.CodePayloadTooLarge,
				"request body exceeds "+strconv.FormatInt(limit, 10)+" bytes")
		}
		return apierror.InvalidRequest("could not read request body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			field = strings.Trim(field, `"`)
			if slices.Contains(forbiddenBodyFields, strings.ToLower(field)) {
				return apierror.New(http.StatusBadRequest, apierror.CodeForbiddenField,
					"identity fields are not accepted in request bodies; tenant and identity are derived from authentication",
					apierror.Detail{Field: field, Reason: "forbidden"})
			}
			return apierror.InvalidRequest("unknown field in request body",
				apierror.Detail{Field: field, Reason: "unknown field"})
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return apierror.InvalidRequest("wrong type in request body",
				apierror.Detail{Field: typeErr.Field, Reason: "expected " + typeErr.Type.String()})
		}
		return apierror.InvalidRequest("request body must be a single valid JSON object")
	}
	if dec.More() {
		return apierror.InvalidRequest("request body must be a single valid JSON object")
	}
	return nil
}

func principal(r *http.Request) auth.Principal {
	p, _ := auth.FromContext(r.Context())
	return p
}
