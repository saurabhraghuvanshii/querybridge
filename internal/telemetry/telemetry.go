// Package telemetry gives the gateway traces, metrics and log fields.
//
// Code marks a step of the pipeline with Start and Span.End. What records it
// travels in the request's context, so a step needs no extra dependency, and
// nothing is recorded where no Telemetry was put (tests, telemetry off).
//
// Spans, metrics and logs leave the gateway, so nothing a caller, a schema or
// a model wrote may get into them. This package therefore takes no free text:
// steps are constants, attributes are numbers, and an outcome is a code or it
// is replaced. Errors are never recorded, only their code.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const scope = "github.com/saurabhraghuvanshii/querybridge"

// Stage is a step of the pipeline. It is the name of its span and the
// "stage" of querybridge.stage.duration.
type Stage string

// Stages. Add new ones here and to docs/operations/observability.md.
const (
	StageAuthentication Stage = "authentication"
	StageLoad           Stage = "load"       // schema and access policy
	StageVocabulary     Stage = "vocabulary" // registered terms
	StageGeneration     Stage = "generation" // the engine, everything below included
	StageRetrieval      Stage = "retrieval"
	StageEmbedding      Stage = "embedding"
	StageVectorSearch   Stage = "vector_search"
	StageGraph          Stage = "graph"
	StageModel          Stage = "model" // one attempt
	StageValidation     Stage = "validation"
	StageCompile        Stage = "compile"
	StageAudit          Stage = "audit"
	StageExecution      Stage = "execution"
	StageAnalysis       Stage = "analysis" // the agent, everything it does included
	StageTool           Stage = "tool"     // one tool call of the agent
)

// Telemetry records spans and metrics. A nil one records nothing.
type Telemetry struct {
	tracer trace.Tracer
	meter  metric.Meter

	requests   metric.Float64Histogram
	active     metric.Int64UpDownCounter
	stages     metric.Float64Histogram
	errors     metric.Int64Counter
	tokens     metric.Int64Counter
	generation metric.Int64Counter
	repairs    metric.Int64Counter
	refusals   metric.Int64Counter

	close func(context.Context) error
}

// seconds covers a cache-like lookup as well as a slow model.
var seconds = metric.WithExplicitBucketBoundaries(.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120)

// NewWith returns a Telemetry on given providers. New makes them from the
// environment.
func NewWith(tp trace.TracerProvider, mp metric.MeterProvider) (*Telemetry, error) {
	t := &Telemetry{tracer: tp.Tracer(scope), meter: mp.Meter(scope)}
	var errs [8]error
	t.requests, errs[0] = t.meter.Float64Histogram("http.server.request.duration", metric.WithUnit("s"), seconds,
		metric.WithDescription("Time to answer a /v1 request."))
	t.active, errs[1] = t.meter.Int64UpDownCounter("http.server.active_requests", metric.WithUnit("{request}"),
		metric.WithDescription("/v1 requests in progress."))
	t.stages, errs[2] = t.meter.Float64Histogram("querybridge.stage.duration", metric.WithUnit("s"), seconds,
		metric.WithDescription("Time spent in one step of the pipeline."))
	t.errors, errs[3] = t.meter.Int64Counter("querybridge.error.responses", metric.WithUnit("{response}"),
		metric.WithDescription("Error answers by API error code, refusals included."))
	t.tokens, errs[4] = t.meter.Int64Counter("querybridge.model.tokens", metric.WithUnit("{token}"),
		metric.WithDescription("Tokens as reported by the model provider."))
	t.generation, errs[5] = t.meter.Int64Counter("querybridge.generations", metric.WithUnit("{generation}"),
		metric.WithDescription("Generations by how they ended."))
	t.repairs, errs[6] = t.meter.Int64Counter("querybridge.model.repairs", metric.WithUnit("{repair}"),
		metric.WithDescription("Model answers sent back because they were not valid."))
	t.refusals, errs[7] = t.meter.Int64Counter("querybridge.limit.refusals", metric.WithUnit("{request}"),
		metric.WithDescription("Requests refused by a rate or concurrency limit."))
	return t, errors.Join(errs[:]...)
}

// Close exports what is left, for at most a few seconds.
func (t *Telemetry) Close() {
	if t == nil || t.close == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = t.close(ctx) // failures were logged by the exporters
}

// Span is one step in progress. A nil one does nothing.
type Span struct {
	t     *Telemetry
	ctx   context.Context
	span  trace.Span
	stage Stage
	start time.Time
}

// Start begins a step of the request in ctx.
func Start(ctx context.Context, s Stage) (context.Context, *Span) {
	r := requestFrom(ctx)
	if r == nil || r.t == nil {
		return ctx, nil
	}
	ctx, span := r.t.tracer.Start(ctx, string(s))
	return ctx, &Span{t: r.t, ctx: ctx, span: span, stage: s, start: time.Now()}
}

// Int adds a number to the span.
func (s *Span) Int(key string, n int64) {
	if s != nil {
		s.span.SetAttributes(attribute.Int64("querybridge."+key, n))
	}
}

