// Package intent is the model-backed query engine: it turns an end user's
// question into qb.ir/v1 with an llm.Provider.
//
// The pipeline is fixed (no autonomous tool use):
//
//  1. Render a versioned system prompt with the complete authorized schema
//     (the effective schema: hidden objects are already gone). If it does
//     not fit the budget the request fails; the schema is never truncated.
//  2. Ask the model for an answer envelope (query, clarification or
//     unsupported) constrained by a JSON schema.
//  3. Parse the envelope strictly and check the IR with the same validator
//     and compiler the gateway uses for client IR (query.GenerateInput.Check).
//  4. On a malformed envelope or invalid IR, send the problems back and ask
//     again, at most MaxRepairs times.
//
// Provider calls have a per-attempt timeout and are retried, with backoff,
// only for transient failures and only while the overall deadline allows.
// Every failure is closed: there is no fallback to another engine, to the
// last answer or to partial IR.
package intent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
)

// Defaults for Config.
const (
	DefaultTimeout        = 60 * time.Second
	DefaultAttemptTimeout = 45 * time.Second
	DefaultMaxRepairs     = 2
	DefaultMaxRetries     = 2
	DefaultMaxPromptBytes = 256 << 10
	DefaultMaxTokens      = 16000
	DefaultBackoffBase    = 500 * time.Millisecond
	DefaultBackoffMax     = 8 * time.Second
	defaultMaxRows        = 50
)

// IssueMalformedOutput is the feedback code for an answer that is not a
// valid envelope.
const IssueMalformedOutput = "malformed_output"

// Config tunes the engine. Start from DefaultConfig: in New, zero
// durations and sizes take the defaults, but MaxRepairs and MaxRetries are
// used as given (0 disables repairs or retries).
type Config struct {
	// Timeout bounds the whole generation, including retries and repairs.
	Timeout time.Duration
	// AttemptTimeout bounds one provider call.
	AttemptTimeout time.Duration
	// MaxRepairs is how many rejected answers are sent back for repair.
	MaxRepairs int
	// MaxRetries is how many times one provider call is retried after a
	// transient failure (rate limit, outage, attempt timeout).
	MaxRetries int
	// MaxPromptBytes is the system prompt budget.
	MaxPromptBytes int
	// MaxTokens caps each model response.
	MaxTokens int
	// BackoffBase and BackoffMax shape exponential backoff with full jitter.
	BackoffBase, BackoffMax time.Duration
	Logger                  *slog.Logger
	// Sleep waits between retries; tests replace it. It must return early
	// with ctx.Err() when ctx ends.
	Sleep func(ctx context.Context, d time.Duration) error
	// Jitter returns a value in [0,1); tests replace it.
	Jitter func() float64
}

// Engine implements query.Engine with a model provider.
type Engine struct {
	p llm.Provider
	c Config
}

// DefaultConfig returns the default configuration.
func DefaultConfig() Config {
	return Config{Timeout: DefaultTimeout, AttemptTimeout: DefaultAttemptTimeout, MaxRepairs: DefaultMaxRepairs,
		MaxRetries: DefaultMaxRetries, MaxPromptBytes: DefaultMaxPromptBytes, MaxTokens: DefaultMaxTokens,
		BackoffBase: DefaultBackoffBase, BackoffMax: DefaultBackoffMax}
}

// New returns an Engine for provider p.
func New(p llm.Provider, c Config) *Engine {
	def := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.Timeout, DefaultTimeout)
	def(&c.AttemptTimeout, DefaultAttemptTimeout)
	def(&c.BackoffBase, DefaultBackoffBase)
	def(&c.BackoffMax, DefaultBackoffMax)
	if c.AttemptTimeout > c.Timeout {
		c.AttemptTimeout = c.Timeout
	}
	c.MaxRepairs, c.MaxRetries = max(c.MaxRepairs, 0), max(c.MaxRetries, 0)
	if c.MaxPromptBytes <= 0 {
		c.MaxPromptBytes = DefaultMaxPromptBytes
	}
	if c.MaxTokens <= 0 {
		c.MaxTokens = DefaultMaxTokens
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Sleep == nil {
		c.Sleep = sleep
	}
	if c.Jitter == nil {
		c.Jitter = rand.Float64
	}
	return &Engine{p: p, c: c}
}

