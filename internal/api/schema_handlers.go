package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// Body limits for schema routes. Snapshots of large schemas exceed the
// default 64 KiB cap.
const (
	MaxSnapshotBodyBytes  = 4 << 20
	MaxOverridesBodyBytes = 1 << 20
)

// DiscoverRequest is the POST .../schema/discover body.
type DiscoverRequest struct {
	Schemas []string `json:"schemas"`
}

// SnapshotWriteResponse answers discover and upload.
type SnapshotWriteResponse struct {
	Created  bool                `json:"created"`
	Snapshot schema.SnapshotMeta `json:"snapshot"`
	Warnings []string            `json:"warnings"`
}

// SnapshotList is the GET .../schema/snapshots response.
type SnapshotList struct {
	Items      []schema.SnapshotMeta `json:"items"`
	NextCursor *string               `json:"next_cursor"`
}

// DiffResponse is the GET .../schema/diff response.
type DiffResponse struct {
	DatasourceID string `json:"datasource_id"`
	From         int    `json:"from"`
	To           int    `json:"to"`
	FromSHA256   string `json:"from_sha256"`
	ToSHA256     string `json:"to_sha256"`
	schema.Diff
}

// EffectiveResponse is the GET .../schema response: what the caller may
// query. Policy is set when a policy decided that.
type EffectiveResponse struct {
	DatasourceID string           `json:"datasource_id"`
	Policy       *query.PolicyRef `json:"policy,omitempty"`
	schema.Effective
}

// OverridesResponse answers GET and PUT .../schema/overrides. Issues are
// computed against the latest snapshot (empty when there is none).
type OverridesResponse struct {
	schema.OverridesRecord
	Issues []schema.Problem `json:"issues"`
}

// PutOverridesRequest is the PUT .../schema/overrides body. Revision must
// equal the current revision (0 when none exist): optimistic concurrency.
type PutOverridesRequest struct {
	Revision  *int              `json:"revision"`
	Overrides *schema.Overrides `json:"overrides"`
}

func (s *server) registryAvailable(w http.ResponseWriter, r *http.Request) bool {
	if s.Datasources == nil || s.Schemas == nil {
		s.fail(w, r, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"metadata store is not configured"))
		return false
	}
	return true
}

// schemaDatasource resolves the path datasource within the tenant.
func (s *server) schemaDatasource(w http.ResponseWriter, r *http.Request) (datasource.Datasource, bool) {
	if !s.registryAvailable(w, r) {
		return datasource.Datasource{}, false
	}
	ds, err := s.lookupDatasource(r, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return datasource.Datasource{}, false
	}
	return ds, true
}

// registryError maps registry errors to API errors.
func registryError(err error, what string) error {
	switch {
	case errors.Is(err, schema.ErrNotFound):
		return apierror.NotFound(what + " not found")
	case errors.Is(err, schema.ErrRevisionConflict):
		return apierror.New(http.StatusConflict, apierror.CodeConflict,
			"overrides were changed by someone else; fetch them again and retry",
			apierror.Detail{Field: "revision", Reason: "does not match the current revision"})
	default:
		return err // logged as internal_error
	}
}

func validationError(message string, err error) error {
	var ve *schema.ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	details := make([]apierror.Detail, 0, len(ve.Problems))
	for _, p := range ve.Problems {
		details = append(details, apierror.Detail{Field: p.Path, Reason: p.Reason})
	}
	return apierror.InvalidRequest(message, details...)
}

