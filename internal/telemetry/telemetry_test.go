package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const (
	traceID = "0af7651916cd43dd8448eb211c80319c"
	spanID  = "b7ad6b7169203331"
)

func recording(t *testing.T, ratio float64) (*Telemetry, *tracetest.InMemoryExporter, *sdkmetric.ManualReader) {
	t.Helper()
	exp, reader := tracetest.NewInMemoryExporter(), sdkmetric.NewManualReader()
	tel, err := NewWith(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp), sdktrace.WithSampler(sampler{ratio})),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	return tel, exp, reader
}

func serve(tel *Telemetry, h http.HandlerFunc, headers map[string]string) {
	r := httptest.NewRequest(http.MethodGet, "/v1/x", nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	tel.Middleware(h).ServeHTTP(httptest.NewRecorder(), r)
}

func TestCallerTraceContext(t *testing.T) {
	step := func(_ http.ResponseWriter, r *http.Request) { _, s := Start(r.Context(), StageLoad); s.End(nil) }
	tel, exp, _ := recording(t, 1)
	serve(tel, step, map[string]string{"traceparent": "00-" + traceID + "-" + spanID + "-00", "tracestate": "k=secret", "baggage": "k=secret"})
	spans := exp.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("%d spans: the caller's flag switched sampling off", len(spans))
	}
	root := spans[1]
	if root.SpanContext.TraceID().String() != traceID || root.Parent.SpanID().String() != spanID || spans[0].Parent.SpanID() != root.SpanContext.SpanID() {
		t.Errorf("not the caller's trace: %v %v", root.SpanContext, root.Parent)
	}
	if ts := root.SpanContext.TraceState().String() + root.Parent.TraceState().String(); ts != "" {
		t.Errorf("tracestate %q", ts)
	}

	tel, exp, _ = recording(t, 0)
	serve(tel, step, map[string]string{"traceparent": "00-" + traceID + "-" + spanID + "-01"})
	if n := len(exp.GetSpans()); n != 0 {
		t.Errorf("%d spans: the caller's flag switched sampling on", n)
	}
	// The same trace ID again and again does not repeat one decision.
	tel, exp, _ = recording(t, .5)
	for range 200 {
		serve(tel, func(http.ResponseWriter, *http.Request) {}, map[string]string{"traceparent": "00-" + traceID + "-" + spanID + "-01"})
	}
	if n := len(exp.GetSpans()); n < 50 || n > 150 {
		t.Errorf("%d of 200 sampled at 0.5", n)
	}
	tel, exp, _ = recording(t, 1)
	serve(tel, step, map[string]string{"traceparent": "00-secret-secret-01"})
	if s := exp.GetSpans(); len(s) != 2 || s[1].Parent.IsValid() {
		t.Error("malformed traceparent")
	}
}

func TestHostSpanIsTheParent(t *testing.T) {
	tel, exp, _ := recording(t, 1)
	host := sdktrace.NewTracerProvider()
	r := httptest.NewRequest(http.MethodGet, "/v1/x", nil)
	ctx, span := host.Tracer("host").Start(r.Context(), "host")
	r.Header.Set("traceparent", "00-"+traceID+"-"+spanID+"-01")
	tel.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), r.WithContext(ctx))
	if s := exp.GetSpans(); len(s) != 1 || s[0].Parent.SpanID() != span.SpanContext().SpanID() {
		t.Error("a host's own span is not the parent")
	}
}

func TestNamesAndCodes(t *testing.T) {
	tel, exp, _ := recording(t, 1)
	serve(tel, func(w http.ResponseWriter, r *http.Request) {
		SetRoute(r.Context(), "/v1/things/{id}")
		SetCode(r.Context(), "Not A Code: secret")
		_, s := Start(r.Context(), StageModel)
		s.EndAs("text of a model")
		_, s = Start(r.Context(), StageModel)
		s.End(fmt.Errorf("wrapped: %w", context.DeadlineExceeded))
		_, s = Start(r.Context(), StageTool)
		s.Name("tool", "text of a caller")
		s.End(nil)
		w.WriteHeader(http.StatusTeapot)
	}, nil)
	raw, _ := json.Marshal(exp.GetSpans())
	if bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("text of")) {
		t.Errorf("%s", raw)
	}
	spans := exp.GetSpans()
	if spans[3].Name != "GET /v1/things/{id}" || spans[1].Attributes[0].Value.AsString() != "timeout" || spans[0].Attributes[0].Value.AsString() != "error" {
		t.Errorf("%+v", spans)
	}
	if Method("SECRET") != "_OTHER" || Route(context.Background()) != RouteUnmatched {
		t.Error("caller's text as method or route")
	}
}

