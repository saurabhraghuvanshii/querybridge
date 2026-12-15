package httpserver

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/health"
)

func newTestServer(t *testing.T, checks ...health.Check) (*httptest.Server, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	h := health.NewHandler("querybridge-gateway", "test", time.Second, logger, checks...)
	srv := httptest.NewServer(NewHandler(h, nil, logger))
	t.Cleanup(srv.Close)
	return srv, &logs
}

func do(t *testing.T, method, url string, hdr map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestRoutes(t *testing.T) {
	okCheck := health.CheckFunc{CheckName: "metadata_store", Fn: func(context.Context) error { return nil }}
	srv, _ := newTestServer(t, okCheck)
	tests := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/healthz", 200},
		{http.MethodHead, "/healthz", 200},
		{http.MethodGet, "/readyz", 200},
		{http.MethodPost, "/healthz", 405},
		{http.MethodDelete, "/readyz", 405},
		{http.MethodGet, "/nope", 404},
		{http.MethodGet, "/healthz/extra", 404},
	}
	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp := do(t, tc.method, srv.URL+tc.path, nil)
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d want %d", resp.StatusCode, tc.want)
			}
			for _, h := range []string{"X-Content-Type-Options", "Cache-Control", "Content-Security-Policy", RequestIDHeader} {
				if resp.Header.Get(h) == "" {
					t.Errorf("missing header %s", h)
				}
			}
		})
	}
}

func TestReadyzNotConfiguredFailsClosed(t *testing.T) {
	srv, _ := newTestServer(t, health.CheckFunc{CheckName: "metadata_store",
		Fn: func(context.Context) error { return context.Canceled }})
	if resp := do(t, http.MethodGet, srv.URL+"/readyz", nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestRequestID(t *testing.T) {
	srv, logs := newTestServer(t)
	tests := []struct {
		name, in string
		keep     bool
	}{
		{"valid preserved", "abc-123_x.y", true},
		{"missing generated", "", false},
		{"log injection replaced", `evil" "admin":true`, false},
		{"too long replaced", strings.Repeat("a", 65), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tc.in != "" {
				hdr[RequestIDHeader] = tc.in
			}
			got := do(t, http.MethodGet, srv.URL+"/healthz?token=secret-q", hdr).Header.Get(RequestIDHeader)
			if tc.keep && got != tc.in {
				t.Fatalf("id %q not preserved, got %q", tc.in, got)
			}
			if !tc.keep && (got == tc.in || !validRequestID.MatchString(got)) {
				t.Fatalf("id not replaced safely: %q", got)
			}
		})
	}
	if strings.Contains(logs.String(), "secret-q") {
		t.Fatal("access log contains query string")
	}
	if strings.Contains(logs.String(), `"admin":true`) {
		t.Fatal("access log contains injected content")
	}
}

func TestRecovererReturns500(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	h := requestID(recoverer(logger, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("sensitive panic detail")
	})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type %q", ct)
	}
	if strings.TrimSpace(rec.Body.String()) != `{"error":"internal_error"}` {
		t.Fatalf("body %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sensitive") || strings.Contains(logs.String(), "sensitive") {
		t.Fatal("panic detail leaked")
	}
}

func TestNewServerTimeouts(t *testing.T) {
	s := NewServer("127.0.0.1:0", http.NotFoundHandler(), 3*time.Second, slog.New(slog.DiscardHandler))
	if s.ReadHeaderTimeout != 3*time.Second || s.ReadTimeout == 0 || s.WriteTimeout == 0 ||
		s.IdleTimeout == 0 || s.MaxHeaderBytes != MaxHeaderBytes {
		t.Fatalf("server timeouts not set: %+v", s)
	}
}
