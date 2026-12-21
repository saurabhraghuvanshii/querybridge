package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// fakeAPI is a local stand-in for the Messages API. No test talks to the
// real API.
func fakeAPI(t *testing.T, handle func(w http.ResponseWriter, body map[string]any, r *http.Request)) (*Provider, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path = %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		handle(w, body, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ANTHROPIC_API_KEY", "")
	return New(Config{Model: "claude-opus-5-5", MaxTokens: 1000, Effort: "medium", BaseURL: srv.URL, APIKey: "test-key"}), &n
}

func message(stop, text string) string {
	b, _ := json.Marshal(map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5",
		"content":     []any{map[string]any{"type": "text", "text": text}},
		"stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 120, "output_tokens": 30, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 0},
	})
	return string(b)
}

var testReq = llm.Request{
	System: "SYSTEM PROMPT",
	Messages: []llm.Message{
		{Role: llm.RoleUser, Text: "q1"}, {Role: llm.RoleAssistant, Text: "a1"}, {Role: llm.RoleUser, Text: "fix it"},
	},
	OutputSchema: json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"}},"required":["kind"],"additionalProperties":false}`),
	MaxTokens:    1000,
}

func TestRequestShape(t *testing.T) {
	p, _ := fakeAPI(t, func(w http.ResponseWriter, body map[string]any, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		if !strings.Contains(r.Header.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
			t.Errorf("anthropic-beta = %q", r.Header.Get("Anthropic-Beta"))
		}
		if body["model"] != "claude-opus-5-5" || body["max_tokens"] != float64(1000) || body["fallbacks"] != "default" {
			t.Errorf("body = %v", body)
		}
		if _, ok := body["thinking"]; ok {
			t.Error("thinking must be left to the model default")
		}
		sys := body["system"].([]any)[0].(map[string]any)
		if sys["text"] != "SYSTEM PROMPT" || sys["cache_control"].(map[string]any)["type"] != "ephemeral" {
			t.Errorf("system = %v", sys)
		}
		oc := body["output_config"].(map[string]any)
		format := oc["format"].(map[string]any)
		if oc["effort"] != "medium" || format["type"] != "json_schema" || format["schema"].(map[string]any)["additionalProperties"] != false {
			t.Errorf("output_config = %v", oc)
		}
		msgs := body["messages"].([]any)
		roles := []string{}
		for _, m := range msgs {
			roles = append(roles, m.(map[string]any)["role"].(string))
		}
		if strings.Join(roles, ",") != "user,assistant,user" {
			t.Errorf("roles = %v", roles)
		}
		_, _ = io.WriteString(w, message("end_turn", `{"kind":"query"}`))
	})
	resp, err := p.Complete(context.Background(), testReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"kind":"query"}` || resp.Model != "claude-opus-5-5" || resp.Usage.InputTokens != 120 || resp.Usage.CacheReadTokens != 100 {
		t.Fatalf("resp = %+v", resp)
	}
	if p.Name() != "anthropic" || !p.External() {
		t.Fatal("provider identity")
	}
}

func TestStopReasons(t *testing.T) {
	for stop, kind := range map[string]llm.Kind{"refusal": llm.KindRefused, "max_tokens": llm.KindTruncated} {
		t.Run(stop, func(t *testing.T) {
			p, _ := fakeAPI(t, func(w http.ResponseWriter, _ map[string]any, _ *http.Request) {
				_, _ = io.WriteString(w, message(stop, `{"kind":`))
			})
			_, err := p.Complete(context.Background(), testReq)
			if le, ok := errors.AsType[*llm.Error](err); !ok || le.Kind != kind {
				t.Fatalf("err = %v, want %s", err, kind)
			}
		})
	}
}

func TestHTTPErrorsAreClassifiedAndNotRetried(t *testing.T) {
	cases := []struct {
		status     int
		retryAfter string
		kind       llm.Kind
		wait       time.Duration
	}{
		{429, "7", llm.KindRateLimited, 7 * time.Second},
		{529, "", llm.KindUnavailable, 0},
		{500, "", llm.KindUnavailable, 0},
		{408, "", llm.KindTimeout, 0},
		{401, "", llm.KindMisconfigured, 0},
		{404, "", llm.KindMisconfigured, 0},
		{400, "", llm.KindMisconfigured, 0},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			p, n := fakeAPI(t, func(w http.ResponseWriter, _ map[string]any, _ *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"secret detail sk-ant-xyz"}}`)
			})
			_, err := p.Complete(context.Background(), testReq)
			le, ok := errors.AsType[*llm.Error](err)
			if !ok || le.Kind != tc.kind || le.Status != tc.status || le.RetryAfter != tc.wait {
				t.Fatalf("err = %#v", err)
			}
			if n.Load() != 1 {
				t.Fatalf("SDK retried: %d requests", n.Load())
			}
			if strings.Contains(le.Error(), "sk-ant") || strings.Contains(le.Error(), "secret detail") {
				t.Fatalf("provider message leaked into the error: %s", le.Error())
			}
		})
	}
}

