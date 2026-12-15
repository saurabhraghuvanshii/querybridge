package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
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
	if err := req.Validate(s.ExecutionEnabled, principal(r).Tenant); err != nil {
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
	resp, err := s.Engine.Generate(r.Context(), principal(r), ds, req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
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
	resp, err := s.Engine.Validate(r.Context(), principal(r), ds, req.IR)
	if err != nil {
		s.fail(w, r, err)
		return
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
