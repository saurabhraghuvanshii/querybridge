// Package apierror defines the gateway's typed API errors and the JSON error
// envelope. Codes are part of the public v1 contract (api/openapi.yaml):
// adding a code is backward compatible, renaming or removing one is not.
package apierror

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
}

func (e *Error) Error() string { return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message) }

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

// From returns the *Error in err. Anything else is an internal error, whose
// text callers must not see.
func From(err error) *Error {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr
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

// Write renders err as a JSON error response. Errors that are not *Error are
// logged server-side and rendered as a generic internal error, so internal
// details never reach the caller.
func Write(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		if logger != nil {
			logger.Error("unhandled API error", "request_id", r.Header.Get("X-Request-Id"),
				"path", r.URL.Path, "error", err.Error())
		}
		apiErr = Internal()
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
