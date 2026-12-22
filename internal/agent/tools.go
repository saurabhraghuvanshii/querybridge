package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

const (
	maxListed    = 200 // resources of discover
	maxRetrieved = 6   // resources of retrieve
	maxColumns   = 60  // per resource of retrieve
	maxValues    = 20  // values of resolve
	maxIssues    = 20  // problems of validate
)

// refusal is a call the gateway does not make. The model may go on.
type refusal struct{ reason string }

func (e *refusal) Error() string { return "agent: refused: " + e.reason }

func refuse(format string, args ...any) error { return &refusal{fmt.Sprintf(format, args...)} }

// limitError ends the run.
type limitError struct{ reason string }

func (e *limitError) Error() string { return "agent: " + e.reason }

// tools is everything a model can cause. There is deliberately no tool that
// takes SQL, an address, a path or an identity.
var tools = map[string]func(r *run, ctx context.Context, args string, call *Call) (any, error){
	"discover": typed((*run).discover),
	"retrieve": typed((*run).retrieve),
	"resolve":  typed((*run).resolve),
	"paths":    typed((*run).paths),
	"generate": typed((*run).generate),
	"validate": typed((*run).validate),
	"explain":  typed((*run).explain),
	"execute":  typed((*run).execute),
}

// typed decodes the arguments of a tool strictly.
func typed[A any](f func(*run, context.Context, A, *Call) (any, error)) func(*run, context.Context, string, *Call) (any, error) {
	return func(r *run, ctx context.Context, args string, call *Call) (any, error) {
		var a A
		dec := json.NewDecoder(strings.NewReader(args))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
				return nil, refuse("%s takes no argument %s", call.Tool, truncate(field, 64))
			}
			return nil, refuse("the arguments of %s are not a valid JSON object", call.Tool)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return nil, refuse("the arguments of %s are not a single JSON object", call.Tool)
		}
		return f(r, ctx, a, call)
	}
}

func (r *run) call(ctx context.Context, c wireCall, call *Call) (_ any, err error) {
	tool, ok := tools[c.Tool]
	ctx, span := telemetry.Start(ctx, telemetry.StageTool)
	defer func() {
		if err == nil {
			span.End(nil)
		} else if limit, ok := errors.AsType[*limitError](err); ok {
			span.EndAs(limit.reason)
		} else {
			span.EndAs(describe(err).Code)
		}
	}()
	if ok {
		span.Name("tool", c.Tool)
	} else {
		return nil, refuse("there is no such tool")
	}
	result, err := tool(r, ctx, c.Arguments, call)
	if err != nil {
		return nil, err
	}
	if b, err := json.Marshal(result); err != nil {
		return nil, err
	} else if len(b) > maxResultBytes {
		return nil, refuse("the result is too large; ask for less")
	}
	return result, nil
}

func checkText(name, s string) error {
	if strings.TrimSpace(s) == "" || len(s) > query.MaxQuestionChars {
		return refuse("%q must be 1-%d bytes of text", name, query.MaxQuestionChars)
	}
	return nil
}

// discover lists resources, or shows one.
func (r *run) discover(ctx context.Context, a struct {
	Resource string `json:"resource"`
}, _ *Call) (any, error) {
	v, err := r.host.View(ctx)
	if err != nil {
		return nil, err
	}
	if a.Resource != "" {
		if !hasResource(v, a.Resource) {
			return nil, refuse("there is no such resource")
		}
		return part(v, retrieval.Result{Resources: []retrieval.Resource{{ID: a.Resource}}}, 1)
	}
	type item struct {
		Resource    string   `json:"resource"`
		Kind        string   `json:"kind"`
		Description string   `json:"description,omitempty"`
		Synonyms    []string `json:"synonyms,omitempty"`
		Columns     int      `json:"columns"`
	}
	items := []item{}
	for i := range v.Schema.Resources[:min(len(v.Schema.Resources), maxListed)] {
		rs := &v.Schema.Resources[i]
		n := len(rs.Columns)
		if v.TenantColumn != nil && slices.ContainsFunc(rs.Columns, func(c schema.EffectiveColumn) bool { return c.Name == *v.TenantColumn }) {
			n--
		}
		items = append(items, item{rs.ID, string(rs.Kind), truncate(rs.Description, 200), rs.Synonyms, n})
	}
	return map[string]any{"resources": items, "not_listed": len(v.Schema.Resources) - len(items)}, nil
}

