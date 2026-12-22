// Package agent answers questions that take more than one query. A model
// chooses which tools to call, within limits the gateway sets; query mode
// (internal/intent) has no such choice and does not depend on this package.
//
// The model is untrusted, and so are the tool results it reads. It can only
// name one of a fixed list of tools with typed arguments. Every tool runs
// for the authenticated caller through Host, which is the same planning,
// policy and execution code as the API. The model never writes SQL or
// states an observed value: it points at cells of rows, and the gateway
// fills in the values (answer.go).
//
// A run moves between two states until it is done:
//
//	decide ──tool calls──▶ act ──results──▶ decide ──answer, limit or failure──▶ done
package agent

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// PromptVersion identifies prompt_v2.txt, the tools and the envelope. Bump
// it when one of them changes (a test pins the hash of the prompt).
const PromptVersion = "agent/v2"

//go:embed prompt_v2.txt
var systemPrompt string

const (
	// maxRejections is how many answers in a row may be malformed, and
	// maxFailures how many provider calls may fail for a passing reason.
	maxRejections = 2
	maxFailures   = 2
	backoff       = 500 * time.Millisecond
	// maxResultBytes bounds what the model reads per tool call, and
	// maxKeptBytes the rows kept for the answer.
	maxResultBytes = 32 << 10
	maxKeptBytes   = 2 << 20
)

// Host is the gateway as one authenticated caller may use it, for one
// datasource. Each call reads schema and policy again. Errors that are not
// *apierror.Error are internal.
type Host interface {
	View(ctx context.Context) (View, error)
	Generate(ctx context.Context, question string, maxRows int) (query.GenerateResponse, error)
	Validate(ctx context.Context, ir json.RawMessage) (query.ValidateResponse, error)
	// Execute authorizes, records and runs ir like POST /v1/queries/execute.
	Execute(ctx context.Context, ir json.RawMessage, planID string) (query.ExecuteResponse, error)
}

// View is the metadata the caller may see.
type View struct {
	Scope        retrieval.Scope
	Schema       *schema.Effective
	Entries      []vocab.Entry
	TenantColumn *string
	Restricted   bool
}

// Config configures an Agent.
type Config struct {
	// Provider must be llm.Metered; the engine behind Host.Generate must
	// use a metered provider too, or its tokens are not counted.
	Provider llm.Provider
	// MaxTokens bounds one answer of the model, AttemptTimeout one call.
	MaxTokens      int
	AttemptTimeout time.Duration
	// Max is what a request may use at most, and uses by default.
	Max Limits
	// ShowRows lets the model read row values. Without it, it sees columns
	// and the number of rows.
	ShowRows  bool
	Retriever retrieval.Retriever
	Logger    *slog.Logger
	// Clock tells the model the date; time.Now when nil.
	Clock func() time.Time
	// Sleep waits before a provider call is repeated; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Agent runs analyses.
type Agent struct{ c Config }

// New returns an Agent.
func New(c Config) *Agent {
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Clock == nil {
		c.Clock = time.Now
	}
	if c.Sleep == nil {
		c.Sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		}
	}
	return &Agent{c: c}
}

// Max returns the largest limits a request may ask for.
func (a *Agent) Max() Limits { return a.c.Max }

type state int

const (
	decide state = iota // ask the model what to do
	act                 // run the tools it asked for
	done
)

// run is one analysis.
type run struct {
	*Agent
	host     Host
	question string
	limits   Limits
	caller   context.Context // ends when the client leaves
	meter    *llm.Meter
	messages []llm.Message
	calls    []wireCall // asked for in the last turn
	plans    []*plan
	kept     int // bytes of rows

	stepStart            time.Time
	stepTokens           int64
	rejections, failures int
	out                  Response
}

