package telemetry

import (
	"context"
	"net/http"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// request is what is known about an HTTP request. It is filled in on the way
// in and read by the log handler and on the way out.
type request struct {
	id    string
	route string
	code  string // of an error answer
	span  trace.SpanContext
	t     *Telemetry
}

type requestKey struct{}

func requestFrom(ctx context.Context) *request {
	r, _ := ctx.Value(requestKey{}).(*request)
	return r
}

// NewRequest puts a request with a correlation ID into ctx.
func NewRequest(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, &request{id: id})
}

// RouteUnmatched is the route of a request to an unknown path. The path is
// text of the caller and is not recorded.
const RouteUnmatched = "unmatched"

// SetRoute records the pattern that matched, not the path.
func SetRoute(ctx context.Context, pattern string) {
	if r := requestFrom(ctx); r != nil {
		r.route = pattern
	}
}

// Route returns the recorded pattern.
func Route(ctx context.Context) string {
	if r := requestFrom(ctx); r != nil && r.route != "" {
		return r.route
	}
	return RouteUnmatched
}

// SetCode records the API error code of the answer.
func SetCode(ctx context.Context, code string) {
	if r := requestFrom(ctx); r != nil {
		r.code = safeCode(code)
	}
}

var methods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions}

// Method returns m if HTTP defines it. Others are text of the caller.
func Method(m string) string {
	if slices.Contains(methods, m) {
		return m
	}
	return "_OTHER"
}

type recorder struct {
	http.ResponseWriter
	status int
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *recorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *recorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Middleware records every request to next as a span and in the metrics, and
// makes Start work below it. Of the caller's trace context only the IDs are
// used: tracestate and baggage are free text, and see sampler for the flags.
func (t *Telemetry) Middleware(next http.Handler) http.Handler {
	if t == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		ctx := hr.Context()
		r := requestFrom(ctx)
		if r == nil {
			ctx = NewRequest(ctx, "")
			r = requestFrom(ctx)
		}
		r.t = t
		// A host that embeds the gateway may already have a span here.
		if !trace.SpanContextFromContext(ctx).IsValid() {
			remote := trace.SpanContextFromContext(propagation.TraceContext{}.Extract(context.Background(),
				propagation.MapCarrier{"traceparent": hr.Header.Get("traceparent")}))
			ctx = trace.ContextWithRemoteSpanContext(ctx, remote)
		}
		method := Method(hr.Method)
		ctx, span := t.tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer))
		r.span = span.SpanContext()
		start := time.Now()
		t.active.Add(ctx, 1)
		rec, returned := &recorder{ResponseWriter: w, status: http.StatusOK}, false
		defer func() {
			if !returned { // a panic, which becomes a 500 further out
				rec.status = http.StatusInternalServerError
			}
			done := context.WithoutCancel(ctx)
			route := Route(ctx)
			t.active.Add(done, -1)
			attrs := []attribute.KeyValue{attribute.String("http.request.method", method), attribute.String("http.route", route),
				attribute.Int("http.response.status_code", rec.status)}
			t.requests.Record(done, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
			if r.code != "" {
				code := attribute.String("error.type", r.code)
				t.errors.Add(done, 1, metric.WithAttributes(attribute.String("http.route", route), code))
				attrs = append(attrs, code)
			}
			span.SetName(method + " " + route)
			span.SetAttributes(attrs...)
			if rec.status >= http.StatusInternalServerError {
				span.SetStatus(codes.Error, "")
			}
			span.End()
		}()
		next.ServeHTTP(rec, hr.WithContext(ctx))
		returned = true
	})
}
