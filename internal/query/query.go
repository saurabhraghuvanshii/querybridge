// Package query defines the generate/validate/execute contract types and the
// Engine interface behind them. The real pipeline (retrieval, LLM, IR
// validation, policy, compilation) is built in phases 04-12; until then the
// gateway uses either UnavailableEngine (default, fails closed) or
// FakeEngine (explicitly opted into, every response marked simulated).
package query

import (
	"context"
	"encoding/json"

	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
)

// IRDraftVersion identifies the provisional IR envelope. The IR body schema
// is designed in phase 04; until then only the version field is contractual.
const IRDraftVersion = "qb.ir/v0-draft"

// Limits on question input.
const (
	MaxQuestionChars = 2000
	MaxRowsLimit     = 1000
)

// GenerateRequest is the POST /v1/queries/generate body.
type GenerateRequest struct {
	DatasourceID string           `json:"datasource_id"`
	Question     string           `json:"question"`
	Options      *GenerateOptions `json:"options,omitempty"`
}

// GenerateOptions tunes generation.
type GenerateOptions struct {
	MaxRows *int `json:"max_rows,omitempty"`
}

// Status of a generate response.
const (
	StatusOK                  = "ok"
	StatusClarificationNeeded = "clarification_needed"
)

// GenerateResponse is returned by generate. Exactly one of (IR+Query) or
// Clarification is set, according to Status.
type GenerateResponse struct {
	Status        string          `json:"status"`
	Mode          string          `json:"mode"`
	DatasourceID  string          `json:"datasource_id"`
	Engine        string          `json:"engine"`
	Simulated     bool            `json:"simulated"`
	IR            json.RawMessage `json:"ir,omitempty"`
	Query         *CompiledQuery  `json:"query,omitempty"`
	Clarification *Clarification  `json:"clarification,omitempty"`
	Warnings      []Warning       `json:"warnings"`
}

// CompiledQuery is a parameterized query preview. Values never appear in
// Text; they are only in Parameters.
type CompiledQuery struct {
	Dialect    string      `json:"dialect"`
	Text       string      `json:"text"`
	Parameters []Parameter `json:"parameters"`
}

// Parameter is one positional bind parameter ($1, $2, ...).
type Parameter struct {
	Position int    `json:"position"`
	Type     string `json:"type"`
	Value    any    `json:"value"`
}

// Clarification asks the end user to disambiguate.
type Clarification struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

// Warning is a non-fatal note about a response.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidateRequest is the POST /v1/queries/validate body.
type ValidateRequest struct {
	DatasourceID string          `json:"datasource_id"`
	IR           json.RawMessage `json:"ir"`
}

// ValidateResponse reports IR validity and, when valid, the compiled query.
type ValidateResponse struct {
	Valid        bool              `json:"valid"`
	DatasourceID string            `json:"datasource_id"`
	Engine       string            `json:"engine"`
	Simulated    bool              `json:"simulated"`
	Issues       []ValidationIssue `json:"issues"`
	Query        *CompiledQuery    `json:"query,omitempty"`
}

// ValidationIssue locates a problem in the IR with a JSON pointer.
type ValidationIssue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ExecuteRequest is the POST /v1/queries/execute body. Execution takes IR,
// never SQL text: client-supplied SQL is never executed.
type ExecuteRequest struct {
	DatasourceID string          `json:"datasource_id"`
	IR           json.RawMessage `json:"ir"`
}

// Engine produces and validates query plans for one authorized principal
// and datasource. Implementations must honour ctx and return *apierror.Error
// for caller-visible failures.
type Engine interface {
	Name() string
	Generate(ctx context.Context, p auth.Principal, ds datasource.Datasource, req GenerateRequest) (GenerateResponse, error)
	Validate(ctx context.Context, p auth.Principal, ds datasource.Datasource, ir json.RawMessage) (ValidateResponse, error)
}
