package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

// AnalyzeRequest is the POST /v1/analyses body.
type AnalyzeRequest struct {
	DatasourceID string             `json:"datasource_id"`
	Question     string             `json:"question"`
	Limits       *agent.LowerLimits `json:"limits,omitempty"`
}

// analyze runs the agent. What it could never do for the caller is refused
// before a model is called; later failures are part of the answer.
func (s *server) analyze(w http.ResponseWriter, r *http.Request) {
	var req AnalyzeRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	// The agent does what these scopes allow, so it needs them too.
	for _, sc := range []auth.Scope{auth.ScopeQueryGenerate, auth.ScopeQueryExecute} {
		if err := principal(r).CheckScope(sc); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if s.Agent == nil {
		s.fail(w, r, apierror.New(http.StatusForbidden, apierror.CodeAnalysisDisabled, "analysis is disabled on this gateway"))
		return
	}
	limits, details := s.Agent.Max().Apply(req.Limits)
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" || utf8.RuneCountInString(req.Question) > query.MaxQuestionChars {
		details = append(details, apierror.Detail{Field: "question", Reason: "must be 1-2000 characters"})
	}
	if len(details) > 0 {
		s.fail(w, r, apierror.InvalidRequest("invalid analysis request", details...))
		return
	}
	ds, ok := s.requestDatasource(w, r, req.DatasourceID)
	if !ok {
		return
	}
	sc, err := s.loadSchema(r, ds)
	if err == nil {
		err = s.mayExecute(r, ds, sc)
	}
	if err == nil {
		err = sc.Queryable()
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// One slot for the whole analysis; the agent's generate takes no other.
	leave, err := s.enterGeneration(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer leave()
	extendWrite(w, s.AnalysisWriteTimeout)
	resp := s.Agent.Run(r.Context(), analyst{s, r, ds.ID}, req.Question, limits)
	resp.DatasourceID = ds.ID
	writeJSON(w, http.StatusOK, resp)
}

// analyst is the agent's Host: the request's caller, on one datasource, with
// the code that serves the /v1/queries endpoints. The context of a call only
// ends earlier than the request's.
type analyst struct {
	s  *server
	r  *http.Request
	ds string
}

func (a analyst) View(ctx context.Context) (agent.View, error) {
	r := a.r.WithContext(ctx)
	ds, err := a.s.lookupDatasource(r, a.ds)
	if err != nil {
		return agent.View{}, err
	}
	sc, err := a.s.loadSchema(r, ds)
	if err != nil {
		return agent.View{}, err
	}
	tenant := principal(r).Tenant
	entries, _, err := a.s.vocabularyEntries(ctx, tenant, ds, &sc.Effective)
	return agent.View{Scope: retrieval.Scope{Tenant: tenant, DatasourceID: ds.ID}, Schema: &sc.Effective, Entries: entries,
		TenantColumn: ds.TenantColumn, Restricted: sc.Restricted}, err
}

func (a analyst) Generate(ctx context.Context, question string, maxRows int) (query.GenerateResponse, error) {
	r := a.r.WithContext(ctx)
	ds, err := a.s.lookupDatasource(r, a.ds)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	return a.s.generateFor(r, ds, query.GenerateRequest{DatasourceID: a.ds, Question: question,
		Options: &query.GenerateOptions{MaxRows: &maxRows}}, false, query.StartStages())
}

func (a analyst) Validate(ctx context.Context, ir json.RawMessage) (query.ValidateResponse, error) {
	return a.s.check(a.r.WithContext(ctx), query.ValidateRequest{DatasourceID: a.ds, IR: ir})
}

func (a analyst) Execute(ctx context.Context, ir json.RawMessage, planID string) (query.ExecuteResponse, error) {
	return a.s.run(a.r.WithContext(ctx), query.ExecuteRequest{DatasourceID: a.ds, IR: ir, PlanID: planID})
}