// part renders the best n resources of res as query mode's prompt does.
func part(v View, res retrieval.Result, n int) (any, error) {
	for n = min(n, len(res.Resources)); n > 0; n-- {
		text, err := intent.RenderSchema(retrieval.Subset(v.Schema, res, n, maxColumns), v.TenantColumn)
		if err != nil {
			return nil, err
		}
		if len(text) > maxResultBytes*3/4 {
			continue
		}
		lines := bytes.Split([]byte(text), []byte("\n"))
		out := make([]json.RawMessage, len(lines))
		for i, l := range lines {
			out[i] = l
		}
		return map[string]any{"schema": out}, nil
	}
	return nil, refuse("nothing found that can be shown")
}

func hasResource(v View, id string) bool {
	for i := range v.Schema.Resources {
		if v.Schema.Resources[i].ID == id {
			return true
		}
	}
	return false
}

func (r *run) search(ctx context.Context, text string) (View, retrieval.Result, error) {
	v, err := r.host.View(ctx)
	if err != nil {
		return v, retrieval.Result{}, err
	}
	res, err := r.c.Retriever.Retrieve(ctx, retrieval.Request{Scope: v.Scope, Schema: v.Schema, Entries: v.Entries,
		TenantColumn: v.TenantColumn, Question: text, Restricted: v.Restricted})
	return v, res, err
}

func (r *run) retrieve(ctx context.Context, a struct {
	Question string `json:"question"`
}, _ *Call) (any, error) {
	if err := checkText("question", a.Question); err != nil {
		return nil, err
	}
	v, res, err := r.search(ctx, a.Question)
	if err != nil {
		return nil, err
	}
	g := graph.New(v.Schema, v.TenantColumn)
	return part(v, retrieval.Expand(g, res, res.Evidence(v.Schema, a.Question, v.TenantColumn)), maxRetrieved)
}

func (r *run) resolve(ctx context.Context, a struct {
	Text string `json:"text"`
}, _ *Call) (any, error) {
	if err := checkText("text", a.Text); err != nil {
		return nil, err
	}
	_, res, err := r.search(ctx, a.Text)
	if err != nil {
		return nil, err
	}
	values := []query.VocabularyMatch{}
	for _, h := range res.Vocabulary[:min(len(res.Vocabulary), maxValues)] {
		values = append(values, query.VocabularyMatch{ID: h.ID, Resource: h.Resource, Column: h.Column, Value: h.Value, Match: h.Match})
	}
	return map[string]any{"values": values}, nil
}

func (r *run) paths(ctx context.Context, a struct {
	From string `json:"from"`
	To   string `json:"to"`
}, _ *Call) (any, error) {
	v, err := r.host.View(ctx)
	if err != nil {
		return nil, err
	}
	if !hasResource(v, a.From) || !hasResource(v, a.To) || a.From == a.To {
		return nil, refuse(`"from" and "to" must be two different resources of the schema`)
	}
	named := retrieval.Result{Resources: []retrieval.Resource{{ID: a.From, Score: 1, Exact: true}, {ID: a.To, Score: 1, Exact: true}}}
	joins, err := intent.RenderJoins(retrieval.Connections(graph.New(v.Schema, v.TenantColumn), named, named.Evidence(v.Schema, "", v.TenantColumn), func(string) bool { return true }))
	return map[string]any{"joins": joins}, err
}

// plan is a query the gateway accepted. Only plans can be executed.
type plan struct {
	id         string // for the model
	planID     string
	question   string
	ir         json.RawMessage
	columns    []query.OutputColumn
	warnings   []query.Warning
	generation *query.Generation
}

func (r *run) keep(p plan, call *Call) *plan {
	p.id = fmt.Sprintf("p%d", len(r.plans)+1)
	r.plans = append(r.plans, &p)
	call.Plan, call.PlanID = p.id, p.planID
	return &p
}