// Name implements query.Engine.
func (*Engine) Name() string { return query.EngineModel }

// run is the state of one generation, for provenance and logs.
type run struct {
	calls, repairs int
	model          string
	usage          llm.Usage
	issues         []string // codes of the last rejected answer
}

// Generate implements query.Engine.
func (e *Engine) Generate(ctx context.Context, in query.GenerateInput) (query.GenerateResponse, error) {
	if in.Schema == nil || in.Check == nil {
		return query.GenerateResponse{}, errors.New("intent: Generate needs a schema and a check function")
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, e.c.Timeout)
	defer cancel()

	system, err := SystemPrompt(in.Schema, in.Datasource.TenantColumn, e.c.MaxPromptBytes)
	if be, ok := errors.AsType[*BudgetError](err); ok {
		e.c.Logger.Warn("schema does not fit the prompt budget", "tenant", in.Principal.Tenant,
			"datasource_id", in.Datasource.ID, "size", be.Size, "limit", be.Limit)
		return query.GenerateResponse{}, apierror.New(http.StatusUnprocessableEntity, apierror.CodePromptBudgetExceeded,
			"the datasource's schema is too large to send to the model; hide unused resources or columns with overrides")
	}
	if err != nil {
		return query.GenerateResponse{}, err
	}
	maxRows := defaultMaxRows
	if o := in.Request.Options; o != nil && o.MaxRows != nil {
		maxRows = *o.MaxRows
	}
	req := llm.Request{System: system, Messages: []llm.Message{questionMessage(in.Request.Question, maxRows)},
		OutputSchema: outputSchema, MaxTokens: e.c.MaxTokens}
	r := &run{model: e.p.Model()}

	for {
		resp, err := e.call(ctx, req, r)
		if err != nil {
			return query.GenerateResponse{}, e.fail(in, r, started, err)
		}
		var issues []ir.Issue
		env, perr := parseEnvelope(resp.Text)
		switch {
		case perr != nil:
			issues = []ir.Issue{{Path: "", Code: IssueMalformedOutput, Message: perr.Error()}}
		case env.Kind == KindClarification:
			e.log(in, r, started, "clarification")
			out := e.response(in, r)
			out.Status = query.StatusClarificationNeeded
			out.Clarification = &query.Clarification{Question: env.Question, Options: env.Options}
			if out.Clarification.Options == nil {
				out.Clarification.Options = []string{}
			}
			return out, nil
		case env.Kind == KindUnsupported:
			e.log(in, r, started, "unsupported")
			return query.GenerateResponse{}, errUnsupported()
		default:
			plan, err := in.Check(json.RawMessage(env.IR))
			if err != nil {
				return query.GenerateResponse{}, err
			}
			if plan.Valid {
				e.log(in, r, started, "ok")
				out := e.response(in, r)
				out.Status, out.IR = query.StatusOK, plan.IR
				return out, nil
			}
			issues = plan.Issues
		}
		r.issues = r.issues[:0]
		for _, is := range issues {
			r.issues = append(r.issues, is.Code+"@"+is.Path)
		}
		if r.repairs >= e.c.MaxRepairs {
			e.log(in, r, started, "repairs_exhausted")
			return query.GenerateResponse{}, apierror.New(http.StatusBadGateway, apierror.CodeGenerationFailed,
				"the model did not produce a valid query; try rephrasing the question")
		}
		r.repairs++
		req.Messages = append(req.Messages, llm.Message{Role: llm.RoleAssistant, Text: resp.Text}, feedbackMessage(issues))
	}
}

