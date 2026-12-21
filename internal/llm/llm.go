// Package llm is the gateway's model-provider abstraction. A Provider sends
// one chat request (a stable system prompt plus alternating user/assistant
// turns) and returns the model's text. Providers classify every failure as
// a typed *Error so the intent pipeline can decide, without knowing the
// vendor, whether to retry, fail with a timeout or fail closed.
//
// Nothing here interprets model output: the text a Provider returns is
// untrusted and is parsed and validated by internal/intent.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Role of a conversation turn.
type Role string

// Roles.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one conversation turn.
type Message struct {
	Role Role
	Text string
}

// Request is one completion request.
type Request struct {
	// System is the stable prompt prefix (instructions and schema). It is
	// identical for every request against the same schema, so providers can
	// cache it.
	System string
	// Messages alternate user/assistant and end with a user turn.
	Messages []Message
	// OutputSchema, when set, is a JSON schema the response text must
	// follow. Providers that support constrained decoding enforce it; the
	// caller validates the text regardless.
	OutputSchema json.RawMessage
	// MaxTokens caps the response length.
	MaxTokens int
}

// Usage reports token counts, when the provider knows them.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// Response is a successful completion.
type Response struct {
	Text string
	// Model is the model that produced Text (it can differ from the
	// configured one when the provider served a fallback).
	Model string
	Usage Usage
}

// Provider sends completion requests to one model.
type Provider interface {
	// Name identifies the provider ("anthropic", "fake").
	Name() string
	// Model is the configured model ID.
	Model() string
	// External reports whether requests leave the gateway's host. The
	// schema is sent in every request, so external providers need explicit
	// operator approval (QB_LLM_ALLOW_EXTERNAL).
	External() bool
	// Complete sends req. It must honour ctx and return *Error for every
	// failure.
	Complete(ctx context.Context, req Request) (Response, error)
}

// Kind classifies a provider failure.
type Kind string

// Failure kinds.
const (
	// KindRateLimited: the provider throttled the request (HTTP 429).
	KindRateLimited Kind = "rate_limited"
	// KindUnavailable: transient provider or network failure (5xx,
	// overloaded, connection error).
	KindUnavailable Kind = "unavailable"
	// KindTimeout: the request deadline passed.
	KindTimeout Kind = "timeout"
	// KindCanceled: the caller canceled the request.
	KindCanceled Kind = "canceled"
	// KindRefused: the model or provider declined to answer.
	KindRefused Kind = "refused"
	// KindTruncated: the response hit the token limit.
	KindTruncated Kind = "truncated"
	// KindMisconfigured: the request cannot succeed as configured (bad
	// credentials, unknown model, rejected request).
	KindMisconfigured Kind = "misconfigured"
	// KindBudget: the Meter of the context has no tokens left.
	KindBudget Kind = "budget"
	// KindCircuitOpen: the provider was not called, because calls before
	// failed (package breaker). RetryAfter says when to try again.
	KindCircuitOpen Kind = "circuit_open"
)

// Error is a classified provider failure. Its message never contains the
// prompt, the response or credentials.
type Error struct {
	Kind Kind
	// Status is the provider's HTTP status, when there was one.
	Status int
	// RetryAfter is the provider's requested wait, when it sent one.
	RetryAfter time.Duration
	// Err is the underlying error (for logs; may be nil).
	Err error
}

func (e *Error) Error() string {
	msg := "llm: " + string(e.Kind)
	if e.Status != 0 {
		msg += fmt.Sprintf(" (HTTP %d)", e.Status)
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Err }

// Outcome is the code that telemetry records.
func (e *Error) Outcome() string { return string(e.Kind) }

// Retryable reports whether the same request may succeed if sent again.
func (e *Error) Retryable() bool {
	switch e.Kind {
	case KindRateLimited, KindUnavailable, KindTimeout:
		return true
	}
	return false
}

// AsError classifies err: a *Error is returned as is, context errors map to
// KindTimeout / KindCanceled and anything else to KindUnavailable.
func AsError(err error) *Error {
	if le, ok := errors.AsType[*Error](err); ok {
		return le
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Kind: KindTimeout, Err: err}
	case errors.Is(err, context.Canceled):
		return &Error{Kind: KindCanceled, Err: err}
	}
	return &Error{Kind: KindUnavailable, Err: err}
}
