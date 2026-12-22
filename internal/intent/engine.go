// Package intent is the model-backed query engine: it turns an end user's
// question into qb.ir/v1 with an llm.Provider.
//
// The pipeline is fixed (no autonomous tool use):
//
//  1. Render a versioned system prompt with the authorized schema (the
//     effective schema: hidden objects are already gone). A small schema is
//     sent completely; from a large one, retrieval selects the resources
//     that match the question. Stored values that words of the question may
//     refer to are sent along with it.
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
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/graph"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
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
	defaultMaxRows        = query.DefaultMaxRows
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
	// Retrieval decides when the schema is searched instead of sent whole.
	Retrieval RetrievalConfig
	// Sleep waits between retries; tests replace it. It must return early
	// with ctx.Err() when ctx ends.
	Sleep func(ctx context.Context, d time.Duration) error
	// Jitter returns a value in [0,1); tests replace it.
	Jitter func() float64
}

// RetrievalMode says when to select a part of the schema.
type RetrievalMode string

// Retrieval modes.
const (
	// RetrievalAuto sends schemas up to FullSchemaBytes completely and
	// selects from larger ones.
	RetrievalAuto RetrievalMode = "auto"
	// RetrievalAlways always selects.
	RetrievalAlways RetrievalMode = "always"
	// RetrievalOff always sends the complete schema, or fails when it does
	// not fit MaxPromptBytes.
	RetrievalOff RetrievalMode = "off"
)

// Retrieval defaults.
const (
	DefaultFullSchemaBytes = 64 << 10
	DefaultMaxResources    = 8
	maxSelectedColumns     = 40 // per resource
)