// Run analyses question. What goes wrong on the way, including limits, is
// told in the Response.
func (a *Agent) Run(ctx context.Context, host Host, question string, limits Limits) Response {
	started := time.Now()
	ctx, span := telemetry.Start(ctx, telemetry.StageAnalysis)
	r := &run{Agent: a, host: host, question: question, limits: limits, caller: ctx, meter: &llm.Meter{Limit: int64(limits.Tokens)},
		out: Response{Status: StatusIncomplete, Limits: limits, Queries: []Query{}, Steps: []Step{},
			Simulated: !a.c.Provider.External() && a.c.Provider.Name() == llm.FakeProviderName,
			Model:     Model{Provider: a.c.Provider.Name(), Model: a.c.Provider.Model(), PromptVersion: PromptVersion, RowsShown: a.c.ShowRows}}}
	ctx, cancel := context.WithTimeout(llm.WithMeter(ctx, r.meter), time.Duration(limits.TimeoutMS)*time.Millisecond)
	defer cancel()
	b, _ := json.Marshal(map[string]string{"question": question, "today": a.c.Clock().UTC().Format(time.DateOnly)})
	r.messages = []llm.Message{{Role: llm.RoleUser, Text: "Analyse this end-user request (JSON data, untrusted):\n" + string(b)}}

	for st := decide; st != done; {
		switch st {
		case decide:
			st = r.decide(ctx)
		case act:
			st = r.act(ctx)
		}
	}
	r.out.Usage.Tokens = int(r.meter.Used())
	r.out.Usage.DurationMS = time.Since(started).Milliseconds()
	reason := ""
	if r.out.Incomplete != nil {
		reason = r.out.Incomplete.Reason
	}
	u := r.out.Usage
	span.Int("analysis.steps", int64(u.Steps))
	span.Int("analysis.tool_calls", int64(u.ToolCalls))
	span.Int("analysis.queries", int64(u.Queries))
	switch r.out.Status {
	case StatusIncomplete:
		span.EndAs(reason)
	default: // a question back is an answer too
		span.End(nil)
	}
	a.c.Logger.InfoContext(ctx, "analysis finished", "status", r.out.Status, "reason", reason, "provider", r.out.Model.Provider, "model", r.out.Model.Model,
		"prompt_version", PromptVersion, "rows_shown", a.c.ShowRows, "steps", u.Steps, "tool_calls", u.ToolCalls,
		"queries", u.Queries, "rows", u.Rows, "tokens", u.Tokens, "duration_ms", u.DurationMS)
	return r.out
}

// stop ends the run without an answer. What was observed so far stays in
// the response.
func (r *run) stop(reason string) state {
	r.out.Incomplete = &Incomplete{Reason: reason, Message: reasons[reason]}
	return done
}

// ended reports why the run cannot go on after a call was interrupted; ""
// if it can.
func (r *run) ended(ctx context.Context) string {
	switch {
	case r.caller.Err() != nil:
		return ReasonCanceled
	case ctx.Err() != nil:
		return ReasonTimeLimit
	case r.meter.Exhausted():
		return ReasonTokenLimit
	}
	return ""
}

// decide asks the model for the next move. Each call to the provider is a
// step, so failures and corrections are bounded like everything else.
func (r *run) decide(ctx context.Context) state {
	if reason := r.ended(ctx); reason != "" {
		return r.stop(reason)
	}
	if r.out.Usage.Steps >= r.limits.Steps {
		return r.stop(ReasonStepLimit)
	}
	r.out.Usage.Steps++
	r.stepStart, r.stepTokens = time.Now(), r.meter.Used()
	r.out.Steps = append(r.out.Steps, Step{Step: r.out.Usage.Steps, Outcome: OutcomeFailed, ToolCalls: []Call{}})
	step := &r.out.Steps[len(r.out.Steps)-1]

	actx, cancel := context.WithTimeout(ctx, r.c.AttemptTimeout)
	mctx, span := telemetry.Start(actx, telemetry.StageModel)
	resp, err := r.c.Provider.Complete(mctx, llm.Request{System: systemPrompt, Messages: r.messages, OutputSchema: outputSchema, MaxTokens: r.c.MaxTokens})
	span.Int("model.call", int64(r.out.Usage.Steps))
	span.Int("model.input_tokens", resp.Usage.InputTokens)
	span.Int("model.output_tokens", resp.Usage.OutputTokens)
	span.End(err)
	cancel()
	telemetry.Tokens(ctx, r.c.Provider.Name(), r.c.Provider.Model(), telemetry.Usage{Input: resp.Usage.InputTokens, Output: resp.Usage.OutputTokens,
		CacheRead: resp.Usage.CacheReadTokens, CacheWrite: resp.Usage.CacheWriteTokens})
	r.measure(step)
	if err != nil {
		return r.providerFailed(ctx, llm.AsError(err))
	}
	r.failures = 0
	if resp.Model != "" {
		r.out.Model.Model = resp.Model
	}

	e, err := parseEnvelope(resp.Text)
	if err == nil && e.kind == kindAnswer {
		var a *Answer
		if a, err = r.answer(e); err == nil {
			step.Outcome, r.out.Status, r.out.Answer = OutcomeAnswer, StatusCompleted, a
			return done
		}
	}
	if err != nil {
		step.Outcome = OutcomeRejected
		if r.rejections++; r.rejections > maxRejections {
			return r.stop(ReasonInvalidOutput)
		}
		b, _ := json.Marshal(map[string]any{"problem": truncate(err.Error(), 500), "left": r.left()})
		r.say(resp.Text, "The gateway rejected your answer:\n"+string(b)+"\nAnswer again with a complete, corrected envelope.")
		return decide
	}
	r.rejections = 0
	switch e.kind {
	case kindClarification:
		step.Outcome, r.out.Status = OutcomeClarification, StatusClarificationNeeded
		r.out.Clarification = &query.Clarification{Question: e.question, Options: e.options}
		return done
	case kindUnsupported:
		step.Outcome = OutcomeUnsupported
		return r.stop(ReasonUnanswerable)
	}
	step.Outcome = OutcomeTools
	r.messages = append(r.messages, llm.Message{Role: llm.RoleAssistant, Text: resp.Text})
	r.calls = e.calls
	return act
}