// call sends req, retrying transient failures while the deadline allows.
func (e *Engine) call(ctx context.Context, req llm.Request, r *run) (llm.Response, error) {
	for attempt := 0; ; attempt++ {
		actx, cancel := context.WithTimeout(ctx, e.c.AttemptTimeout)
		r.calls++
		resp, err := e.p.Complete(actx, req)
		cancel()
		if err == nil {
			if resp.Model != "" {
				r.model = resp.Model
			}
			r.usage.InputTokens += resp.Usage.InputTokens
			r.usage.OutputTokens += resp.Usage.OutputTokens
			r.usage.CacheReadTokens += resp.Usage.CacheReadTokens
			r.usage.CacheWriteTokens += resp.Usage.CacheWriteTokens
			return resp, nil
		}
		if ctx.Err() != nil { // overall deadline or caller gone: no retry
			return llm.Response{}, llm.AsError(ctx.Err())
		}
		le := llm.AsError(err)
		if !le.Retryable() || attempt >= e.c.MaxRetries {
			return llm.Response{}, le
		}
		wait := e.backoff(attempt, le.RetryAfter)
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
			return llm.Response{}, le // waiting would outlast the deadline
		}
		if err := e.c.Sleep(ctx, wait); err != nil {
			return llm.Response{}, llm.AsError(err)
		}
	}
}

// backoff returns the wait before retry attempt+1: the provider's
// Retry-After when given, otherwise exponential backoff with full jitter.
func (e *Engine) backoff(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	ceil := e.c.BackoffBase << min(attempt, 20)
	if ceil <= 0 || ceil > e.c.BackoffMax {
		ceil = e.c.BackoffMax
	}
	return time.Duration(e.c.Jitter() * float64(ceil))
}

// fail maps a provider failure to a caller-visible error. Messages are
// generic: provider error text stays in the logs.
func (e *Engine) fail(in query.GenerateInput, r *run, started time.Time, err error) error {
	le := llm.AsError(err)
	level := slog.LevelWarn
	if le.Kind == llm.KindMisconfigured {
		level = slog.LevelError
	}
	e.c.Logger.Log(context.Background(), level, "model provider call failed", "tenant", in.Principal.Tenant,
		"datasource_id", in.Datasource.ID, "provider", e.p.Name(), "model", r.model, "kind", string(le.Kind),
		"status", le.Status, "calls", r.calls, "repairs", r.repairs, "error", le.Error(),
		"duration_ms", time.Since(started).Milliseconds())
	switch le.Kind {
	case llm.KindTimeout:
		return apierror.New(http.StatusGatewayTimeout, apierror.CodeGenerationTimeout,
			"the model did not answer in time; try again or simplify the question")
	case llm.KindRefused:
		return errUnsupported()
	case llm.KindTruncated:
		return apierror.New(http.StatusBadGateway, apierror.CodeGenerationFailed,
			"the model's answer was cut off; try a simpler question")
	case llm.KindMisconfigured:
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeEngineUnavailable,
			"the model provider rejected the request; the gateway's model configuration needs attention")
	case llm.KindCanceled:
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeEngineUnavailable, "the request was canceled")
	default: // rate limited, unavailable
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeEngineUnavailable,
			"the model provider is temporarily unavailable; retry later")
	}
}

func errUnsupported() error {
	return apierror.New(http.StatusUnprocessableEntity, apierror.CodeQuestionUnsupported,
		"the question cannot be answered with a read query over this datasource")
}

func (e *Engine) response(in query.GenerateInput, r *run) query.GenerateResponse {
	out := query.GenerateResponse{
		Mode: string(datasource.ModeGenerationOnly), DatasourceID: in.Datasource.ID, Engine: query.EngineModel,
		Simulated: !e.p.External() && e.p.Name() == llm.FakeProviderName, Warnings: []query.Warning{},
		Generation: &query.Generation{Provider: e.p.Name(), Model: r.model, PromptVersion: PromptVersion,
			Calls: r.calls, Repairs: r.repairs},
	}
	if out.Simulated {
		out.Warnings = append(out.Warnings, query.Warning{Code: "simulated_engine",
			Message: "response produced by the scripted fake model provider, not a real model"})
	}
	return out
}

// log records the outcome without the question, prompt or model text.
func (e *Engine) log(in query.GenerateInput, r *run, started time.Time, outcome string) {
	e.c.Logger.Info("generation finished", "tenant", in.Principal.Tenant, "datasource_id", in.Datasource.ID,
		"provider", e.p.Name(), "model", r.model, "prompt_version", PromptVersion, "outcome", outcome,
		"calls", r.calls, "repairs", r.repairs, "last_issues", r.issues,
		"input_tokens", r.usage.InputTokens, "output_tokens", r.usage.OutputTokens,
		"cache_read_tokens", r.usage.CacheReadTokens, "duration_ms", time.Since(started).Milliseconds())
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
