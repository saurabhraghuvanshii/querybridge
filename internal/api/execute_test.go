package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
)

const shopRef = "env:QB_DSN_ALPHA_OUTFITTERS__SHOP"

// fakeExecutor records what it was asked to run.
type fakeExecutor struct {
	calls []adapter.Execution
	res   *adapter.Result
	err   error
	// before runs first, to look at the state while a query runs.
	before func()
}

func (f *fakeExecutor) Execute(_ context.Context, e adapter.Execution) (*adapter.Result, error) {
	if f.before != nil {
		f.before()
	}
	f.calls = append(f.calls, e)
	return f.res, f.err
}

func executionShop(h *harness, name string) string {
	return h.registerShop(alpha, map[string]any{"name": name, "kind": "postgresql", "mode": "execution",
		"credential_ref": shopRef, "tenant_column": "tenant_id"})
}

func TestExecute(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`[7,"pending"]`), json.RawMessage(`["9007199254740993",null]`)}, Truncated: true}}
	h := newHarness(t, harnessOpts{executor: x})
	if m := h.do(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha}).json(t); m["execution_enabled"] != true {
		t.Errorf("whoami: %v", m)
	}
	for _, it := range h.do(call{method: "GET", path: "/v1/adapters", key: h.keys.full, tenant: alpha}).json(t)["items"].([]any) {
		if m := it.(map[string]any); m["execution"] != (m["kind"] == "postgresql") {
			t.Errorf("adapters: %v execution %v", m["kind"], m["execution"])
		}
	}
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	validated := h.query("validate", ds, "support", statusIR, nil).json(t)

	x.before = func() {
		if ev := h.trail.Take(); len(ev) != 1 || ev[0].Kind != audit.Started || ev[0].Outcome != "" {
			t.Errorf("not recorded before the query ran: %+v", ev)
		}
	}
	res := h.query("execute", ds, "support", statusIR, map[string]any{"plan_id": validated["plan_id"]})
	if res.status != 200 {
		t.Fatalf("%d %s", res.status, res.body)
	}
	m := res.json(t)
	rows, _ := json.Marshal(m["rows"])
	if m["status"] != "ok" || m["plan_id"] != validated["plan_id"] || string(rows) != `[[7,"pending"],["9007199254740993",null]]` ||
		m["row_count"] != 2.0 || m["truncated"] != true || len(m["columns"].([]any)) != 2 {
		t.Fatalf("%s", res.body)
	}
	for _, k := range []string{"ir", "query", "schema", "policy"} {
		got, _ := json.Marshal(m[k])
		want, _ := json.Marshal(validated[k])
		if !bytes.Equal(got, want) {
			t.Errorf("%s: %s, validate gave %s", k, got, want)
		}
	}

	// What ran is what the gateway compiled, for the caller's tenant.
	if len(x.calls) != 1 {
		t.Fatalf("%d executions", len(x.calls))
	}
	e := x.calls[0]
	if e.Tenant != alpha || e.Subject != "9001" || e.CredentialRef != shopRef || !slices.Equal(e.Schemas, []string{"shop"}) ||
		e.Text != validated["query"].(map[string]any)["text"] || e.Params[0].Value != alpha || len(e.Columns) != 2 {
		t.Errorf("%+v", e)
	}
	ev := h.trail.Take()
	if len(ev) != 1 || ev[0].Kind != audit.Finished || ev[0].Outcome != "ok" || ev[0].Rows != 2 || !ev[0].Truncated ||
		ev[0].Tenant != alpha || ev[0].Subject != "9001" || ev[0].DatasourceID != ds || ev[0].PlanID != validated["plan_id"] ||
		ev[0].PolicyRevision != 1 || ev[0].ApplicationID != "host_app" || !slices.Equal(ev[0].Roles, []string{"support"}) {
		t.Errorf("finished: %+v", ev)
	}
}

