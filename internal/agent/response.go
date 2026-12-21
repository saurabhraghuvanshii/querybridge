package agent

import (
	"encoding/json"
	"fmt"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
)

// Limits bound one analysis.
type Limits struct {
	// Steps counts calls to the model by the agent itself; generating a
	// query makes further ones, bounded by the engine and by Tokens.
	Steps     int `json:"steps"`
	ToolCalls int `json:"tool_calls"`
	// Queries counts attempts to execute.
	Queries int `json:"queries"`
	// Rows is how many rows are kept, over all queries: for the model to
	// read and for the answer to refer to.
	Rows int `json:"rows"`
	// Tokens counts input and output of every model call, cached ones too.
	Tokens    int `json:"tokens"`
	TimeoutMS int `json:"timeout_ms"`
}

// LowerLimits is what a request says about limits; nil means the maximum.
type LowerLimits struct {
	Steps     *int `json:"steps"`
	ToolCalls *int `json:"tool_calls"`
	Queries   *int `json:"queries"`
	Rows      *int `json:"rows"`
	Tokens    *int `json:"tokens"`
	TimeoutMS *int `json:"timeout_ms"`
}

// Apply lowers l. A value above l is refused, not cut, so that nobody relies
// on more than there is.
func (l Limits) Apply(by *LowerLimits) (Limits, []apierror.Detail) {
	if by == nil {
		return l, nil
	}
	var details []apierror.Detail
	for _, f := range []struct {
		name string
		want *int
		dst  *int
	}{
		{"steps", by.Steps, &l.Steps}, {"tool_calls", by.ToolCalls, &l.ToolCalls}, {"queries", by.Queries, &l.Queries},
		{"rows", by.Rows, &l.Rows}, {"tokens", by.Tokens, &l.Tokens}, {"timeout_ms", by.TimeoutMS, &l.TimeoutMS},
	} {
		if f.want == nil {
			continue
		}
		if *f.want < 1 || *f.want > *f.dst {
			details = append(details, apierror.Detail{Field: "limits." + f.name, Reason: fmt.Sprintf("integer between 1 and %d", *f.dst)})
			continue
		}
		*f.dst = *f.want
	}
	return l, details
}

// Statuses of a Response.
const (
	StatusCompleted           = "completed"
	StatusClarificationNeeded = query.StatusClarificationNeeded
	StatusIncomplete          = "incomplete"
)

// Reasons why an analysis is incomplete.
const (
	ReasonStepLimit        = "step_limit"
	ReasonToolCallLimit    = "tool_call_limit"
	ReasonQueryLimit       = "query_limit"
	ReasonRowLimit         = "row_limit"
	ReasonTokenLimit       = "token_limit"
	ReasonTimeLimit        = "time_limit"
	ReasonInvalidOutput    = "invalid_output"
	ReasonModelUnavailable = "model_unavailable"
	ReasonRefused          = "model_refused"
	ReasonUnanswerable     = "unanswerable"
	ReasonCanceled         = "canceled"
)

var reasons = map[string]string{
	ReasonStepLimit:        "the analysis used all its steps",
	ReasonToolCallLimit:    "the analysis used all its tool calls",
	ReasonQueryLimit:       "the analysis used all its queries",
	ReasonRowLimit:         "the analysis read all the rows it may",
	ReasonTokenLimit:       "the analysis used all its model tokens",
	ReasonTimeLimit:        "the analysis ran out of time",
	ReasonInvalidOutput:    "the model did not give a usable answer; try rephrasing the question",
	ReasonModelUnavailable: "the model provider is not available; try again later",
	ReasonRefused:          "the model declined to answer",
	ReasonUnanswerable:     "the question cannot be answered with the data available to the caller",
	ReasonCanceled:         "the request was cancelled",
}

// Response is the outcome of an analysis. Answer, Clarification and
// Incomplete go with the three statuses. Queries and Steps are there in any
// case.
type Response struct {
	Status        string               `json:"status"`
	DatasourceID  string               `json:"datasource_id"`
	Simulated     bool                 `json:"simulated"`
	Answer        *Answer              `json:"answer,omitempty"`
	Clarification *query.Clarification `json:"clarification,omitempty"`
	Incomplete    *Incomplete          `json:"incomplete,omitempty"`
	Queries       []Query              `json:"queries"`
	Steps         []Step               `json:"steps"`
	Model         Model                `json:"model"`
	Limits        Limits               `json:"limits"`
	Usage         Usage                `json:"usage"`
}

// Incomplete says why there is no answer.
type Incomplete struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// Model is who made the decisions.
type Model struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	PromptVersion string `json:"prompt_version"`
	// RowsShown: the model could read row values.
	RowsShown bool `json:"rows_shown"`
}

// Usage is what the analysis took, in the units of Limits.
type Usage struct {
	Steps      int   `json:"steps"`
	ToolCalls  int   `json:"tool_calls"`
	Queries    int   `json:"queries"`
	Rows       int   `json:"rows"`
	Tokens     int   `json:"tokens"`
	DurationMS int64 `json:"duration_ms"`
}

// Query is one executed query with its rows.
type Query struct {
	ID   string `json:"id"`
	Step int    `json:"step"`
	// Question is what the model asked to generate the query from.
	Question string               `json:"question,omitempty"`
	PlanID   string               `json:"plan_id"`
	IR       json.RawMessage      `json:"ir"`
	Query    *query.CompiledQuery `json:"query"`
	// Result has the rows that were kept; Truncated also when that is not
	// all of them.
	Result     query.ResultSet   `json:"result"`
	Warnings   []query.Warning   `json:"warnings"`
	Schema     *query.SchemaRef  `json:"schema"`
	Policy     *query.PolicyRef  `json:"policy"`
	Generation *query.Generation `json:"generation,omitempty"`
}

// Outcomes of a Step.
const (
	OutcomeTools         = "tools"
	OutcomeAnswer        = "answer"
	OutcomeClarification = "clarification"
	OutcomeUnsupported   = "unsupported"
	OutcomeRejected      = "rejected" // malformed, sent back
	OutcomeFailed        = "failed"   // the provider did not answer
)

// Step is one turn of the model and what it led to.
type Step struct {
	Step       int     `json:"step"`
	Outcome    string  `json:"outcome"`
	ToolCalls  []Call  `json:"tool_calls"`
	Tokens     int     `json:"tokens"`
	DurationMS float64 `json:"duration_ms"`
}

// Statuses of a Call.
const (
	CallOK      = "ok"
	CallFailed  = "error"
	CallRefused = "refused" // no such tool, wrong arguments, or a limit
)

const (
	codeRefused       = "tool_refused"
	maxArgumentsShown = 2000
)

// Call is one tool call. Tool and Arguments are the model's text.
type Call struct {
	Tool      string     `json:"tool"`
	Arguments string     `json:"arguments"`
	Status    string     `json:"status"`
	Error     *CallError `json:"error,omitempty"`
	// Plan and Query are the IDs of what the call made or used.
	Plan       string  `json:"plan,omitempty"`
	PlanID     string  `json:"plan_id,omitempty"`
	Query      string  `json:"query,omitempty"`
	DurationMS float64 `json:"duration_ms"`
}

// CallError is an API error code, or tool_refused.
type CallError struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Details []apierror.Detail `json:"details,omitempty"`
}