func TestPanicIsRecorded(t *testing.T) {
	tel, exp, _ := recording(t, 1)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		serve(tel, func(http.ResponseWriter, *http.Request) { panic("secret") }, nil)
	}()
	s := exp.GetSpans()
	if len(s) != 1 || s[0].Status.Code.String() != "Error" || s[0].Status.Description != "" || len(s[0].Events) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestOffDoesNothing(t *testing.T) {
	var tel *Telemetry
	h := tel.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx, s := Start(r.Context(), StageLoad)
		s.Int("n", 1)
		s.End(errors.New("x"))
		Tokens(ctx, "p", "m", Usage{Input: 1})
		Generation(ctx, "ok", 1)
		Refused(ctx, "a", "b")
		if trace.SpanContextFromContext(ctx).IsValid() {
			t.Error("a span without telemetry")
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if err := tel.Observe(Sources{}); err != nil {
		t.Error(err)
	}
	tel.Close()
}

func TestLogger(t *testing.T) {
	var buf bytes.Buffer
	log := Logger(slog.New(slog.NewJSONHandler(&buf, nil)))
	if Logger(log) != log {
		t.Error("wrapped twice")
	}
	tel, _, _ := recording(t, 1)
	ctx := NewRequest(context.Background(), "req-1")
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	tel.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		log.With("subject", "secret").InfoContext(r.Context(), "in", "tenant", "secret", "path", "secret", "kept", 1)
		log.InfoContext(r.Context(), "own", "request_id", "req-1")
	})).ServeHTTP(httptest.NewRecorder(), r)
	log.InfoContext(ctx, "after")
	log.Info("no request")
	out := buf.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if strings.Contains(out, "secret") || !strings.Contains(out, `"kept":1`) {
		t.Error(out)
	}
	for i, l := range lines[:3] {
		if strings.Count(l, `"request_id":"req-1"`) != 1 || strings.Count(l, `"trace_id":"`) != 1 || strings.Count(l, `"span_id":"`) != 1 {
			t.Errorf("line %d: %s", i, l)
		}
	}
	if strings.Contains(lines[3], "_id") {
		t.Error(lines[3])
	}
}

func TestErrText(t *testing.T) {
	if got := ErrText(fmt.Errorf("store: %w", &pgconn.PgError{Code: "23505", Message: "duplicate key", Detail: "Key (name)=(secret)"})); got != "store: database error (SQLSTATE 23505)" {
		t.Error(got)
	}
	_, err := pgconn.Connect(context.Background(), "postgres://secretuser:secretpw@127.0.0.1:1/secretdb?connect_timeout=1")
	if got := ErrText(fmt.Errorf("open: %w", err)); strings.Contains(got, "secret") || got != "open: cannot connect to the database" {
		t.Error(got)
	}
	_, err = pgconn.ParseConfig("postgres://secretuser:secretpw@h:notaport/db")
	if got := ErrText(err); strings.Contains(got, "secret") {
		t.Error(got)
	}
	err = fmt.Errorf("embed: %w", &url.Error{Op: "Post", URL: "http://secret/", Err: errors.New("connection refused")})
	if got := ErrText(err); got != "embed: request failed: connection refused" {
		t.Error(got)
	}
	if ErrText(nil) != "" || ErrText(errors.New("plain")) != "plain" {
		t.Error("plain errors")
	}
}

