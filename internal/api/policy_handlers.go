package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// MaxPolicyBodyBytes caps PUT .../policy.
const MaxPolicyBodyBytes = 1 << 20

// PolicyResponse answers GET and PUT .../policy. Issues lists what does not
// fit the latest schema snapshot (nothing without one).
type PolicyResponse struct {
	policy.Record
	Issues []schema.Problem `json:"issues"`
}

// PutPolicyRequest is the PUT .../policy body. Revision must equal the
// current revision (0 when there is no policy): optimistic concurrency.
type PutPolicyRequest struct {
	Revision *int            `json:"revision"`
	Policy   json.RawMessage `json:"policy"`
}

func (s *server) policyDatasource(w http.ResponseWriter, r *http.Request) (datasource.Datasource, bool) {
	if s.Policies == nil {
		s.fail(w, r, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable, "metadata store is not configured"))
		return datasource.Datasource{}, false
	}
	return s.schemaDatasource(w, r)
}

func policyError(err error) error {
	switch {
	case errors.Is(err, policy.ErrNotFound):
		return apierror.NotFound("datasource not found")
	case errors.Is(err, policy.ErrRevisionConflict):
		return apierror.New(http.StatusConflict, apierror.CodeConflict,
			"the policy was changed by someone else; fetch it again and retry",
			apierror.Detail{Field: "revision", Reason: "does not match the current revision"})
	}
	return err
}

// writePolicy responds with rec and what in it does not fit the schema.
func (s *server) writePolicy(w http.ResponseWriter, r *http.Request, ds datasource.Datasource, rec policy.Record) {
	resp := PolicyResponse{Record: rec, Issues: []schema.Problem{}}
	if rec.Policy != nil {
		snap, err := s.Schemas.GetSnapshot(r.Context(), principal(r).Tenant, ds.ID, 0)
		switch {
		case err == nil:
			raw := schema.Merge(snap.Document, schema.Overrides{}, snap.Version, 0)
			resp.Issues = policy.Check(*rec.Policy, &raw, ds.TenantColumn)
		case !errors.Is(err, schema.ErrNotFound):
			s.fail(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) getPolicy(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.policyDatasource(w, r)
	if !ok {
		return
	}
	rec, err := s.Policies.Get(r.Context(), principal(r).Tenant, ds.ID)
	if err != nil {
		s.fail(w, r, policyError(err))
		return
	}
	s.writePolicy(w, r, ds, rec)
}

func (s *server) putPolicy(w http.ResponseWriter, r *http.Request) {
	var req PutPolicyRequest
	if err := decodeLimit(w, r, &req, MaxPolicyBodyBytes); err != nil {
		s.fail(w, r, err)
		return
	}
	var details []apierror.Detail
	if req.Revision == nil || *req.Revision < 0 {
		details = append(details, apierror.Detail{Field: "revision", Reason: "required; the current revision (0 when there is no policy)"})
	}
	if len(req.Policy) == 0 || req.Policy[0] != '{' {
		details = append(details, apierror.Detail{Field: "policy", Reason: "required object"})
	}
	if len(details) > 0 {
		s.fail(w, r, apierror.InvalidRequest("invalid policy request", details...))
		return
	}
	doc, err := policy.Decode(req.Policy)
	if err != nil {
		s.fail(w, r, validationError("invalid policy", err))
		return
	}
	ds, ok := s.policyDatasource(w, r)
	if !ok {
		return
	}
	p := principal(r)
	rec, err := s.Policies.Put(r.Context(), p.Tenant, ds.ID, *req.Revision, doc,
		schema.Actor{App: p.ApplicationID, Subject: p.Subject})
	if err != nil {
		s.fail(w, r, policyError(err))
		return
	}
	s.Logger.InfoContext(r.Context(), "policy stored", "request_id", r.Header.Get("X-Request-Id"),
		"application_id", p.ApplicationID, "datasource_id", ds.ID, "revision", rec.Revision, "sha256", rec.SHA256,
		"rules", len(doc.Rules))
	s.writePolicy(w, r, ds, rec)
}

// allowed requires scope of the caller when access to ds is, or has to be,
// governed by a policy.
func (s *server) allowed(w http.ResponseWriter, r *http.Request, ds datasource.Datasource, scope auth.Scope, what string) bool {
	p := principal(r)
	if p.HasScope(scope) {
		return true
	}
	governed := s.RequirePolicy
	if !governed && s.Policies != nil {
		rec, err := s.Policies.Get(r.Context(), p.Tenant, ds.ID)
		if err != nil {
			s.fail(w, r, policyError(err))
			return false
		}
		governed = rec.Revision > 0
	}
	if governed {
		s.fail(w, r, apierror.New(http.StatusForbidden, apierror.CodeInsufficientScope,
			what+" requires the "+string(scope)+" scope"))
	}
	return !governed
}

// mayReadAll guards endpoints that return metadata without applying the
// policy. Without this, everything the policy hides from generate, validate
// and GET .../schema could be read next to them.
func (s *server) mayReadAll(w http.ResponseWriter, r *http.Request, ds datasource.Datasource) bool {
	return s.allowed(w, r, ds, auth.ScopePolicyRead, "reading unrestricted metadata of a datasource with an access policy")
}