func (s *server) updateDatasource(w http.ResponseWriter, r *http.Request) {
	var req datasource.UpdateRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	p := principal(r)
	u, apiErr := req.Validate(p.Tenant)
	if apiErr != nil {
		s.fail(w, r, apiErr)
		return
	}
	if !s.storeAvailable(w, r) {
		return
	}
	id := r.PathValue("id")
	if !datasource.ValidID(id) {
		s.fail(w, r, apierror.NotFound("datasource not found"))
		return
	}
	if u.SetTenantColumn {
		// The tenant column is as much a part of the protection as the policy.
		cur, err := s.lookupDatasource(r, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !s.allowed(w, r, cur, auth.ScopePolicyWrite, "changing the tenant_column of a datasource with an access policy") {
			return
		}
	}
	if u.IntrospectionRef != nil || u.TenantColumn != nil {
		// Whether these settings make sense depends on the kind, which
		// never changes after registration.
		cur, err := s.lookupDatasource(r, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err := u.CheckKind(cur.Kind, s.kinds); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	ds, err := s.Datasources.Update(r.Context(), p.Tenant, id, u)
	if errors.Is(err, datasource.ErrNotFound) {
		s.fail(w, r, apierror.NotFound("datasource not found"))
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.Logger.InfoContext(r.Context(), "datasource updated", "request_id", r.Header.Get("X-Request-Id"),
		"application_id", p.ApplicationID, "datasource_id", ds.ID,
		"introspection_ref_changed", u.SetIntrospectionRef, "tenant_column_changed", u.SetTenantColumn)
	writeJSON(w, http.StatusOK, ds)
}

func (s *server) writeSnapshot(w http.ResponseWriter, r *http.Request, ds datasource.Datasource, method string, doc schema.Snapshot) {
	p := principal(r)
	meta, created, err := s.Schemas.PutSnapshot(r.Context(), p.Tenant, ds.ID, method, doc,
		schema.Actor{App: p.ApplicationID, Subject: p.Subject})
	if err != nil {
		s.fail(w, r, registryError(err, "datasource"))
		return
	}
	s.Logger.InfoContext(r.Context(), "schema snapshot stored", "request_id", r.Header.Get("X-Request-Id"),
		"application_id", p.ApplicationID, "datasource_id", ds.ID, "method", method,
		"version", meta.Version, "created", created, "resources", meta.ResourceCount)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		w.Header().Set("Location", "/v1/datasources/"+ds.ID+"/schema/snapshots/"+strconv.Itoa(meta.Version))
	}
	writeJSON(w, status, SnapshotWriteResponse{Created: created, Snapshot: meta, Warnings: doc.Warnings})
}

func (s *server) uploadSnapshot(w http.ResponseWriter, r *http.Request) {
	var doc schema.Snapshot
	if err := decodeLimit(w, r, &doc, MaxSnapshotBodyBytes); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := schema.Normalize(&doc); err != nil {
		s.fail(w, r, validationError("invalid schema snapshot", err))
		return
	}
	ds, ok := s.schemaDatasource(w, r)
	if !ok {
		return
	}
	s.writeSnapshot(w, r, ds, schema.MethodUpload, doc)
}

func (s *server) discoverSchema(w http.ResponseWriter, r *http.Request) {
	var req DiscoverRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	opts := introspect.Options{Schemas: req.Schemas}
	if err := introspect.ValidateOptions(&opts); err != nil {
		s.fail(w, r, apierror.InvalidRequest("invalid discover request", apierror.Detail{Field: "schemas",
			Reason: "1-64 schema names; system schemas (pg_*, information_schema) are not allowed"}))
		return
	}
	ds, ok := s.schemaDatasource(w, r)
	if !ok {
		return
	}
	disc, ok := s.Adapters.Get(string(ds.Kind)).(adapter.SchemaDiscoverer)
	if !ok {
		s.fail(w, r, apierror.New(http.StatusConflict, apierror.CodeIntrospectionNotConfigured,
			"this gateway cannot introspect "+string(ds.Kind)+" datasources; upload a schema snapshot instead"))
		return
	}
	if ds.IntrospectionCredentialRef == nil {
		s.fail(w, r, apierror.New(http.StatusConflict, apierror.CodeIntrospectionNotConfigured,
			"this datasource has no introspection_credential_ref; set one, or introspect with the CLI and upload the snapshot"))
		return
	}
	p := principal(r)
	start := time.Now()
	doc, err := disc.Discover(r.Context(), p.Tenant, *ds.IntrospectionCredentialRef, opts.Schemas)
	if err != nil {
		s.Logger.WarnContext(r.Context(), "schema discovery failed", "request_id", r.Header.Get("X-Request-Id"),
			"datasource_id", ds.ID, "error", telemetry.ErrText(err), "duration_ms", time.Since(start).Milliseconds())
		s.fail(w, r, discoveryError(err))
		return
	}
	s.writeSnapshot(w, r, ds, schema.MethodIntrospection, doc)
}

// discoveryError maps discovery failures to API errors without exposing
// connection details.
func discoveryError(err error) *apierror.Error {
	switch {
	case errors.Is(err, introspect.ErrNothingVisible):
		return apierror.InvalidRequest("the introspection role cannot read any table or view in the requested schemas",
			apierror.Detail{Field: "schemas", Reason: "no readable tables or views"})
	case errors.Is(err, introspect.ErrBusy):
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"too many introspections in progress; retry later")
	case errors.Is(err, credentials.ErrInvalidRef), errors.Is(err, credentials.ErrUnsupported),
		errors.Is(err, credentials.ErrUnavailable):
		return apierror.New(http.StatusBadGateway, apierror.CodeIntrospectionFailed,
			"the introspection credential reference could not be resolved on this gateway")
	case errors.Is(err, context.DeadlineExceeded):
		return apierror.New(http.StatusBadGateway, apierror.CodeIntrospectionFailed,
			"introspection timed out")
	default:
		return apierror.New(http.StatusBadGateway, apierror.CodeIntrospectionFailed,
			"introspection of the datasource failed")
	}
}

func (s *server) listSnapshots(w http.ResponseWriter, r *http.Request) {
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
	before := 0
	if raw := q.Get("cursor"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			s.fail(w, r, apierror.InvalidRequest("invalid cursor", apierror.Detail{Field: "cursor", Reason: "must be a cursor returned by a previous page"}))
			return
		}
		before = n
	}
	ds, ok := s.schemaDatasource(w, r)
	if !ok {
		return
	}
	items, next, err := s.Schemas.ListSnapshots(r.Context(), principal(r).Tenant, ds.ID, limit, before)
	if err != nil {
		s.fail(w, r, registryError(err, "datasource"))
		return
	}
	resp := SnapshotList{Items: items}
	if resp.Items == nil {
		resp.Items = []schema.SnapshotMeta{}
	}
	if next > 0 {
		c := strconv.Itoa(next)
		resp.NextCursor = &c
	}
	writeJSON(w, http.StatusOK, resp)
}

// parseVersion parses a positive snapshot version.
func parseVersion(raw string) (int, bool) {
	n, err := strconv.Atoi(raw)
	return n, err == nil && n >= 1 && strconv.Itoa(n) == raw
}

func (s *server) getSnapshot(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.schemaDatasource(w, r)
	if !ok || !s.mayReadAll(w, r, ds) {
		return
	}
	v, ok := parseVersion(r.PathValue("version"))
	if !ok {
		s.fail(w, r, apierror.NotFound("schema snapshot not found"))
		return
	}
	rec, err := s.Schemas.GetSnapshot(r.Context(), principal(r).Tenant, ds.ID, v)
	if err != nil {
		s.fail(w, r, registryError(err, "schema snapshot"))
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *server) diffSnapshots(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k := range q {
		if k != "from" && k != "to" {
			s.fail(w, r, apierror.InvalidRequest("unknown query parameter", apierror.Detail{Field: k, Reason: "unknown parameter"}))
			return
		}
	}
	from, ok := parseVersion(q.Get("from"))
	if !ok {
		s.fail(w, r, apierror.InvalidRequest("invalid diff request", apierror.Detail{Field: "from", Reason: "required positive integer version"}))
		return
	}
	to := 0 // latest
	if raw := q.Get("to"); raw != "" {
		if to, ok = parseVersion(raw); !ok {
			s.fail(w, r, apierror.InvalidRequest("invalid diff request", apierror.Detail{Field: "to", Reason: "positive integer version"}))
			return
		}
	}
	ds, ok := s.schemaDatasource(w, r)
	if !ok || !s.mayReadAll(w, r, ds) {
		return
	}
	tenant := principal(r).Tenant
	a, err := s.Schemas.GetSnapshot(r.Context(), tenant, ds.ID, from)
	if err != nil {
		s.fail(w, r, registryError(err, "schema snapshot"))
		return
	}
	b, err := s.Schemas.GetSnapshot(r.Context(), tenant, ds.ID, to)
	if err != nil {
		s.fail(w, r, registryError(err, "schema snapshot"))
		return
	}
	writeJSON(w, http.StatusOK, DiffResponse{DatasourceID: ds.ID, From: a.Version, To: b.Version,
		FromSHA256: a.ContentSHA256, ToSHA256: b.ContentSHA256, Diff: schema.Compare(a.Document, b.Document)})
}

// getEffectiveSchema returns the caller's own view of the schema.
func (s *server) getEffectiveSchema(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.schemaDatasource(w, r)
	if !ok {
		return
	}
	sc, err := s.planner.Load(r.Context(), principal(r), ds)
	var ae *apierror.Error
	if errors.As(err, &ae) && ae.Code == apierror.CodeSchemaNotRegistered {
		err = apierror.NotFound("schema snapshot not found")
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, EffectiveResponse{DatasourceID: ds.ID, Policy: sc.Policy, Effective: sc.Effective})
}

func (s *server) overridesResponse(r *http.Request, ds datasource.Datasource, rec schema.OverridesRecord) (OverridesResponse, error) {
	resp := OverridesResponse{OverridesRecord: rec, Issues: []schema.Problem{}}
	snap, err := s.Schemas.GetSnapshot(r.Context(), principal(r).Tenant, ds.ID, 0)
	if errors.Is(err, schema.ErrNotFound) {
		return resp, nil
	}
	if err != nil {
		return resp, err
	}
	resp.Issues = schema.Merge(snap.Document, rec.Overrides, snap.Version, rec.Revision).Issues
	return resp, nil
}

func (s *server) getOverrides(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.schemaDatasource(w, r)
	if !ok || !s.mayReadAll(w, r, ds) {
		return
	}
	rec, err := s.Schemas.GetOverrides(r.Context(), principal(r).Tenant, ds.ID)
	if err != nil {
		s.fail(w, r, registryError(err, "datasource"))
		return
	}
	resp, err := s.overridesResponse(r, ds, rec)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) putOverrides(w http.ResponseWriter, r *http.Request) {
	var req PutOverridesRequest
	if err := decodeLimit(w, r, &req, MaxOverridesBodyBytes); err != nil {
		s.fail(w, r, err)
		return
	}
	var details []apierror.Detail
	if req.Revision == nil || *req.Revision < 0 {
		details = append(details, apierror.Detail{Field: "revision", Reason: "required; the current revision (0 when none exist)"})
	}
	if req.Overrides == nil {
		details = append(details, apierror.Detail{Field: "overrides", Reason: "required object"})
	}
	if len(details) > 0 {
		s.fail(w, r, apierror.InvalidRequest("invalid overrides request", details...))
		return
	}
	if err := schema.ValidateOverrides(req.Overrides); err != nil {
		s.fail(w, r, validationError("invalid overrides", err))
		return
	}
	ds, ok := s.schemaDatasource(w, r)
	if !ok {
		return
	}
	p := principal(r)
	rec, err := s.Schemas.PutOverrides(r.Context(), p.Tenant, ds.ID, *req.Revision, *req.Overrides,
		schema.Actor{App: p.ApplicationID, Subject: p.Subject})
	if err != nil {
		s.fail(w, r, registryError(err, "datasource"))
		return
	}
	s.Logger.InfoContext(r.Context(), "schema overrides stored", "request_id", r.Header.Get("X-Request-Id"),
		"application_id", p.ApplicationID, "datasource_id", ds.ID, "revision", rec.Revision)
	resp, err := s.overridesResponse(r, ds, rec)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