// TestExport sends to a real collector endpoint and checks that nothing is
// registered globally.
func TestExport(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got[r.URL.Path] += string(body)
	}))
	defer srv.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	t.Setenv("OTEL_SERVICE_NAME", "renamed-gateway")
	before := otel.GetTracerProvider()
	tel, err := New(context.Background(), "querybridge-gateway", "test", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	serve(tel, func(_ http.ResponseWriter, r *http.Request) { _, s := Start(r.Context(), StageLoad); s.End(nil) }, nil)
	tel.Close()
	if otel.GetTracerProvider() != before {
		t.Error("replaced the process's tracer provider")
	}
	if !strings.Contains(got["/v1/traces"], "renamed-gateway") || !strings.Contains(got["/v1/traces"], "load") ||
		!strings.Contains(got["/v1/metrics"], "querybridge.stage.duration") {
		t.Errorf("exported to %d endpoints", len(got))
	}
}

func TestExportFailureIsLoggedWithoutURL(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://user:secret@127.0.0.1:1/secret-path")
	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "100")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	var buf bytes.Buffer
	tel, err := New(context.Background(), "s", "v", slog.New(slog.NewTextHandler(&buf, nil)))
	if err != nil {
		t.Fatal(err)
	}
	serve(tel, func(http.ResponseWriter, *http.Request) {}, nil)
	tel.Close()
	if !strings.Contains(buf.String(), "telemetry export failed") || strings.Contains(buf.String(), "secret") {
		t.Error(buf.String())
	}
}

func TestEnvironment(t *testing.T) {
	for _, tc := range []struct {
		env     map[string]string
		on      bool
		wantErr string
	}{
		{map[string]string{}, true, ""},
		{map[string]string{"OTEL_SDK_DISABLED": "true"}, false, ""},
		{map[string]string{"OTEL_TRACES_EXPORTER": "none", "OTEL_METRICS_EXPORTER": "none"}, false, ""},
		{map[string]string{"OTEL_TRACES_EXPORTER": "zipkin"}, false, "OTEL_TRACES_EXPORTER"},
		{map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}, false, "OTEL_EXPORTER_OTLP_PROTOCOL"},
		{map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"}, true, ""},
		{map[string]string{"OTEL_TRACES_SAMPLER": "parentbased_traceidratio", "OTEL_TRACES_SAMPLER_ARG": "0.1"}, true, ""},
		{map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "NaN"}, false, "OTEL_TRACES_SAMPLER_ARG"},
		{map[string]string{"OTEL_TRACES_SAMPLER": "jaeger_remote"}, false, "OTEL_TRACES_SAMPLER"},
	} {
		t.Run(fmt.Sprint(tc.env), func(t *testing.T) {
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
			t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "50")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			tel, err := New(context.Background(), "s", "v", slog.New(slog.DiscardHandler))
			if (tel != nil) != tc.on || (tc.wantErr == "") != (err == nil) || (err != nil && !strings.HasPrefix(err.Error(), tc.wantErr+":")) {
				t.Errorf("telemetry %v, err %v", tel != nil, err)
			}
			tel.Close()
		})
	}
}

func TestObserve(t *testing.T) {
	tel, _, reader := recording(t, 1)
	err := tel.Observe(Sources{
		Pools:    map[string]func() PoolStats{"metadata": func() PoolStats { return PoolStats{InUse: 3, Idle: 1, Max: 4, Waits: 7, WaitSeconds: 1.5} }},
		Limits:   map[string]func() (int, int){"generation": func() (int, int) { return 2, 32 }},
		Circuits: map[string]func() int{"model": func() int { return 2 }},
	})
	if err != nil {
		t.Fatal(err)
	}
	var out metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	for _, want := range []string{"querybridge.db.connections", "querybridge.db.connections.max", "querybridge.db.waits", "querybridge.db.wait.duration",
		"querybridge.limit.in_use", "querybridge.limit.max", "querybridge.circuit.state", "go.memory.used", "go.goroutine.count"} {
		if !bytes.Contains(raw, []byte(`"`+want+`"`)) {
			t.Errorf("missing %s", want)
		}
	}
	if !bytes.Contains(raw, []byte("metadata")) || !bytes.Contains(raw, []byte(`"Value":1.5`)) {
		t.Errorf("%s", raw)
	}
}
