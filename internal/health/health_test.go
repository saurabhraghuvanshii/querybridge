package health

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ok(name string) Check {
	return CheckFunc{name, func(context.Context) error { return nil }}
}

func failing(name string, err error) Check {
	return CheckFunc{name, func(context.Context) error { return err }}
}

func blocking(name string) Check {
	return CheckFunc{name, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
}

func TestLiveness(t *testing.T) {
	h := NewHandler("svc", "v1", time.Second, nil)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := httptest.NewRecorder()
		h.Liveness(rec, httptest.NewRequest(method, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", method, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("%s: content-type %q", method, ct)
		}
		if method == http.MethodHead {
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD returned body")
			}
			continue
		}
		var body LivenessResponse
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body != (LivenessResponse{Status: StatusOK, Service: "svc", Version: "v1"}) {
			t.Fatalf("body %+v", body)
		}
	}
}

func TestReadiness(t *testing.T) {
	const leaky = "password authentication failed for user secret_user at 10.0.0.5"
	tests := []struct {
		name       string
		checks     []Check
		wantCode   int
		wantStatus string
		wantChecks map[string]string
	}{
		{"no checks fails closed", nil, 503, StatusNotReady, map[string]string{}},
		{"all ok", []Check{ok("a"), ok("b")}, 200, StatusReady, map[string]string{"a": CheckOK, "b": CheckOK}},
		{"one failing", []Check{ok("a"), failing("db", errors.New(leaky))}, 503, StatusNotReady,
			map[string]string{"a": CheckOK, "db": CheckFailed}},
		{"timeout", []Check{blocking("slow")}, 503, StatusNotReady, map[string]string{"slow": CheckTimeout}},
		{"panic contained", []Check{CheckFunc{"boom", func(context.Context) error { panic("x") }}}, 503, StatusNotReady,
			map[string]string{"boom": CheckFailed}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler("svc", "v1", 50*time.Millisecond, nil, tc.checks...)
			rec := httptest.NewRecorder()
			h.Readiness(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if rec.Code != tc.wantCode {
				t.Fatalf("code %d want %d", rec.Code, tc.wantCode)
			}
			raw := rec.Body.String()
			if strings.Contains(raw, "secret_user") || strings.Contains(raw, "10.0.0.5") {
				t.Fatalf("readiness body leaks error detail: %s", raw)
			}
			var body ReadinessResponse
			if err := json.Unmarshal([]byte(raw), &body); err != nil {
				t.Fatal(err)
			}
			if body.Status != tc.wantStatus || len(body.Checks) != len(tc.wantChecks) {
				t.Fatalf("body %+v", body)
			}
			for k, v := range tc.wantChecks {
				if body.Checks[k] != v {
					t.Fatalf("check %s = %q want %q", k, body.Checks[k], v)
				}
			}
		})
	}
}

func TestReadinessHonoursCallerCancellation(t *testing.T) {
	h := NewHandler("svc", "v1", time.Hour, nil, blocking("slow"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		_, ready := h.Evaluate(ctx)
		if ready {
			t.Error("cancelled probe reported ready")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readiness did not return after caller cancellation")
	}
}

func TestCheckNamesSorted(t *testing.T) {
	h := NewHandler("svc", "v1", time.Second, nil, ok("b"), ok("a"))
	if got := strings.Join(h.CheckNames(), ","); got != "a,b" {
		t.Fatalf("got %s", got)
	}
}
