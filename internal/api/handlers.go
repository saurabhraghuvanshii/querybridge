package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
)

// WhoAmIResponse echoes the server-derived principal and gateway mode.
type WhoAmIResponse struct {
	ApplicationID    string   `json:"application_id"`
	KeyID            string   `json:"key_id"`
	Tenant           string   `json:"tenant"`
	Subject          string   `json:"subject"`
	Roles            []string `json:"roles"`
	Scopes           []string `json:"scopes"`
	APIVersion       string   `json:"api_version"`
	Engine           string   `json:"engine"`
	ExecutionEnabled bool     `json:"execution_enabled"`
}

func (s *server) whoami(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	scopes := make([]string, len(p.Scopes))
	for i, sc := range p.Scopes {
		scopes[i] = string(sc)
	}
	writeJSON(w, http.StatusOK, WhoAmIResponse{
		ApplicationID: p.ApplicationID, KeyID: p.KeyID, Tenant: p.Tenant, Subject: p.Subject,
		Roles: p.Roles, Scopes: scopes, APIVersion: CurrentVersion,
		Engine: s.Engine.Name(), ExecutionEnabled: s.ExecutionEnabled,
	})
}

// AdapterInfo describes one datasource kind this gateway can serve.
type AdapterInfo struct {
	adapter.Manifest
	// SchemaDiscovery: POST .../schema/discover works for this kind.
	SchemaDiscovery bool `json:"schema_discovery"`
}

// AdapterList is the GET /v1/adapters response.
type AdapterList struct {
	Items []AdapterInfo `json:"items"`
}

// listAdapters lets clients find out which kinds exist and what queries on
// them can do before they register a datasource or build a query.
func (s *server) listAdapters(w http.ResponseWriter, _ *http.Request) {
	out := AdapterList{Items: []AdapterInfo{}}
	for _, m := range s.Adapters.Manifests() {
		out.Items = append(out.Items, AdapterInfo{Manifest: m, SchemaDiscovery: s.kinds[datasource.Kind(m.Kind)].Discovery})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) storeAvailable(w http.ResponseWriter, r *http.Request) bool {
	if s.Datasources == nil {
		s.fail(w, r, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"metadata store is not configured"))
		return false
	}
	return true
}

