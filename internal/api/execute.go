package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// auditTimeout bounds writing one audit event.
const auditTimeout = 5 * time.Second

var planIDPattern = regexp.MustCompile(`^plan_[0-9a-f]{64}$`)

func (s *server) execute(w http.ResponseWriter, r *http.Request) {
	var req query.ExecuteRequest
	if err := decode(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	extendWrite(w, s.ExecuteWriteTimeout)
	resp, err := s.run(r, req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// extendWrite gives a response more time than the server-wide write timeout,
// counted from now. Recorders in tests do not support it.
func extendWrite(w http.ResponseWriter, d time.Duration) {
	if d > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
	}
}

// run executes a query from its IR. It is the only way to the executor,
// whoever asks. What runs is only ever what Planner.Authorize compiled just
// before; nothing here trusts that the query was validated. With execution
// enabled, every attempt is audited, and one that cannot be recorded does
// not run.
func (s *server) run(r *http.Request, req query.ExecuteRequest) (query.ExecuteResponse, error) {
	var none query.ExecuteResponse
	ev, err := s.auditEvent(r, req)
	if err != nil {
		return none, err
	}
	plan, err := s.authorizeExecution(r, req)
	if plan.Policy != nil {
		ev.PolicyRevision = plan.Policy.Revision
	}
	if err != nil {
		s.auditRefused(r, ev, err)
		return none, err
	}
	ev.PlanID = plan.ID
	ev.Kind = audit.Started
	if err := s.record(r.Context(), ev); err != nil {
		s.Logger.ErrorContext(r.Context(), "query not executed: audit unavailable", "request_id", ev.RequestID, "error", telemetry.ErrText(err))
		return none, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"the execution could not be recorded, so the query was not run")
	}

	start := time.Now()
	ctx, span := telemetry.Start(r.Context(), telemetry.StageExecution)
	res, err := s.planner.Execute(ctx, plan)
	ev.Kind, ev.Outcome, ev.Duration = audit.Finished, audit.OutcomeOK, time.Since(start)
	var detail string
	if err != nil {
		ev.Outcome, detail = adapter.ExecFailed, fmt.Sprintf("unexpected %T", err)
		var ee *adapter.ExecError
		if errors.As(err, &ee) {
			ev.Outcome, detail = ee.Reason, ee.Detail
		}
	} else {
		ev.Rows, ev.Truncated = len(res.Rows), res.Truncated
	}
	span.Int("rows", int64(ev.Rows))
	span.EndAs(ev.Outcome)
	s.Logger.InfoContext(r.Context(), "query executed", "request_id", ev.RequestID, "execution_id", ev.ExecutionID,
		"application_id", ev.ApplicationID, "datasource_id", ev.DatasourceID, "plan_id", ev.PlanID,
		"policy_revision", ev.PolicyRevision, "outcome", ev.Outcome, "detail", detail,
		"rows", ev.Rows, "truncated", ev.Truncated, "duration_ms", ev.Duration.Milliseconds())
	// The query has run and its start is recorded, so the answer does not
	// depend on this. The client may be gone; the event must still be written.
	if err := s.record(context.WithoutCancel(r.Context()), ev); err != nil {
		s.Logger.ErrorContext(r.Context(), "execution outcome not recorded", "request_id", ev.RequestID, "execution_id", ev.ExecutionID, "error", telemetry.ErrText(err))
	}
	if err != nil {
		return none, executionError(ev.Outcome)
	}
	return query.ExecuteResponse{Status: query.StatusOK, DatasourceID: ev.DatasourceID, PlanID: plan.ID, IR: plan.IR, Query: plan.Query,
		ResultSet: query.ResultSet{Columns: plan.Query.Columns, Rows: res.Rows, RowCount: ev.Rows, Truncated: ev.Truncated,
			DurationMS: ev.Duration.Milliseconds()},
		Warnings: plan.Warnings, Schema: plan.Schema, Policy: plan.Policy}, nil
}

// auditEvent describes who asks for what. Only well-formed IDs are recorded,
// not whatever a client sends.
func (s *server) auditEvent(r *http.Request, req query.ExecuteRequest) (audit.Event, error) {
	p := principal(r)
	ev := audit.Event{RequestID: r.Header.Get("X-Request-Id"), Tenant: p.Tenant, ApplicationID: p.ApplicationID,
		KeyID: p.KeyID, Subject: p.Subject, Roles: p.Roles}
	if datasource.ValidID(req.DatasourceID) {
		ev.DatasourceID = req.DatasourceID
	}
	if planIDPattern.MatchString(req.PlanID) {
		ev.PlanID = req.PlanID
	}
	var err error
	if s.ExecutionEnabled {
		ev.ExecutionID, err = audit.NewExecutionID()
	}
	return ev, err
}

// authorizeExecution makes every check that needs no datasource connection.
// The plan is also returned with an error, for its policy.
func (s *server) authorizeExecution(r *http.Request, req query.ExecuteRequest) (query.Plan, error) {
	if apiErr := requireIR(req.IR); apiErr != nil {
		return query.Plan{}, apiErr
	}
	if req.PlanID != "" && !planIDPattern.MatchString(req.PlanID) {
		return query.Plan{}, apierror.InvalidRequest("invalid request", apierror.Detail{Field: "plan_id", Reason: "must be a plan_id returned by generate or validate"})
	}
	ds, err := s.namedDatasource(r, req.DatasourceID)
	if err != nil {
		return query.Plan{}, err
	}
	if s.planner == nil {
		return query.Plan{}, errNoStore()
	}
	ctx, cancel := s.metadata(r.Context())
	defer cancel()
	plan, err := s.planner.Authorize(ctx, principal(r), ds, req.IR, req.PlanID)
	if err != nil {
		s.logDenied(r, ds, plan.Policy, plan.Issues)
		return plan, err
	}
	return plan, s.executable(ds)
}

// executable checks whether this gateway executes anything on ds.
func (s *server) executable(ds datasource.Datasource) error {
	disabled := func(message string) error {
		return apierror.New(http.StatusForbidden, apierror.CodeExecutionDisabled, message)
	}
	switch {
	case !s.ExecutionEnabled:
		return disabled("query execution is disabled; this gateway runs in generation-only mode")
	case !s.kinds[ds.Kind].Execution:
		return disabled("this gateway cannot execute queries on " + string(ds.Kind) + " datasources; run the returned query yourself")
	case ds.Mode != datasource.ModeExecution:
		return disabled("this datasource is registered in generation_only mode")
	case s.Audit == nil:
		return errNoStore()
	}
	return nil
}

func (s *server) record(ctx context.Context, ev audit.Event) (err error) {
	ctx, cancel := context.WithTimeout(ctx, auditTimeout)
	defer cancel()
	ctx, span := telemetry.Start(ctx, telemetry.StageAudit)
	defer func() { span.End(err) }()
	return s.Audit.Append(ctx, ev)
}

// auditRefused records a refusal. If that fails the request is still
// refused, so the log has to do.
func (s *server) auditRefused(r *http.Request, ev audit.Event, cause error) {
	if !s.ExecutionEnabled || s.Audit == nil {
		return
	}
	ev.Kind, ev.Outcome = audit.Refused, string(apierror.CodeInternal)
	var apiErr *apierror.Error
	if errors.As(cause, &apiErr) {
		ev.Outcome = string(apiErr.Code)
	}
	if err := s.record(context.WithoutCancel(r.Context()), ev); err != nil {
		s.Logger.ErrorContext(r.Context(), "refused execution not recorded", "request_id", ev.RequestID, "outcome", ev.Outcome, "error", telemetry.ErrText(err))
	}
}

// executionError is what the caller is told. The reason and the SQLSTATE
// are in the log.
func executionError(reason string) *apierror.Error {
	switch reason {
	case adapter.ExecBusy:
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeExecutionBusy, "too many queries are running; try again later").Later(time.Second)
	case adapter.ExecTimeout:
		return apierror.New(http.StatusGatewayTimeout, apierror.CodeExecutionTimeout,
			"the query took too long and was stopped; restrict it further")
	case adapter.ExecCanceled:
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable, "the query was cancelled")
	case adapter.ExecCredential:
		return apierror.New(http.StatusBadGateway, apierror.CodeExecutionFailed,
			"the datasource's credential is not available; its operator has to provide it")
	case adapter.ExecUnsafeRole:
		return apierror.New(http.StatusBadGateway, apierror.CodeExecutionFailed,
			"the datasource's database role has more rights than execution allows; its operator has to restrict it")
	}
	return apierror.New(http.StatusBadGateway, apierror.CodeExecutionFailed, "the datasource could not run the query")
}
