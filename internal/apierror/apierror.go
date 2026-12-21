// Package apierror defines the gateway's typed API errors and the JSON error
// envelope. Codes are part of the public v1 contract (api/openapi.yaml):
// adding a code is backward compatible, renaming or removing one is not.
package apierror

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// Code is a stable, machine-readable error code.
type Code string

// Error codes. Keep in sync with components.schemas.ErrorCode in api/openapi.yaml
// (enforced by a contract test).
const (
	CodeInvalidRequest        Code = "invalid_request"
	CodeForbiddenField        Code = "forbidden_field"
	CodeUnauthenticated       Code = "unauthenticated"
	CodeInvalidPrincipal      Code = "invalid_principal"
	CodeTenantNotAllowed      Code = "tenant_not_allowed"
	CodeInsufficientScope     Code = "insufficient_scope"
	CodeNotFound              Code = "not_found"
	CodeMethodNotAllowed      Code = "method_not_allowed"
	CodeConflict              Code = "conflict"
	CodePayloadTooLarge       Code = "payload_too_large"
	CodeUnsupportedMediaType  Code = "unsupported_media_type"
	CodeUnsupportedAPIVersion Code = "unsupported_api_version"
	CodeExecutionDisabled     Code = "execution_disabled"
	CodeEngineUnavailable     Code = "engine_unavailable"
	CodeServiceUnavailable    Code = "service_unavailable"
	CodeInternal              Code = "internal_error"
	// Phase 03: schema discovery.
	CodeIntrospectionNotConfigured Code = "introspection_not_configured"
	CodeIntrospectionFailed        Code = "introspection_failed"
	// Phase 05: generate/validate need a registered schema; an engine that
	// produces IR failing validation is a gateway-side failure.
	CodeSchemaNotRegistered Code = "schema_not_registered"
	CodeGenerationFailed    Code = "generation_failed"
	// Phase 06: the model pipeline.
	CodeGenerationTimeout    Code = "generation_timeout"
	CodeQuestionUnsupported  Code = "question_unsupported"
	CodePromptBudgetExceeded Code = "prompt_budget_exceeded"
	// Phase 07: the search index.
	CodeEmbeddingFailed Code = "embedding_failed"
	// Phase 10: access policies.
	CodePolicyRequired      Code = "policy_required"
	CodeTenantScopeRequired Code = "tenant_scope_required"
	CodeInvalidQuery        Code = "invalid_query"
	CodePlanChanged         Code = "plan_changed"
	// Phase 11: execution.
	CodeExecutionBusy    Code = "execution_busy"
	CodeExecutionTimeout Code = "execution_timeout"
	CodeExecutionFailed  Code = "execution_failed"
	// Phase 13: analysis.
	CodeAnalysisDisabled Code = "analysis_disabled"
	// Phase 16: limits.
	CodeRateLimited    Code = "rate_limited"
	CodeGenerationBusy Code = "generation_busy"
)

// AllCodes lists every code the gateway can emit.
func AllCodes() []Code {
	return []Code{
		CodeInvalidRequest, CodeForbiddenField, CodeUnauthenticated, CodeInvalidPrincipal,
		CodeTenantNotAllowed, CodeInsufficientScope, CodeNotFound, CodeMethodNotAllowed,
		CodeConflict, CodePayloadTooLarge, CodeUnsupportedMediaType, CodeUnsupportedAPIVersion,
		CodeExecutionDisabled, CodeEngineUnavailable, CodeServiceUnavailable, CodeInternal,
		CodeIntrospectionNotConfigured, CodeIntrospectionFailed, CodeSchemaNotRegistered, CodeGenerationFailed,
		CodeGenerationTimeout, CodeQuestionUnsupported, CodePromptBudgetExceeded,
		CodeEmbeddingFailed, CodePolicyRequired, CodeTenantScopeRequired, CodeInvalidQuery, CodePlanChanged,
		CodeExecutionBusy, CodeExecutionTimeout, CodeExecutionFailed, CodeAnalysisDisabled,
		CodeRateLimited, CodeGenerationBusy,
	}
}

