package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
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
	AnalysisEnabled  bool     `json:"analysis_enabled"`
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
		Engine: s.Engine.Name(), ExecutionEnabled: s.ExecutionEnabled, AnalysisEnabled: s.Agent != nil,
	})
}

// AdapterInfo describes one datasource kind this gateway can serve.
type AdapterInfo struct {
	adapter.Manifest
	// SchemaDiscovery: POST .../schema/discover works for this kind.
	SchemaDiscovery bool `json:"schema_discovery"`
	// Execution: POST /v1/queries/execute works for this kind.
	Execution bool `json:"execution"`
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
		k := s.kinds[datasource.Kind(m.Kind)]
		out.Items = append(out.Items, AdapterInfo{Manifest: m, SchemaDiscovery: k.Discovery, Execution: k.Execution})
	}
	writeJSON(w, http.StatusOK, out)
}

func errNoStore() *apierror.Error {
	return apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable, "metadata store is not configured")
}

func (s *server) storeAvailable(w http.ResponseWriter, r *http.Request) bool {
	if s.Datasources == nil {
		s.fail(w, r, errNoStore())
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
	s.Logger.InfoContext(r.Context(), "datasource registered", "request_id", r.Header.Get("X-Request-Id"),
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
	ctx, cancel := s.metadata(r.Context())
	defer cancel()
	ds, err := s.Datasources.Get(ctx, principal(r).Tenant, id)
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
	execute := req.Options != nil && req.Options.Execute
	if execute {
		if err := principal(r).CheckScope(auth.ScopeQueryExecute); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	ds, ok := s.requestDatasource(w, r, req.DatasourceID)
	if !ok {
		return
	}
	extendWrite(w, s.GenerateWriteTimeout)
	stages := query.StartStages()
	resp, err := s.generateLimited(r, ds, req, execute, stages)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if execute {
		resp.Mode = query.ModeExecution
		if resp.Status == query.StatusOK {
			extendWrite(w, s.ExecuteWriteTimeout)
			resp.Execution = s.runGenerated(r, ds.ID, resp)
			stages.Done(query.StageExecution)
		}
	}
	resp.Stages = stages.List
	writeJSON(w, http.StatusOK, resp)
}

// runGenerated runs the query of a generate answer exactly as a request to
// execute with its IR and plan_id would.
func (s *server) runGenerated(r *http.Request, ds string, resp query.GenerateResponse) *query.Execution {
	res, err := s.run(r, query.ExecuteRequest{DatasourceID: ds, IR: resp.IR, PlanID: resp.PlanID})
	if err == nil {
		return &query.Execution{Status: query.StatusOK, Result: &res.ResultSet}
	}
	apiErr := apierror.Resolve(r, s.Logger, err)
	return &query.Execution{Status: query.StatusError,
		Error: &query.ExecutionError{Code: apiErr.Code, Message: apiErr.Message, Details: apiErr.Details}}
}

// mayExecute refuses, before a model is asked, what could not be executed
// whatever the query is.
func (s *server) mayExecute(r *http.Request, ds datasource.Datasource, sc *query.SchemaContext) error {
	err := sc.Executable()
	if err == nil {
		err = s.executable(ds)
	}
	if err == nil {
		return nil
	}
	ev, evErr := s.auditEvent(r, query.ExecuteRequest{DatasourceID: ds.ID})
	if evErr != nil {
		return evErr
	}
	if sc.Policy != nil {
		ev.PolicyRevision = sc.Policy.Revision
	}
	s.auditRefused(r, ev, err)
	return err
}

// generateLimited is generateFor within the tenant's limits. The slot is free
// again before a query runs, which has limits of its own.
func (s *server) generateLimited(r *http.Request, ds datasource.Datasource, req query.GenerateRequest, execute bool, stages *query.Stages) (query.GenerateResponse, error) {
	leave, err := s.enterGeneration(r)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	defer leave()
	return s.generateFor(r, ds, req, execute, stages)
}

// generateFor runs the engine and then validates, authorizes and compiles
// whatever IR it returned, for the caller and against the schema the caller
// may see. The engine is untrusted: IR that does not pass is never returned.
// It records in stages what ran.
func (s *server) generateFor(r *http.Request, ds datasource.Datasource, req query.GenerateRequest, execute bool, stages *query.Stages) (query.GenerateResponse, error) {
	p := principal(r)
	if s.Engine.Name() == query.EngineUnavailable {
		return s.Engine.Generate(r.Context(), query.GenerateInput{Principal: p, Datasource: ds, Request: req})
	}
	sc, err := s.loadSchema(r, ds)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	if execute {
		if err := s.mayExecute(r, ds, sc); err != nil {
			return query.GenerateResponse{}, err
		}
	}
	if err := sc.Queryable(); err != nil {
		return query.GenerateResponse{}, err
	}
	if sc.Policy != nil && len(sc.Effective.Resources) == 0 {
		return query.GenerateResponse{}, apierror.New(http.StatusUnprocessableEntity, apierror.CodeQuestionUnsupported,
			"the access policy gives the caller nothing to query in this datasource")
	}
	entries, _, err := s.vocabularyEntries(r.Context(), p.Tenant, ds, &sc.Effective)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	stages.Done(query.StageSchema)
	ctx, span := telemetry.Start(r.Context(), telemetry.StageGeneration)
	check := func(raw json.RawMessage) (query.Plan, error) { return s.planner.Plan(ctx, sc, raw) }
	resp, err := s.Engine.Generate(ctx, query.GenerateInput{Principal: p, Datasource: ds, Schema: &sc.Effective,
		Vocabulary: entries, Request: capRows(req, sc.MaxRows()), Now: s.planner.Clock(), Restricted: sc.Restricted, Check: check})
	span.End(err)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	if len(resp.Stages) > 0 {
		stages.Add(resp.Stages...)
	} else {
		stages.Done(query.StageGeneration)
	}
	// A model can take a minute. Its answer, even a clarification, was made
	// from the schema and policy of back then.
	now, err := s.lookupDatasource(r, ds.ID)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	mctx, cancel := s.metadata(r.Context())
	defer cancel()
	if err := s.planner.CheckUnchanged(mctx, sc, now); err != nil {
		return query.GenerateResponse{}, err
	}
	stages.Done(query.StageRecheck)
	resp.Schema, resp.Policy = &sc.Ref, sc.Policy
	if resp.Status != query.StatusOK {
		resp.IR, resp.Query = nil, nil
		return resp, nil
	}
	plan, err := check(resp.IR)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	if !plan.Valid {
		s.Logger.WarnContext(r.Context(), "engine produced invalid IR", "request_id", r.Header.Get("X-Request-Id"),
			"datasource_id", ds.ID, "engine", s.Engine.Name(), "issues", issueCodes(plan.Issues))
		return query.GenerateResponse{}, apierror.New(http.StatusBadGateway, apierror.CodeGenerationFailed,
			"the engine did not produce a valid query; try rephrasing the question")
	}
	stages.Add(plan.Stages...)
	resp.IR, resp.Query, resp.PlanID = plan.IR, plan.Query, plan.ID
	resp.Warnings = append(resp.Warnings, plan.Warnings...)
	return resp, nil
}

// capRows lowers the number of rows the engine is asked for to what the
// policy accepts, so that it does not propose a query that is then refused.
func capRows(req query.GenerateRequest, limit int) query.GenerateRequest {
	want := query.DefaultMaxRows
	if req.Options != nil && req.Options.MaxRows != nil {
		want = *req.Options.MaxRows
	}
	if want > limit {
		req.Options = &query.GenerateOptions{MaxRows: &limit}
	}
	return req
}

func issueCodes(issues []ir.Issue) []string {
	codes := make([]string, len(issues))
	for i, is := range issues {
		codes[i] = is.LogText()
	}
	return codes
}

// logDenied records a query that the policy refused, for the operator to
// spot probing. It names neither the subject nor anything of the query's
// content. Resources and columns that were never granted are reported as
// unknown and are not recorded: they look like typing mistakes.
func (s *server) logDenied(r *http.Request, ds datasource.Datasource, ref *query.PolicyRef, issues []ir.Issue) {
	if ref == nil || !slices.ContainsFunc(issues, func(is ir.Issue) bool { return policy.IsIssueCode(is.Code) }) {
		return
	}
	p := principal(r)
	s.Logger.WarnContext(r.Context(), "query refused by policy", "request_id", r.Header.Get("X-Request-Id"),
		"application_id", p.ApplicationID, "datasource_id", ds.ID, "policy_revision", ref.Revision,
		"issues", issueCodes(issues))
}

// loadSchema loads what the caller may see of ds; 503 without a registry.
func (s *server) loadSchema(r *http.Request, ds datasource.Datasource) (*query.SchemaContext, error) {
	if s.planner == nil {
		return nil, errNoStore()
	}
	ctx, cancel := s.metadata(r.Context())
	defer cancel()
	return s.planner.Load(ctx, principal(r), ds)
}

func (s *server) validate(w http.ResponseWriter, r *http.Request) {
	var req query.ValidateRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	resp, err := s.check(r, req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// check validates, authorizes and compiles IR for the caller.
func (s *server) check(r *http.Request, req query.ValidateRequest) (query.ValidateResponse, error) {
	var none query.ValidateResponse
	if apiErr := requireIR(req.IR); apiErr != nil {
		return none, apiErr
	}
	ds, err := s.namedDatasource(r, req.DatasourceID)
	if err != nil {
		return none, err
	}
	sc, err := s.loadSchema(r, ds)
	if err != nil {
		return none, err
	}
	plan, err := s.planner.Plan(r.Context(), sc, req.IR)
	if err != nil {
		return none, err
	}
	s.logDenied(r, ds, sc.Policy, plan.Issues)
	resp := query.ValidateResponse{Valid: plan.Valid, DatasourceID: ds.ID, Issues: plan.Issues,
		Warnings: plan.Warnings, IR: plan.IR, Query: plan.Query, Schema: &sc.Ref, Policy: sc.Policy, PlanID: plan.ID}
	if resp.Issues == nil {
		resp.Issues = []ir.Issue{}
	}
	return resp, nil
}

func requireIR(raw json.RawMessage) *apierror.Error {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") {
		return apierror.InvalidRequest("invalid request", apierror.Detail{Field: "ir", Reason: "must be a JSON object"})
	}
	return nil
}

// namedDatasource looks up the datasource a request body names.
func (s *server) namedDatasource(r *http.Request, id string) (datasource.Datasource, error) {
	if id == "" {
		return datasource.Datasource{}, apierror.InvalidRequest("invalid request", apierror.Detail{Field: "datasource_id", Reason: "required"})
	}
	if s.Datasources == nil {
		return datasource.Datasource{}, errNoStore()
	}
	return s.lookupDatasource(r, id)
}

func (s *server) requestDatasource(w http.ResponseWriter, r *http.Request, id string) (datasource.Datasource, bool) {
	ds, err := s.namedDatasource(r, id)
	if err != nil {
		s.fail(w, r, err)
		return datasource.Datasource{}, false
	}
	return ds, true
}
