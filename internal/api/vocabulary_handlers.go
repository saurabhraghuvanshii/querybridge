package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// MaxVocabularyBodyBytes caps PUT .../vocabulary.
const MaxVocabularyBodyBytes = 4 << 20

// refreshWriteSlack is added to the refresh timeout for the response.
const refreshWriteSlack = 10 * time.Second

// VocabularyResponse answers GET and PUT .../vocabulary. Issues lists
// terms the current effective schema does not support; they are not used.
type VocabularyResponse struct {
	vocab.Record
	Issues []schema.Problem `json:"issues"`
}

// PutVocabularyRequest is the PUT .../vocabulary body. Revision must equal
// the current revision (0 when none exist): optimistic concurrency.
type PutVocabularyRequest struct {
	Revision *int          `json:"revision"`
	Terms    *[]vocab.Term `json:"terms"`
}

func (s *server) vocabularyDatasource(w http.ResponseWriter, r *http.Request) (datasource.Datasource, bool) {
	if s.Vocabulary == nil {
		s.fail(w, r, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable, "metadata store is not configured"))
		return datasource.Datasource{}, false
	}
	return s.schemaDatasource(w, r)
}

func vocabularyError(err error) error {
	switch {
	case errors.Is(err, vocab.ErrNotFound):
		return apierror.NotFound("datasource not found")
	case errors.Is(err, vocab.ErrRevisionConflict):
		return apierror.New(http.StatusConflict, apierror.CodeConflict,
			"the vocabulary was changed by someone else; fetch it again and retry",
			apierror.Detail{Field: "revision", Reason: "does not match the current revision"})
	}
	return err
}

// writeVocabulary responds with rec and its issues (none without a schema).
func (s *server) writeVocabulary(w http.ResponseWriter, r *http.Request, ds datasource.Datasource, rec vocab.Record) {
	resp := VocabularyResponse{Record: rec, Issues: []schema.Problem{}}
	eff, _, err := s.planner.LoadUnrestricted(r.Context(), principal(r).Tenant, ds)
	var ae *apierror.Error
	switch {
	case err == nil:
		_, resp.Issues = vocab.Resolve(&eff, rec.Terms, ds.TenantColumn)
	case errors.As(err, &ae) && ae.Code == apierror.CodeSchemaNotRegistered:
	default:
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) getVocabulary(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.vocabularyDatasource(w, r)
	if !ok || !s.mayReadAll(w, r, ds) {
		return
	}
	rec, err := s.Vocabulary.Get(r.Context(), principal(r).Tenant, ds.ID)
	if err != nil {
		s.fail(w, r, vocabularyError(err))
		return
	}
	s.writeVocabulary(w, r, ds, rec)
}

func (s *server) putVocabulary(w http.ResponseWriter, r *http.Request) {
	var req PutVocabularyRequest
	if err := decodeLimit(w, r, &req, MaxVocabularyBodyBytes); err != nil {
		s.fail(w, r, err)
		return
	}
	var details []apierror.Detail
	if req.Revision == nil || *req.Revision < 0 {
		details = append(details, apierror.Detail{Field: "revision", Reason: "required; the current revision (0 when none exist)"})
	}
	if req.Terms == nil {
		details = append(details, apierror.Detail{Field: "terms", Reason: "required array"})
	}
	if len(details) > 0 {
		s.fail(w, r, apierror.InvalidRequest("invalid vocabulary request", details...))
		return
	}
	terms, err := vocab.Normalize(*req.Terms)
	if err != nil {
		s.fail(w, r, validationError("invalid vocabulary", err))
		return
	}
	ds, ok := s.vocabularyDatasource(w, r)
	if !ok {
		return
	}
	p := principal(r)
	rec, err := s.Vocabulary.Put(r.Context(), p.Tenant, ds.ID, *req.Revision, terms,
		schema.Actor{App: p.ApplicationID, Subject: p.Subject})
	if err != nil {
		s.fail(w, r, vocabularyError(err))
		return
	}
	s.Logger.InfoContext(r.Context(), "vocabulary stored", "request_id", r.Header.Get("X-Request-Id"),
		"application_id", p.ApplicationID, "datasource_id", ds.ID, "revision", rec.Revision, "terms", len(rec.Terms))
	s.writeVocabulary(w, r, ds, rec)
}

// vocabularyEntries resolves ds's vocabulary against eff, leaving
// out values of columns that eff does not have.
func (s *server) vocabularyEntries(ctx context.Context, tenant string, ds datasource.Datasource, eff *schema.Effective) ([]vocab.Entry, int, error) {
	var rec vocab.Record
	if s.Vocabulary != nil {
		ctx, cancel := s.metadata(ctx)
		defer cancel()
		ctx, span := telemetry.Start(ctx, telemetry.StageVocabulary)
		var err error
		rec, err = s.Vocabulary.Get(ctx, tenant, ds.ID)
		span.End(err)
		if err != nil {
			return nil, 0, vocabularyError(err)
		}
	}
	entries, _ := vocab.Resolve(eff, rec.Terms, ds.TenantColumn)
	return entries, rec.Revision, nil
}

// indexSource loads everything the search index of a datasource is built
// from, starting with the datasource itself (its tenant column matters).
func (s *server) indexSource(ctx context.Context, tenant, id string) (retrieval.Source, error) {
	ds, err := s.Datasources.Get(ctx, tenant, id)
	if errors.Is(err, datasource.ErrNotFound) {
		return retrieval.Source{}, apierror.NotFound("datasource not found")
	}
	if err != nil {
		return retrieval.Source{}, err
	}
	eff, ref, err := s.planner.LoadUnrestricted(ctx, tenant, ds)
	if err != nil {
		return retrieval.Source{}, err
	}
	entries, revision, err := s.vocabularyEntries(ctx, tenant, ds, &eff)
	if err != nil {
		return retrieval.Source{}, err
	}
	return retrieval.Source{Schema: &eff, Entries: entries, Ref: retrieval.SourceRef{SnapshotVersion: ref.SnapshotVersion,
		OverridesRevision: ref.OverridesRevision, VocabularyRevision: revision, TenantColumn: ds.TenantColumn}}, nil
}

// SearchIndexResponse answers GET .../search-index.
type SearchIndexResponse struct {
	DatasourceID string `json:"datasource_id"`
	retrieval.Status
}

// RefreshSearchIndexResponse answers POST .../search-index/refresh.
type RefreshSearchIndexResponse struct {
	DatasourceID string `json:"datasource_id"`
	retrieval.RefreshResult
}

func (s *server) indexDatasource(w http.ResponseWriter, r *http.Request) (datasource.Datasource, bool) {
	ds, ok := s.vocabularyDatasource(w, r)
	if !ok {
		return ds, false
	}
	if s.Indexer == nil {
		s.fail(w, r, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"no embedding provider is configured on this gateway; retrieval matches words only and needs no index"))
		return ds, false
	}
	return ds, true
}

