// Package health implements liveness and readiness endpoints.
//
// Liveness (/healthz) reports only that the process is serving HTTP. It has no
// dependencies so orchestrators do not restart a healthy process because a
// downstream dependency is briefly unavailable.
//
// Readiness (/readyz) runs every registered Check with a per-request deadline
// and fails closed: no checks, a failing check, or a timeout yields 503.
// Check error details are logged server-side but never returned to callers,
// because they can contain hostnames, usernames or driver internals.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// Status strings are part of the public HTTP contract.
const (
	StatusOK       = "ok"
	StatusReady    = "ready"
	StatusNotReady = "not_ready"
	CheckOK        = "ok"
	CheckFailed    = "unavailable"
	CheckTimeout   = "timeout"
)

// Check probes one dependency. Implementations must honour ctx cancellation.
type Check interface {
	Name() string
	Check(ctx context.Context) error
}

// CheckFunc adapts a function to the Check interface.
type CheckFunc struct {
	CheckName string
	Fn        func(ctx context.Context) error
}

// Name implements Check.
func (c CheckFunc) Name() string { return c.CheckName }

// Check implements Check.
func (c CheckFunc) Check(ctx context.Context) error { return c.Fn(ctx) }

// LivenessResponse is the /healthz body.
type LivenessResponse struct {
	Status  string `json:"status"`
	Service string `json:"service"`
	Version string `json:"version"`
}

// ReadinessResponse is the /readyz body.
type ReadinessResponse struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

// Handler serves health endpoints.
type Handler struct {
	service string
	version string
	timeout time.Duration
	checks  []Check
	logger  *slog.Logger
}

// NewHandler constructs a Handler. timeout bounds the whole readiness probe.
func NewHandler(service, version string, timeout time.Duration, logger *slog.Logger, checks ...Check) *Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Handler{service: service, version: version, timeout: timeout, checks: checks, logger: logger}
}

// Liveness handles GET/HEAD /healthz.
func (h *Handler) Liveness(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, LivenessResponse{Status: StatusOK, Service: h.service, Version: h.version})
}

// Readiness handles GET/HEAD /readyz.
func (h *Handler) Readiness(w http.ResponseWriter, r *http.Request) {
	resp, ready := h.Evaluate(r.Context())
	code := http.StatusOK
	if !ready {
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, r, code, resp)
}

// Evaluate runs all checks concurrently under one deadline.
func (h *Handler) Evaluate(parent context.Context) (ReadinessResponse, bool) {
	resp := ReadinessResponse{Status: StatusNotReady, Checks: map[string]string{}}
	if len(h.checks) == 0 {
		// Fail closed: a gateway with no declared dependencies is misconfigured.
		return resp, false
	}

	ctx, cancel := context.WithTimeout(parent, h.timeout)
	defer cancel()

	type result struct {
		name   string
		status string
	}
	results := make(chan result, len(h.checks))
	var wg sync.WaitGroup
	for _, c := range h.checks {
		wg.Add(1)
		go func(c Check) {
			defer wg.Done()
			results <- result{c.Name(), h.run(ctx, c)}
		}(c)
	}
	wg.Wait()
	close(results)

	ready := true
	for r := range results {
		resp.Checks[r.name] = r.status
		if r.status != CheckOK {
			ready = false
		}
	}
	if ready {
		resp.Status = StatusReady
	}
	return resp, ready
}

func (h *Handler) run(ctx context.Context, c Check) (status string) {
	defer func() {
		if rec := recover(); rec != nil {
			h.logger.ErrorContext(ctx, "readiness check panicked", "check", c.Name())
			status = CheckFailed
		}
	}()
	err := c.Check(ctx)
	switch {
	case err == nil:
		return CheckOK
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		h.logger.WarnContext(ctx, "readiness check timed out", "check", c.Name())
		return CheckTimeout
	default:
		h.logger.WarnContext(ctx, "readiness check failed", "check", c.Name(), "error", telemetry.ErrText(err))
		return CheckFailed
	}
}

// CheckNames returns registered check names in sorted order (for logs/tests).
func (h *Handler) CheckNames() []string {
	names := make([]string, 0, len(h.checks))
	for _, c := range h.checks {
		names = append(names, c.Name())
	}
	sort.Strings(names)
	return names
}

func writeJSON(w http.ResponseWriter, r *http.Request, code int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}