func TestContextDeadline(t *testing.T) {
	p, _ := fakeAPI(t, func(w http.ResponseWriter, _ map[string]any, r *http.Request) {
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := p.Complete(ctx, testReq)
	if le, ok := errors.AsType[*llm.Error](err); !ok || le.Kind != llm.KindTimeout {
		t.Fatalf("err = %v", err)
	}
}

func TestConnectionFailureIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	p := New(Config{BaseURL: url, APIKey: "k", MaxTokens: 10})
	_, err := p.Complete(context.Background(), testReq)
	if le, ok := errors.AsType[*llm.Error](err); !ok || le.Kind != llm.KindUnavailable {
		t.Fatalf("err = %v", err)
	}
	if p.Model() != DefaultModel {
		t.Fatalf("default model = %s", p.Model())
	}
}

func TestBadOutputSchemaIsMisconfigured(t *testing.T) {
	p, n := fakeAPI(t, func(http.ResponseWriter, map[string]any, *http.Request) {})
	req := testReq
	req.OutputSchema = json.RawMessage(`[`)
	_, err := p.Complete(context.Background(), req)
	if le, ok := errors.AsType[*llm.Error](err); !ok || le.Kind != llm.KindMisconfigured || n.Load() != 0 {
		t.Fatalf("err = %v, requests = %d", err, n.Load())
	}
}

func TestRetryAfterParsing(t *testing.T) {
	for in, want := range map[string]time.Duration{"2": 2 * time.Second, "0.5": 500 * time.Millisecond, "": 0, "-1": 0, "soon": 0, "99999": 0} {
		if got := retryAfter(in); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestNoTracingOfItsOwn: the SDK would trace through a host's OpenTelemetry
// setup, and can be told by a variable to record prompts.
func TestNoTracingOfItsOwn(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	before, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(before); otel.SetTextMapPropagator(prop) })
	t.Setenv("ANTHROPIC_OPEN_TELEMETRY", "true")
	t.Setenv("ANTHROPIC_OPEN_TELEMETRY_TRACES_CONTENT_MODE", "content")
	p, _ := fakeAPI(t, func(w http.ResponseWriter, _ map[string]any, r *http.Request) {
		if r.Header.Get("Traceparent") != "" {
			t.Error("the trace context was sent to the provider")
		}
		_, _ = io.WriteString(w, message("end_turn", `{"kind":"query"}`))
	})
	ctx, span := tp.Tracer("host").Start(context.Background(), "host")
	if _, err := p.Complete(ctx, testReq); err != nil {
		t.Fatal(err)
	}
	span.End()
	if s := exp.GetSpans(); len(s) != 1 {
		t.Errorf("%d spans, want only the host's", len(s))
	}
}