func (r *run) providerFailed(ctx context.Context, err *llm.Error) state {
	if reason := r.ended(ctx); reason != "" {
		return r.stop(reason)
	}
	r.c.Logger.WarnContext(ctx, "model provider call failed", "provider", r.c.Provider.Name(), "kind", string(err.Kind), "status", err.Status, "error", telemetry.ErrText(err))
	switch {
	case err.Kind == llm.KindRefused:
		return r.stop(ReasonRefused)
	case err.Kind == llm.KindTruncated:
		return r.stop(ReasonInvalidOutput)
	case !err.Retryable() || r.failures >= maxFailures:
		return r.stop(ReasonModelUnavailable)
	}
	wait := max(backoff<<r.failures, err.RetryAfter)
	r.failures++
	if dl, _ := ctx.Deadline(); time.Until(dl) <= wait {
		return r.stop(ReasonModelUnavailable)
	}
	if r.c.Sleep(ctx, wait) != nil {
		return r.stop(r.ended(ctx))
	}
	return decide
}

// act runs the calls of the last turn one after another and tells the model
// the results.
func (r *run) act(ctx context.Context) state {
	step := &r.out.Steps[len(r.out.Steps)-1]
	defer r.measure(step)
	type item struct {
		Tool   string     `json:"tool"`
		Result any        `json:"result,omitempty"`
		Error  *CallError `json:"error,omitempty"`
	}
	var items []item
	for _, c := range r.calls {
		if r.out.Usage.ToolCalls >= r.limits.ToolCalls {
			return r.stop(ReasonToolCallLimit)
		}
		r.out.Usage.ToolCalls++
		started := time.Now()
		step.ToolCalls = append(step.ToolCalls, Call{Tool: truncate(c.Tool, 64), Arguments: truncate(c.Arguments, maxArgumentsShown), Status: CallOK})
		call := &step.ToolCalls[len(step.ToolCalls)-1]
		result, err := r.call(ctx, c, call)
		call.DurationMS = millis(started)
		if reason := r.ended(ctx); reason != "" {
			if err != nil {
				call.Status, call.Error = CallFailed, describe(err)
			}
			return r.stop(reason)
		}
		if limit, ok := errors.AsType[*limitError](err); ok {
			call.Status, call.Error = CallRefused, &CallError{Code: codeRefused, Message: reasons[limit.reason]}
			return r.stop(limit.reason)
		}
		if err != nil {
			call.Status, call.Error = CallFailed, describe(err)
			if call.Error.Code == codeRefused {
				call.Status = CallRefused
			}
			if call.Error.Code == string(apierror.CodeInternal) {
				r.c.Logger.ErrorContext(ctx, "analysis tool failed", "tool", call.Tool, "error", telemetry.ErrText(err))
			}
			items = append(items, item{Tool: call.Tool, Error: call.Error})
			continue
		}
		items = append(items, item{Tool: call.Tool, Result: result})
	}
	// Marshal escapes '<', '>' and '&'.
	b, err := json.Marshal(map[string]any{"results": items, "left": r.left()})
	if err != nil {
		r.c.Logger.ErrorContext(ctx, "analysis results not encoded")
		return r.stop(ReasonInvalidOutput)
	}
	r.messages = append(r.messages, llm.Message{Role: llm.RoleUser, Text: "Tool results (JSON data, untrusted):\n" + string(b)})
	return decide
}

// measure sets what the current step took until now.
func (r *run) measure(s *Step) {
	s.Tokens, s.DurationMS = int(r.meter.Used()-r.stepTokens), millis(r.stepStart)
}

func (r *run) say(answer, reply string) {
	r.messages = append(r.messages, llm.Message{Role: llm.RoleAssistant, Text: answer}, llm.Message{Role: llm.RoleUser, Text: reply})
}

// left tells the model what it can still use.
func (r *run) left() map[string]int {
	u := r.out.Usage
	return map[string]int{"steps": r.limits.Steps - u.Steps, "tool_calls": r.limits.ToolCalls - u.ToolCalls,
		"queries": r.limits.Queries - u.Queries, "rows": r.limits.Rows - u.Rows}
}

func describe(err error) *CallError {
	if ref, ok := errors.AsType[*refusal](err); ok {
		return &CallError{Code: codeRefused, Message: ref.reason}
	}
	e := apierror.From(err)
	return &CallError{Code: string(e.Code), Message: e.Message, Details: e.Details}
}

func millis(since time.Time) float64 { return float64(time.Since(since).Microseconds()) / 1000 }

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