// Name adds a name to the span. It must come from a fixed list in the code,
// never from a request or a model.
func (s *Span) Name(key, constant string) {
	if s != nil {
		s.span.SetAttributes(attribute.String("querybridge."+key, safeCode(constant)))
	}
}

// End finishes the step with the outcome of err.
func (s *Span) End(err error) { s.EndAs(Outcome(err)) }

// EndAs finishes the step with a given outcome code.
func (s *Span) EndAs(outcome string) {
	if s == nil {
		return
	}
	outcome = safeCode(outcome)
	s.span.SetAttributes(attribute.String("querybridge.outcome", outcome))
	if outcome != OutcomeOK {
		s.span.SetStatus(codes.Error, "")
	}
	s.span.End()
	// The metric must also count steps whose request was canceled.
	s.t.stages.Record(context.WithoutCancel(s.ctx), time.Since(s.start).Seconds(), metric.WithAttributes(
		attribute.String("stage", string(s.stage)), attribute.String("outcome", outcome)))
}

// Outcomes that are not codes of an error.
const (
	OutcomeOK       = "ok"
	outcomeCanceled = "canceled"
	outcomeTimeout  = "timeout"
	outcomeError    = "error"
)

// Outcome returns the code of err: what its Outcome method says, if it has
// one, and otherwise ok, canceled, timeout or error.
func Outcome(err error) string {
	var coded interface{ Outcome() string }
	switch {
	case err == nil:
		return OutcomeOK
	case errors.As(err, &coded):
		return safeCode(coded.Outcome())
	case errors.Is(err, context.Canceled):
		return outcomeCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return outcomeTimeout
	}
	return outcomeError
}

var codePattern = regexp.MustCompile(`^[a-z][a-z_]{0,39}$`)

// safeCode keeps text out that some error or adapter passes as a code.
func safeCode(s string) string {
	if codePattern.MatchString(s) {
		return s
	}
	return outcomeError
}

// Usage is what a model call consumed, as its provider reported it.
type Usage struct{ Input, Output, CacheRead, CacheWrite int64 }

// Tokens counts u for a provider and model, which must come from the
// gateway's configuration, not from an answer.
func Tokens(ctx context.Context, provider, model string, u Usage) {
	r := requestFrom(ctx)
	if r == nil || r.t == nil {
		return
	}
	for _, n := range []struct {
		kind  string
		count int64
	}{{"input", u.Input}, {"output", u.Output}, {"cache_read", u.CacheRead}, {"cache_write", u.CacheWrite}} {
		if n.count > 0 {
			r.t.tokens.Add(context.WithoutCancel(ctx), n.count, metric.WithAttributes(attribute.String("provider", provider),
				attribute.String("model", model), attribute.String("type", n.kind)))
		}
	}
}

// Generation counts a finished generation and its repairs.
func Generation(ctx context.Context, outcome string, repairs int) {
	r := requestFrom(ctx)
	if r == nil || r.t == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	r.t.generation.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", safeCode(outcome))))
	r.t.repairs.Add(ctx, int64(repairs))
}

// Refused counts a request that a limit refused. Both arguments are
// constants of the caller.
func Refused(ctx context.Context, limit, reason string) {
	if r := requestFrom(ctx); r != nil && r.t != nil {
		r.t.refusals.Add(ctx, 1, metric.WithAttributes(attribute.String("limit", limit), attribute.String("reason", reason)))
	}
}

// sampler decides per request, whatever the caller's trace context says: its
// sampled flag would let a client have everything recorded, or nothing. The
// choice is random and not derived from the trace ID, which the client also
// picks. Steps follow their request.
type sampler struct{ ratio float64 }

func (s sampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	parent := trace.SpanContextFromContext(p.ParentContext)
	sampled := parent.IsSampled()
	if !parent.IsValid() || parent.IsRemote() {
		sampled = rand.Float64() < s.ratio
	}
	if !sampled {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	return sdktrace.SamplingResult{Decision: sdktrace.RecordAndSample}
}

func (s sampler) Description() string { return fmt.Sprintf("querybridge{%g}", s.ratio) }

// newSampler interprets OTEL_TRACES_SAMPLER and OTEL_TRACES_SAMPLER_ARG. The
// parentbased_ forms mean the same as the others, see sampler.
func newSampler(name, arg string) (sampler, error) {
	switch strings.TrimPrefix(name, "parentbased_") {
	case "", "always_on":
		return sampler{1}, nil
	case "always_off":
		return sampler{0}, nil
	case "traceidratio":
		if arg == "" {
			return sampler{1}, nil
		}
		ratio, err := strconv.ParseFloat(arg, 64)
		if err != nil || !(ratio >= 0 && ratio <= 1) {
			return sampler{}, errors.New("OTEL_TRACES_SAMPLER_ARG: must be a number between 0 and 1")
		}
		return sampler{ratio}, nil
	}
	return sampler{}, errors.New("OTEL_TRACES_SAMPLER: must be always_on, always_off, traceidratio or one of these with parentbased_")
}