func (r *run) plan(id string, call *Call) (*plan, error) {
	for _, p := range r.plans {
		if p.id == id {
			call.Plan, call.PlanID = p.id, p.planID
			return p, nil
		}
	}
	return nil, refuse("there is no such plan; use the id that generate or validate returned")
}

// describe is what the model learns about p. The compiled text is left out:
// it contains the tenant and conditions of the access policy.
func (p *plan) describe() map[string]any {
	return map[string]any{"plan": p.id, "ir": p.ir, "columns": p.columns, "warnings": p.warnings,
		"note": "the gateway adds conditions for tenant and access policy that are not shown"}
}

func (r *run) rowsLeft() int { return r.limits.Rows - r.out.Usage.Rows }

func (r *run) generate(ctx context.Context, a struct {
	Question string `json:"question"`
}, call *Call) (any, error) {
	if err := checkText("question", a.Question); err != nil {
		return nil, err
	}
	res, err := r.host.Generate(ctx, a.Question, min(query.DefaultMaxRows, max(r.rowsLeft(), 1)))
	if err != nil {
		return nil, err
	}
	if res.Status != query.StatusOK {
		return map[string]any{"clarification": res.Clarification}, nil
	}
	return r.keep(plan{planID: res.PlanID, question: a.Question, ir: res.IR, columns: res.Query.Columns,
		warnings: res.Warnings, generation: res.Generation}, call).describe(), nil
}

func (r *run) validate(ctx context.Context, a struct {
	IR json.RawMessage `json:"ir"`
}, call *Call) (any, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(a.IR), []byte("{")) {
		return nil, refuse(`"ir" must be a qb.ir/v1 object`)
	}
	res, err := r.host.Validate(ctx, a.IR)
	if err != nil {
		return nil, err
	}
	if !res.Valid {
		return map[string]any{"valid": false, "issues": res.Issues[:min(len(res.Issues), maxIssues)]}, nil
	}
	out := r.keep(plan{planID: res.PlanID, ir: res.IR, columns: res.Query.Columns, warnings: res.Warnings}, call).describe()
	out["valid"] = true
	return out, nil
}

type planArgument struct {
	Plan string `json:"plan"`
}

func (r *run) explain(_ context.Context, a planArgument, call *Call) (any, error) {
	p, err := r.plan(a.Plan, call)
	if err != nil {
		return nil, err
	}
	return p.describe(), nil
}

func (r *run) execute(ctx context.Context, a planArgument, call *Call) (any, error) {
	p, err := r.plan(a.Plan, call)
	if err != nil {
		return nil, err
	}
	switch {
	case r.out.Usage.Queries >= r.limits.Queries:
		return nil, &limitError{ReasonQueryLimit}
	case r.rowsLeft() <= 0:
		return nil, &limitError{ReasonRowLimit}
	}
	r.out.Usage.Queries++
	res, err := r.host.Execute(ctx, p.ir, p.planID)
	if err != nil {
		return nil, err
	}
	set := res.ResultSet
	n := 0
	for n < min(len(set.Rows), r.rowsLeft()) && r.kept+len(set.Rows[n]) <= maxKeptBytes {
		r.kept += len(set.Rows[n])
		n++
	}
	set.Truncated = set.Truncated || n < len(set.Rows)
	set.Rows, set.RowCount = slices.Clip(set.Rows[:n]), n
	r.out.Usage.Rows += n
	q := Query{ID: fmt.Sprintf("q%d", len(r.out.Queries)+1), Step: r.out.Usage.Steps, Question: p.question, PlanID: res.PlanID, IR: res.IR,
		Query: res.Query, Result: set, Warnings: res.Warnings, Schema: res.Schema, Policy: res.Policy, Generation: p.generation}
	r.out.Queries = append(r.out.Queries, q)
	call.Query = q.ID

	out := map[string]any{"query": q.ID, "plan": p.id, "columns": set.Columns, "row_count": n, "truncated": set.Truncated}
	if !r.c.ShowRows {
		out["rows"] = "withheld: values are not shown to you"
		return out, nil
	}
	shown, size := 0, 0
	for shown < n && size+len(set.Rows[shown]) <= maxResultBytes*3/4 {
		size += len(set.Rows[shown])
		shown++
	}
	out["rows"], out["rows_shown"] = set.Rows[:shown], shown
	return out, nil
}