func (s *server) createDatasource(w http.ResponseWriter, r *http.Request) {
	var req datasource.CreateRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.Validate(s.ExecutionEnabled, principal(r).Tenant, s.kinds); err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.storeAvailable(w, r) {
		return
	}
	id, err := datasource.NewID()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := principal(r)
	ds, err := s.Datasources.Create(r.Context(), datasource.Datasource{
		ID: id, TenantID: p.Tenant, Name: req.Name, Kind: req.Kind, Mode: req.Mode,
		CredentialRef: req.CredentialRef, IntrospectionCredentialRef: req.IntrospectionCredentialRef,
		TenantColumn: req.TenantColumn,
		Description:  req.Description,
		CreatedByApp: p.ApplicationID, CreatedBySubject: p.Subject,
	})
	if errors.Is(err, datasource.ErrConflict) {
		s.fail(w, r, apierror.New(http.StatusConflict, apierror.CodeConflict,
			"a datasource with this name already exists", apierror.Detail{Field: "name", Reason: "already exists"}))
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.Logger.Info("datasource registered", "request_id", r.Header.Get("X-Request-Id"),
		"tenant", p.Tenant, "application_id", p.ApplicationID, "datasource_id", ds.ID, "mode", string(ds.Mode))
	w.Header().Set("Location", "/v1/datasources/"+ds.ID)
	writeJSON(w, http.StatusCreated, ds)
}

// DatasourceList is the GET /v1/datasources response.
type DatasourceList struct {
	Items      []datasource.Datasource `json:"items"`
	NextCursor *string                 `json:"next_cursor"`
}

func (s *server) listDatasources(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k := range q {
		if k != "limit" && k != "cursor" {
			s.fail(w, r, apierror.InvalidRequest("unknown query parameter", apierror.Detail{Field: k, Reason: "unknown parameter"}))
			return
		}
	}
	limit := defaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxLimit {
			s.fail(w, r, apierror.InvalidRequest("invalid limit", apierror.Detail{Field: "limit", Reason: "integer between 1 and 100"}))
			return
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if cursor != "" && !datasource.ValidID(cursor) {
		s.fail(w, r, apierror.InvalidRequest("invalid cursor", apierror.Detail{Field: "cursor", Reason: "must be a cursor returned by a previous page"}))
		return
	}
	if !s.storeAvailable(w, r) {
		return
	}
	items, next, err := s.Datasources.List(r.Context(), principal(r).Tenant, datasource.ListOptions{Limit: limit, After: cursor})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	resp := DatasourceList{Items: items}
	if resp.Items == nil {
		resp.Items = []datasource.Datasource{}
	}
	if next != "" {
		resp.NextCursor = &next
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) getDatasource(w http.ResponseWriter, r *http.Request) {
	if !s.storeAvailable(w, r) {
		return
	}
	ds, apiErr := s.lookupDatasource(r, r.PathValue("id"))
	if apiErr != nil {
		s.fail(w, r, apiErr)
		return
	}
	writeJSON(w, http.StatusOK, ds)
}

// lookupDatasource resolves a datasource within the principal's tenant. A
// malformed ID and another tenant's ID both produce the same 404, so the
// API does not reveal which IDs exist.
func (s *server) lookupDatasource(r *http.Request, id string) (datasource.Datasource, error) {
	notFound := apierror.NotFound("datasource not found")
	if !datasource.ValidID(id) {
		return datasource.Datasource{}, notFound
	}
	ds, err := s.Datasources.Get(r.Context(), principal(r).Tenant, id)
	if errors.Is(err, datasource.ErrNotFound) {
		return datasource.Datasource{}, notFound
	}
	return ds, err
}

func (s *server) generate(w http.ResponseWriter, r *http.Request) {
	var req query.GenerateRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	var details []apierror.Detail
	q := strings.TrimSpace(req.Question)
	if q == "" || utf8.RuneCountInString(req.Question) > query.MaxQuestionChars {
		details = append(details, apierror.Detail{Field: "question", Reason: "must be 1-2000 characters"})
	}
	if req.Options != nil && req.Options.MaxRows != nil && (*req.Options.MaxRows < 1 || *req.Options.MaxRows > query.MaxRowsLimit) {
		details = append(details, apierror.Detail{Field: "options.max_rows", Reason: "integer between 1 and 1000"})
	}
	if len(details) > 0 {
		s.fail(w, r, apierror.InvalidRequest("invalid generate request", details...))
		return
	}
	req.Question = q
	ds, ok := s.requestDatasource(w, r, req.DatasourceID)
	if !ok {
		return
	}
	if s.GenerateWriteTimeout > 0 {
		// Model calls can outlast the server-wide write timeout; extend it
		// for this response only. Recorders in tests do not support it.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.GenerateWriteTimeout))
	}
	resp, err := s.generateFor(r, ds, req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// generateFor runs the engine and then validates and compiles whatever IR it
// returned against the same schema. The engine is untrusted: IR that does not
// validate is never returned.
func (s *server) generateFor(r *http.Request, ds datasource.Datasource, req query.GenerateRequest) (query.GenerateResponse, error) {
	if s.Engine.Name() == query.EngineUnavailable {
		return s.Engine.Generate(r.Context(), query.GenerateInput{Principal: principal(r), Datasource: ds, Request: req})
	}
	sc, err := s.loadSchema(r, ds)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	entries, _, err := s.vocabularyEntries(r.Context(), principal(r).Tenant, ds, sc)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	check := func(raw json.RawMessage) (query.Plan, error) {
		return s.planner.Plan(r.Context(), sc, principal(r), ds, raw)
	}
	resp, err := s.Engine.Generate(r.Context(), query.GenerateInput{
		Principal: principal(r), Datasource: ds, Schema: &sc.Effective, Vocabulary: entries, Request: req, Check: check})
	if err != nil {
		return query.GenerateResponse{}, err
	}
	resp.Schema = &sc.Ref
	if resp.Status != query.StatusOK {
		resp.IR, resp.Query = nil, nil
		return resp, nil
	}
	plan, err := check(resp.IR)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	if !plan.Valid {
		codes := make([]string, len(plan.Issues))
		for i, is := range plan.Issues {
			codes[i] = is.Code + "@" + is.Path
		}
		s.Logger.Warn("engine produced invalid IR", "request_id", r.Header.Get("X-Request-Id"),
			"tenant", principal(r).Tenant, "datasource_id", ds.ID, "engine", s.Engine.Name(), "issues", codes)
		return query.GenerateResponse{}, apierror.New(http.StatusBadGateway, apierror.CodeGenerationFailed,
			"the engine did not produce a valid query; try rephrasing the question")
	}
	resp.IR, resp.Query = plan.IR, plan.Query
	resp.Warnings = append(resp.Warnings, plan.Warnings...)
	return resp, nil
}

// loadSchema loads ds's schema for planning; 503 without a registry.
func (s *server) loadSchema(r *http.Request, ds datasource.Datasource) (*query.SchemaContext, error) {
	if s.planner == nil {
		return nil, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"metadata store is not configured")
	}
	return s.planner.Load(r.Context(), principal(r).Tenant, ds)
}

func (s *server) validate(w http.ResponseWriter, r *http.Request) {
	var req query.ValidateRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if apiErr := requireIR(req.IR); apiErr != nil {
		s.fail(w, r, apiErr)
		return
	}
	ds, ok := s.requestDatasource(w, r, req.DatasourceID)
	if !ok {
		return
	}
	sc, err := s.loadSchema(r, ds)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	plan, err := s.planner.Plan(r.Context(), sc, principal(r), ds, req.IR)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	resp := query.ValidateResponse{Valid: plan.Valid, DatasourceID: ds.ID, Issues: plan.Issues,
		Warnings: plan.Warnings, IR: plan.IR, Query: plan.Query, Schema: &sc.Ref}
	if resp.Issues == nil {
		resp.Issues = []ir.Issue{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// execute is part of the v1 contract but disabled while the gateway runs in
// generation-only mode (the only mode until phase 11). The request is still
// authenticated, authorized and validated so clients see consistent errors.
func (s *server) execute(w http.ResponseWriter, r *http.Request) {
	var req query.ExecuteRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if apiErr := requireIR(req.IR); apiErr != nil {
		s.fail(w, r, apiErr)
		return
	}
	if _, ok := s.requestDatasource(w, r, req.DatasourceID); !ok {
		return
	}
	s.fail(w, r, apierror.New(http.StatusForbidden, apierror.CodeExecutionDisabled,
		"query execution is disabled; this gateway runs in generation-only mode"))
}

func requireIR(raw json.RawMessage) *apierror.Error {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") {
		return apierror.InvalidRequest("invalid request", apierror.Detail{Field: "ir", Reason: "must be a JSON object"})
	}
	return nil
}

func (s *server) requestDatasource(w http.ResponseWriter, r *http.Request, id string) (datasource.Datasource, bool) {
	if id == "" {
		s.fail(w, r, apierror.InvalidRequest("invalid request", apierror.Detail{Field: "datasource_id", Reason: "required"}))
		return datasource.Datasource{}, false
	}
	if !s.storeAvailable(w, r) {
		return datasource.Datasource{}, false
	}
	ds, err := s.lookupDatasource(r, id)
	if err != nil {
		s.fail(w, r, err)
		return datasource.Datasource{}, false
	}
	return ds, true
}