// RetrievalConfig configures schema and vocabulary retrieval.
type RetrievalConfig struct {
	Mode RetrievalMode
	// FullSchemaBytes is the largest rendered schema auto mode sends whole.
	FullSchemaBytes int
	// MaxResources is how many resources are selected at most.
	MaxResources int
	// Retriever searches the schema. The zero value searches lexically.
	Retriever retrieval.Retriever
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
		BackoffBase: DefaultBackoffBase, BackoffMax: DefaultBackoffMax,
		Retrieval: RetrievalConfig{Mode: RetrievalAuto, FullSchemaBytes: DefaultFullSchemaBytes, MaxResources: DefaultMaxResources}}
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
	if c.Retrieval.Mode == "" {
		c.Retrieval.Mode = RetrievalAuto
	}
	if c.Retrieval.FullSchemaBytes <= 0 {
		c.Retrieval.FullSchemaBytes = DefaultFullSchemaBytes
	}
	if c.Retrieval.MaxResources <= 0 {
		c.Retrieval.MaxResources = DefaultMaxResources
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Retrieval.Retriever.Logger == nil {
		c.Retrieval.Retriever.Logger = c.Logger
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
	retrieval      query.Retrieval
	prepared       time.Duration // until the first model call
	warnings       []query.Warning
}

// Generate implements query.Engine.
func (e *Engine) Generate(ctx context.Context, in query.GenerateInput) (query.GenerateResponse, error) {
	if in.Schema == nil || in.Check == nil {
		return query.GenerateResponse{}, errors.New("intent: Generate needs a schema and a check function")
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, e.c.Timeout)
	defer cancel()

	r := &run{model: e.p.Model()}
	pr, err := e.prepare(ctx, in, r, started)
	if err != nil {
		return query.GenerateResponse{}, err
	}
	r.prepared = time.Since(started)
	maxRows := defaultMaxRows
	if o := in.Request.Options; o != nil && o.MaxRows != nil {
		maxRows = *o.MaxRows
	}
	req := llm.Request{System: pr.system, Messages: []llm.Message{questionMessage(in.Request.Question, maxRows, in.Now, pr)},
		OutputSchema: outputSchema, MaxTokens: e.c.MaxTokens}

	for {
		resp, err := e.call(ctx, req, r)
		if err != nil {
			return query.GenerateResponse{}, e.fail(ctx, in, r, started, err)
		}
		var issues []ir.Issue
		env, perr := parseEnvelope(resp.Text)
		switch {
		case perr != nil:
			issues = []ir.Issue{{Path: "", Code: IssueMalformedOutput, Message: perr.Error()}}
		case env.Kind == KindClarification:
			e.log(ctx, in, r, started, "clarification")
			out := e.response(in, r, started)
			out.Status = query.StatusClarificationNeeded
			out.Clarification = &query.Clarification{Question: env.Question, Options: env.Options}
			if out.Clarification.Options == nil {
				out.Clarification.Options = []string{}
			}
			return out, nil
		case env.Kind == KindUnsupported:
			e.log(ctx, in, r, started, "unsupported")
			return query.GenerateResponse{}, errUnsupported()
		default:
			plan, err := in.Check(json.RawMessage(env.IR))
			if err != nil {
				return query.GenerateResponse{}, err
			}
			if plan.Valid {
				e.log(ctx, in, r, started, "ok")
				out := e.response(in, r, started)
				out.Status, out.IR = query.StatusOK, plan.IR
				out.Warnings = append(out.Warnings, joinWarnings(pr.graph, pr.evidence, plan.IR)...)
				return out, nil
			}
			issues = plan.Issues
		}
		r.issues = r.issues[:0]
		for _, is := range issues {
			r.issues = append(r.issues, is.LogText())
		}
		if r.repairs >= e.c.MaxRepairs {
			if !slices.ContainsFunc(issues, func(is ir.Issue) bool { return is.Code != adapter.CodeUnsupported }) {
				// The IR is right but this kind of datasource cannot run it.
				e.log(ctx, in, r, started, "unsupported_by_adapter")
				return query.GenerateResponse{}, errUnsupported()
			}
			e.log(ctx, in, r, started, "repairs_exhausted")
			return query.GenerateResponse{}, apierror.New(http.StatusBadGateway, apierror.CodeGenerationFailed,
				"the model did not produce a valid query; try rephrasing the question")
		}
		r.repairs++
		req.Messages = append(req.Messages, llm.Message{Role: llm.RoleAssistant, Text: resp.Text}, feedbackMessage(issues))
	}
}

// prepared is what one question needs before the first model call.
type prepared struct {
	system     string
	vocabulary []retrieval.VocabularyHit
	joins      []retrieval.Connection
	overview   bool // the prompt lists names only
	graph      *graph.Graph
	evidence   graph.Evidence
}

// prepare builds the system prompt and picks vocabulary and joins.
// It records in r what the model will be shown.
func (e *Engine) prepare(ctx context.Context, in query.GenerateInput, r *run, started time.Time) (prepared, error) {
	c := e.c.Retrieval
	full, err := RenderSchema(in.Schema, in.Datasource.TenantColumn)
	if err != nil {
		return prepared{}, err
	}
	system, fullErr := promptFor(full, e.c.MaxPromptBytes)
	selected := c.Mode == RetrievalAlways || c.Mode == RetrievalAuto && (len(full) > c.FullSchemaBytes || fullErr != nil)
	rt := c.Retriever
	if !selected {
		// Only vocabulary is needed: phrase matching finds it without the
		// latency, and without sending the question to an embedding provider.
		rt.Embedder = nil
	}
	res, err := rt.Retrieve(ctx, retrieval.Request{Scope: retrieval.Scope{Tenant: in.Principal.Tenant, DatasourceID: in.Datasource.ID},
		Schema: in.Schema, Entries: in.Vocabulary, TenantColumn: in.Datasource.TenantColumn,
		Question: in.Request.Question, Restricted: in.Restricted})
	if err != nil {
		return prepared{}, e.fail(ctx, in, r, started, err)
	}
	var g *graph.Graph
	var out prepared
	graphStage(ctx, func() {
		g = graph.New(in.Schema, in.Datasource.TenantColumn)
		out = prepared{graph: g, evidence: res.Evidence(in.Schema, in.Request.Question, in.Datasource.TenantColumn)}
	})
	r.retrieval = query.Retrieval{SchemaScope: query.SchemaScopeFull, Method: res.Method, Resources: []string{}, Joined: []string{},
		Vocabulary: []query.VocabularyMatch{}}
	for _, w := range res.Warnings {
		msg := "the search index is out of date for this datasource; recent metadata was matched by words only"
		if w == retrieval.WarnDegraded {
			msg = "semantic search was unavailable; metadata was matched by words only"
		}
		r.warnings = append(r.warnings, query.Warning{Code: w, Message: msg})
	}
	if !selected {
		if fullErr != nil {
			return prepared{}, e.overBudget(ctx, in, fullErr)
		}
		// Merely similar values add nothing to a complete schema.
		exact := slices.DeleteFunc(res.Vocabulary, func(v retrieval.VocabularyHit) bool { return v.Match == retrieval.MatchSimilar })
		out.system, out.vocabulary = system, r.offer(exact, in.Schema)
		graphStage(ctx, func() { out.joins = retrieval.Connections(g, res, out.evidence, func(string) bool { return true }) })
		return out, nil
	}
	if len(res.Resources) == 0 {
		// "What is late?" has no word of the schema, and still a person who
		// knows the tables could ask back. So can the model.
		room := maxOverviewBytes
		if e.c.MaxPromptBytes > 0 {
			room = min(room, e.c.MaxPromptBytes-len(promptTemplate))
		}
		text, ids := overview(in.Schema, room)
		if len(ids) == 0 {
			e.log(ctx, in, r, started, "no_matching_schema")
			return prepared{}, apierror.New(http.StatusUnprocessableEntity, apierror.CodeQuestionUnsupported,
				"nothing in this datasource matches the question; try naming the data you are looking for")
		}
		if out.system, err = promptFor(text, e.c.MaxPromptBytes); err != nil {
			return prepared{}, e.overBudget(ctx, in, err)
		}
		out.overview = true
		r.retrieval.SchemaScope, r.retrieval.Resources = query.SchemaScopeOverview, ids
		return out, nil
	}
	r.retrieval.SchemaScope = query.SchemaScopeSelected
	graphStage(ctx, func() { res = retrieval.Expand(g, res, out.evidence) })
	// Drop the weakest matches until the prompt fits.
	for n := min(c.MaxResources, len(res.Resources)); ; n-- {
		sub := retrieval.Subset(in.Schema, res, n, maxSelectedColumns)
		system, err := SystemPrompt(sub, in.Datasource.TenantColumn, e.c.MaxPromptBytes)
		if err == nil {
			for _, rs := range res.Resources[:n] {
				r.retrieval.Resources = append(r.retrieval.Resources, rs.ID)
				if rs.Joined {
					r.retrieval.Joined = append(r.retrieval.Joined, rs.ID)
				}
			}
			out.system, out.vocabulary = system, r.offer(res.Vocabulary, sub)
			graphStage(ctx, func() {
				out.joins = retrieval.Connections(g, res, out.evidence,
					func(id string) bool { return slices.Contains(r.retrieval.Resources, id) })
			})
			return out, nil
		}
		if _, ok := errors.AsType[*BudgetError](err); !ok || n == 1 {
			return prepared{}, e.overBudget(ctx, in, err)
		}
	}
}

// graphStage records f as work on the relationship graph. One question needs
// up to three such steps, between others.
func graphStage(ctx context.Context, f func()) {
	_, span := telemetry.Start(ctx, telemetry.StageGraph)
	defer span.End(nil)
	f()
}

// offer keeps the vocabulary whose column the model is shown.
func (r *run) offer(hits []retrieval.VocabularyHit, shown *schema.Effective) []retrieval.VocabularyHit {
	columns := map[string]bool{}
	for _, rs := range shown.Resources {
		for _, c := range rs.Columns {
			columns[rs.ID+"."+c.Name] = true
		}
	}
	var out []retrieval.VocabularyHit
	for _, h := range hits {
		if columns[h.Resource+"."+h.Column] {
			out = append(out, h)
			r.retrieval.Vocabulary = append(r.retrieval.Vocabulary, query.VocabularyMatch{ID: h.ID, Resource: h.Resource,
				Column: h.Column, Value: h.Value, Match: h.Match})
		}
	}
	return out
}

// overBudget maps a BudgetError to a caller-visible error.
func (e *Engine) overBudget(ctx context.Context, in query.GenerateInput, err error) error {
	be, ok := errors.AsType[*BudgetError](err)
	if !ok {
		return err
	}
	telemetry.Generation(ctx, "over_budget", 0)
	e.c.Logger.WarnContext(ctx, "schema does not fit the prompt budget",
		"datasource_id", in.Datasource.ID, "size", be.Size, "limit", be.Limit)
	return apierror.New(http.StatusUnprocessableEntity, apierror.CodePromptBudgetExceeded,
		"the datasource's schema is too large to send to the model; hide unused resources or columns with overrides")
}

// call sends req, retrying transient failures while the deadline allows.
func (e *Engine) call(ctx context.Context, req llm.Request, r *run) (llm.Response, error) {
	for attempt := 0; ; attempt++ {
		actx, cancel := context.WithTimeout(ctx, e.c.AttemptTimeout)
		actx, span := telemetry.Start(actx, telemetry.StageModel)
		r.calls++
		span.Int("model.call", int64(r.calls))
		span.Int("model.retry", int64(attempt))
		span.Int("model.repair", int64(r.repairs))
		resp, err := e.p.Complete(actx, req)
		span.Int("model.input_tokens", resp.Usage.InputTokens)
		span.Int("model.output_tokens", resp.Usage.OutputTokens)
		span.End(err)
		cancel()
		if err == nil {
			telemetry.Tokens(ctx, e.p.Name(), e.p.Model(), telemetry.Usage{Input: resp.Usage.InputTokens, Output: resp.Usage.OutputTokens,
				CacheRead: resp.Usage.CacheReadTokens, CacheWrite: resp.Usage.CacheWriteTokens})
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
func (e *Engine) fail(ctx context.Context, in query.GenerateInput, r *run, started time.Time, err error) error {
	le := llm.AsError(err)
	level := slog.LevelWarn
	if le.Kind == llm.KindMisconfigured {
		level = slog.LevelError
	}
	telemetry.Generation(ctx, string(le.Kind), r.repairs)
	e.c.Logger.Log(ctx, level, "model provider call failed",
		"datasource_id", in.Datasource.ID, "provider", e.p.Name(), "model", r.model, "kind", string(le.Kind),
		"status", le.Status, "calls", r.calls, "repairs", r.repairs, "error", telemetry.ErrText(le),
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
	case llm.KindCircuitOpen:
		return apierror.New(http.StatusServiceUnavailable, apierror.CodeEngineUnavailable,
			"the model provider has failed repeatedly and is not called for a while; retry later").Later(le.RetryAfter)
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

func (e *Engine) response(in query.GenerateInput, r *run, started time.Time) query.GenerateResponse {
	retrieved := r.retrieval
	out := query.GenerateResponse{
		Mode: string(datasource.ModeGenerationOnly), DatasourceID: in.Datasource.ID, Engine: query.EngineModel,
		Simulated: !e.p.External() && e.p.Name() == llm.FakeProviderName, Warnings: append([]query.Warning{}, r.warnings...),
		Generation: &query.Generation{Provider: e.p.Name(), Model: r.model, PromptVersion: PromptVersion,
			Calls: r.calls, Repairs: r.repairs, Retrieval: &retrieved},
		Stages: []query.Stage{query.NewStage(query.StageRetrieval, r.prepared),
			query.NewStage(query.StageGeneration, time.Since(started)-r.prepared)},
	}
	if out.Simulated {
		out.Warnings = append(out.Warnings, query.Warning{Code: "simulated_engine",
			Message: "response produced by the scripted fake model provider, not a real model"})
	}
	return out
}

// log records the outcome without the question, prompt or model text.
func (e *Engine) log(ctx context.Context, in query.GenerateInput, r *run, started time.Time, outcome string) {
	telemetry.Generation(ctx, outcome, r.repairs)
	e.c.Logger.InfoContext(ctx, "generation finished", "datasource_id", in.Datasource.ID,
		"provider", e.p.Name(), "model", r.model, "prompt_version", PromptVersion, "outcome", outcome,
		"calls", r.calls, "repairs", r.repairs, "last_issues", r.issues,
		"schema_scope", r.retrieval.SchemaScope, "retrieval_method", r.retrieval.Method,
		"resources_selected", len(r.retrieval.Resources), "resources_joined", len(r.retrieval.Joined), "vocabulary_offered", len(r.retrieval.Vocabulary),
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