// TestExecuteRefusals: nothing below may reach the database, and each
// attempt leaves one entry.
func TestExecuteRefusals(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{}}}
	h := newHarness(t, harnessOpts{executor: x})
	ds, open := executionShop(h, "shop"), executionShop(h, "no-policy")
	readOnly := h.createShop(alpha, "generation", "tenant_id")
	mongo := h.registerShop(alpha, map[string]any{"name": "mongo", "kind": "mongodb", "tenant_column": "tenant_id"})
	for _, id := range []string{ds, readOnly, mongo} {
		h.putPolicy(id, 0, supportPolicy)
	}
	planID, _ := h.query("validate", ds, "support", statusIR, nil).json(t)["plan_id"].(string)
	for _, tc := range []struct {
		name, ds, roles, ir string
		extra               map[string]any
		status              int
		code                apierror.Code
		recordedDS          string
	}{
		{"no policy", open, "support", statusIR, nil, 403, apierror.CodePolicyRequired, open},
		{"not granted", ds, "support", amountIR, nil, 422, apierror.CodeInvalidQuery, ds},
		{"plan of other roles", ds, "support,finance", statusIR, map[string]any{"plan_id": planID}, 409, apierror.CodePlanChanged, ds},
		{"generation-only datasource", readOnly, "support", statusIR, nil, 403, apierror.CodeExecutionDisabled, readOnly},
		{"other kind", mongo, "support", statusIR, nil, 403, apierror.CodeExecutionDisabled, mongo},
		{"unknown datasource", "ds_ffffffffffffffffffffffffffffffff", "support", statusIR, nil, 404, apierror.CodeNotFound, "ds_ffffffffffffffffffffffffffffffff"},
		{"malformed datasource", "secret text", "support", statusIR, nil, 404, apierror.CodeNotFound, ""},
		{"malformed plan ID", ds, "support", statusIR, map[string]any{"plan_id": "x"}, 400, apierror.CodeInvalidRequest, ds},
	} {
		h.trail.Take()
		res := h.query("execute", tc.ds, tc.roles, tc.ir, tc.extra)
		if res.status != tc.status || res.errorCode(t) != string(tc.code) {
			t.Errorf("%s: %d %s", tc.name, res.status, res.body)
		}
		ev := h.trail.Take()
		if len(ev) != 1 || ev[0].Kind != audit.Refused || ev[0].Outcome != string(tc.code) || ev[0].DatasourceID != tc.recordedDS {
			t.Errorf("%s: recorded %+v", tc.name, ev)
		}
	}
	// The caller is told what does not execute.
	if res := h.query("execute", mongo, "support", statusIR, nil); !strings.Contains(string(res.body), "mongodb datasources") {
		t.Errorf("other kind: %s", res.body)
	}
	// SQL from a client has no way in.
	res := h.query("execute", ds, "support", statusIR, map[string]any{"query": map[string]any{"text": "DELETE FROM shop.orders"}})
	if res.status != 400 || res.errorCode(t) != string(apierror.CodeInvalidRequest) {
		t.Errorf("client SQL: %d %s", res.status, res.body)
	}
	if len(x.calls) != 0 {
		t.Errorf("executed: %+v", x.calls)
	}

	// A refusal stands even when it cannot be recorded.
	h.trail.Fail(errors.New("down"))
	if res := h.query("execute", ds, "support", amountIR, nil); res.status != 422 {
		t.Errorf("refusal without audit: %d", res.status)
	}
}

func TestExecuteNeedsAudit(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{}}}
	h := newHarness(t, harnessOpts{executor: x})
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	h.trail.Fail(errors.New("metadata store down"))
	res := h.query("execute", ds, "support", statusIR, nil)
	if res.status != 503 || res.errorCode(t) != string(apierror.CodeServiceUnavailable) || len(x.calls) != 0 {
		t.Fatalf("ran without an audit entry: %d %s, %d calls", res.status, res.body, len(x.calls))
	}
	h.trail.Fail(nil)
	// The start is recorded, only the outcome is not: the rows are returned.
	x.before = func() { h.trail.Fail(errors.New("down now")) }
	if res := h.query("execute", ds, "support", statusIR, nil); res.status != 200 || len(x.calls) != 1 {
		t.Fatalf("%d %s", res.status, res.body)
	}
}