func (s *server) getSearchIndex(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.indexDatasource(w, r)
	if !ok {
		return
	}
	tenant := principal(r).Tenant
	src, err := s.indexSource(r.Context(), tenant, ds.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := s.Indexer.Status(r.Context(), retrieval.Scope{Tenant: tenant, DatasourceID: ds.ID}, src)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, SearchIndexResponse{DatasourceID: ds.ID, Status: st})
}

func (s *server) refreshSearchIndex(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.indexDatasource(w, r)
	if !ok {
		return
	}
	// Embedding a large schema can outlast the server-wide write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.Indexer.Timeout + refreshWriteSlack))
	tenant := principal(r).Tenant
	res, err := s.Indexer.Refresh(r.Context(), retrieval.Scope{Tenant: tenant, DatasourceID: ds.ID},
		func(ctx context.Context) (retrieval.Source, error) { return s.indexSource(ctx, tenant, ds.ID) })
	if err != nil {
		s.Logger.WarnContext(r.Context(), "search index refresh failed", "request_id", r.Header.Get("X-Request-Id"),
			"datasource_id", ds.ID, "error", telemetry.ErrText(err))
		s.fail(w, r, refreshError(err))
		return
	}
	writeJSON(w, http.StatusOK, RefreshSearchIndexResponse{DatasourceID: ds.ID, RefreshResult: res})
}

func refreshError(err error) error {
	var ae *apierror.Error
	var le *llm.Error
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.Is(err, retrieval.ErrNotFound):
		return apierror.NotFound("datasource not found")
	case errors.Is(err, retrieval.ErrSourceChanged):
		return apierror.New(http.StatusConflict, apierror.CodeConflict, "the schema or vocabulary kept changing during the refresh; retry")
	case errors.Is(err, retrieval.ErrTooLarge):
		return apierror.New(http.StatusConflict, apierror.CodeConflict,
			"the schema and vocabulary are too large to index; hide unused resources or columns with overrides")
	case errors.Is(err, retrieval.ErrBusy):
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable, "too many index refreshes in progress; retry later")
	case errors.Is(err, context.DeadlineExceeded):
		return apierror.New(http.StatusBadGateway, apierror.CodeEmbeddingFailed,
			"the refresh ran out of time; finished work is kept, so refresh again to continue")
	case errors.As(err, &le) && le.Kind == llm.KindCircuitOpen:
		return apierror.New(http.StatusBadGateway, apierror.CodeEmbeddingFailed,
			"the embedding provider has failed repeatedly and is not called for a while; finished work is kept").Later(le.RetryAfter)
	case errors.As(err, &le) && le.Kind == llm.KindMisconfigured:
		return apierror.New(http.StatusBadGateway, apierror.CodeEmbeddingFailed,
			"the embedding provider rejected the request or returned unusable vectors; the gateway's embedding configuration needs attention")
	case errors.As(err, &le):
		return apierror.New(http.StatusBadGateway, apierror.CodeEmbeddingFailed,
			"the embedding provider is unavailable; finished work is kept, so refresh again to continue")
	}
	return err
}