// Detail points at one offending input field.
type Detail struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// Error is a typed API error. Message must be safe to show to API callers:
// it must never include secrets, SQL, hostnames or internal error text.
type Error struct {
	Status  int
	Code    Code
	Message string
	Details []Detail
	// RetryAfter, when positive, is sent as the Retry-After header.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message) }

// Outcome is the code that telemetry records.
func (e *Error) Outcome() string { return string(e.Code) }

// Later returns e with a Retry-After of d, which must be positive.
func (e *Error) Later(d time.Duration) *Error {
	out := *e
	out.RetryAfter = d
	return &out
}

// New constructs an Error.
func New(status int, code Code, message string, details ...Detail) *Error {
	return &Error{Status: status, Code: code, Message: message, Details: details}
}

// Convenience constructors for common errors.
func Unauthenticated() *Error {
	return New(http.StatusUnauthorized, CodeUnauthenticated, "missing or invalid API key")
}

func InvalidRequest(message string, details ...Detail) *Error {
	return New(http.StatusBadRequest, CodeInvalidRequest, message, details...)
}

func NotFound(message string) *Error { return New(http.StatusNotFound, CodeNotFound, message) }

func Internal() *Error {
	return New(http.StatusInternalServerError, CodeInternal, "internal error")
}

// From returns the *Error in err, or what a caller may know of another
// error; never its text.
func From(err error) *Error {
	var apiErr *Error
	switch {
	case errors.As(err, &apiErr):
		return apiErr
	case errors.Is(err, context.Canceled): // nobody reads this answer
		return New(http.StatusServiceUnavailable, CodeServiceUnavailable, "the request was canceled")
	case unreachable(err):
		return New(http.StatusServiceUnavailable, CodeServiceUnavailable, "the metadata store does not answer").Later(time.Second)
	}
	return Internal()
}

// Envelope is the JSON error body.
type Envelope struct {
	Error Body `json:"error"`
}

// Body is the content of an error envelope.
type Body struct {
	Code      Code     `json:"code"`
	Message   string   `json:"message"`
	RequestID string   `json:"request_id"`
	Details   []Detail `json:"details,omitempty"`
}

// Resolve is From, and logs an error that is not an *Error.
func Resolve(r *http.Request, logger *slog.Logger, err error) *Error {
	var apiErr *Error
	if logger != nil && !errors.As(err, &apiErr) {
		level := slog.LevelError
		if errors.Is(err, context.Canceled) {
			level = slog.LevelInfo
		}
		logger.Log(r.Context(), level, "unhandled API error", "request_id", r.Header.Get("X-Request-Id"),
			"route", telemetry.Route(r.Context()), "error", telemetry.ErrText(err))
	}
	return From(err)
}

// unreachable reports whether err means that the metadata store cannot be
// used at the moment, rather than that something is wrong with a statement.
func unreachable(err error) bool {
	var ce *pgconn.ConnectError
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ce) || errors.As(err, &ne) {
		return true
	}
	var pe *pgconn.PgError
	// Connection exceptions, insufficient resources, shutting down or starting.
	return errors.As(err, &pe) && (strings.HasPrefix(pe.Code, "08") || strings.HasPrefix(pe.Code, "53") || strings.HasPrefix(pe.Code, "57P"))
}

// Write renders err as a JSON error response. Errors that are not *Error are
// logged server-side and rendered as a generic error, so internal details
// never reach the caller.
func Write(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	apiErr := Resolve(r, logger, err)
	telemetry.SetCode(r.Context(), string(apiErr.Code))
	if apiErr.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(apiErr.RetryAfter.Seconds()))))
	}
	if apiErr.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="querybridge"`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(apiErr.Status)
	_ = json.NewEncoder(w).Encode(Envelope{Error: Body{
		Code:      apiErr.Code,
		Message:   apiErr.Message,
		RequestID: r.Header.Get("X-Request-Id"),
		Details:   apiErr.Details,
	}})
}