func TestExecuteErrors(t *testing.T) {
	x := &fakeExecutor{}
	var log bytes.Buffer
	h := newHarness(t, harnessOpts{executor: x, logger: slog.New(slog.NewJSONHandler(&log, nil))})
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	for _, tc := range []struct {
		err     error
		status  int
		code    apierror.Code
		outcome string
	}{
		{&adapter.ExecError{Reason: adapter.ExecBusy}, 503, apierror.CodeExecutionBusy, "busy"},
		{&adapter.ExecError{Reason: adapter.ExecTimeout, Detail: "SQLSTATE 57014"}, 504, apierror.CodeExecutionTimeout, "timeout"},
		{&adapter.ExecError{Reason: adapter.ExecCanceled}, 503, apierror.CodeServiceUnavailable, "canceled"},
		{&adapter.ExecError{Reason: adapter.ExecCredential}, 502, apierror.CodeExecutionFailed, "credential"},
		{&adapter.ExecError{Reason: adapter.ExecUnsafeRole}, 502, apierror.CodeExecutionFailed, "unsafe_role"},
		{&adapter.ExecError{Reason: adapter.ExecFailed, Detail: "SQLSTATE 22P02"}, 502, apierror.CodeExecutionFailed, "failed"},
		{errors.New(`invalid input: "private-value"`), 502, apierror.CodeExecutionFailed, "failed"},
	} {
		x.err = tc.err
		h.trail.Take()
		log.Reset()
		res := h.query("execute", ds, "support", statusIR, nil)
		ev := h.trail.Take()
		if res.status != tc.status || res.errorCode(t) != string(tc.code) || len(ev) != 2 || ev[1].Kind != audit.Finished || ev[1].Outcome != tc.outcome {
			t.Errorf("%v: %d %s, recorded %+v", tc.err, res.status, res.body, ev)
		}
		for _, private := range []string{"SQLSTATE", "private-value"} {
			if strings.Contains(string(res.body), private) {
				t.Errorf("%v: response shows %q: %s", tc.err, private, res.body)
			}
		}
		if out := log.String(); !strings.Contains(out, `"outcome":"`+tc.outcome+`"`) || strings.Contains(out, "private-value") || strings.Contains(out, "9001") {
			t.Errorf("%v: log %s", tc.err, out)
		}
	}
}

// TestExecutionModeRegistration: with execution enabled the credential must
// belong to the tenant, and the kind must have an executor.
func TestExecutionModeRegistration(t *testing.T) {
	h := newHarness(t, harnessOpts{executor: &fakeExecutor{}})
	post := func(body map[string]any) result {
		body["name"], body["mode"] = "exec-db", "execution"
		return h.do(call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: alpha, body: body})
	}
	for name, tc := range map[string]struct {
		body  map[string]any
		field string
	}{
		"no credential":    {map[string]any{"kind": "postgresql"}, "credential_ref"},
		"other tenant's":   {map[string]any{"kind": "postgresql", "credential_ref": "file:beta_books/shop"}, "credential_ref"},
		"gateway's own":    {map[string]any{"kind": "postgresql", "credential_ref": "env:QB_METADATA_DATABASE_URL"}, "credential_ref"},
		"no executor":      {map[string]any{"kind": "mongodb", "credential_ref": shopRef}, "mode"},
		"unsupported kind": {map[string]any{"kind": "oracle", "credential_ref": shopRef}, "kind"},
	} {
		if res := post(tc.body); res.status != 400 || !strings.Contains(string(res.body), `"field":"`+tc.field+`"`) {
			t.Errorf("%s: %d %s", name, res.status, res.body)
		}
	}
	if res := post(map[string]any{"kind": "postgresql", "credential_ref": shopRef}); res.status != 201 || res.json(t)["mode"] != "execution" {
		t.Errorf("%d %s", res.status, res.body)
	}
}

// TestExecutionWithoutAuditLog: a gateway that was wired without an audit
// log does not execute.
func TestExecutionWithoutAuditLog(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{}}
	h := newHarness(t, harnessOpts{executor: x, edit: func(d *api.Deps) { d.Audit = nil }})
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	if res := h.query("execute", ds, "support", statusIR, nil); res.status != 503 || len(x.calls) != 0 {
		t.Fatalf("%d %s", res.status, res.body)
	}
}

// TestExecutionDisabled: the switch alone decides, whatever else is there,
// and a gateway that never executes does not audit.
func TestExecutionDisabled(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{}}
	h := newHarness(t, harnessOpts{executor: x, edit: func(d *api.Deps) { d.ExecutionEnabled = false }})
	ds := h.createShop(alpha, "shop", "tenant_id")
	h.putPolicy(ds, 0, supportPolicy)
	res := h.query("execute", ds, "support", statusIR, nil)
	if res.status != 403 || res.errorCode(t) != string(apierror.CodeExecutionDisabled) || !strings.Contains(string(res.body), "this gateway runs in generation-only mode") {
		t.Errorf("%d %s", res.status, res.body)
	}
	if ev := h.trail.Take(); len(ev) != 0 || len(x.calls) != 0 {
		t.Errorf("recorded %+v, ran %d", ev, len(x.calls))
	}
	if m := h.do(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha}).json(t); m["execution_enabled"] != false {
		t.Errorf("whoami: %v", m)
	}
}
