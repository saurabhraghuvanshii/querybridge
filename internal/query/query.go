// Package query defines the generate/validate/execute contract types, the
// Engine interface that turns questions into IR, and the Planner that
// validates IR against a datasource's registered schema and compiles it
// (internal/ir, internal/adapter).
//
// Engines are untrusted producers: whatever IR an engine returns goes
// through exactly the same validation and compilation as IR submitted by a
// client. The default engine is UnavailableEngine (fails closed); FakeEngine
// must be opted into and marks every response simulated. The model-backed
// engine lives in internal/intent.
package query

import (
	"context"
	"encoding/json"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// Limits on question input.
const (
	MaxQuestionChars = 2000
	MaxRowsLimit     = 1000
	// DefaultMaxRows is what engines use when the request does not say.
	DefaultMaxRows = 50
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
	// Execute also runs the generated query, as execute would.
	Execute bool `json:"execute,omitempty"`
}

// Status of a generate response.
const (
	StatusOK                  = "ok"
	StatusClarificationNeeded = "clarification_needed"
)

// ModeExecution is the Mode of an answer to a request with Execute.
const ModeExecution = string(datasource.ModeExecution)

// Stages of the fixed pipeline, in the order they run.
const (
	StageSchema      = "schema"      // schema, policy and vocabulary for the caller
	StageRetrieval   = "retrieval"   // search and join paths; model engine only
	StageGeneration  = "generation"  // the engine, repairs included
	StageRecheck     = "recheck"     // schema and policy are still the same
	StageValidation  = "validation"  // IR against the schema
	StagePolicy      = "policy"      // absent without a policy
	StageCompilation = "compilation" // IR to the datasource's language
	StageExecution   = "execution"   // authorization, audit and the query
)

// Stage is one stage that ran.
type Stage struct {
	Name       string  `json:"name"`
	DurationMS float64 `json:"duration_ms"`
}

// Stages records stages that run one after another.
type Stages struct {
	List []Stage
	last time.Time
}

// StartStages starts the clock for the first stage.
func StartStages() *Stages { return &Stages{last: time.Now()} }

// Done ends a stage; the next one starts now.
func (s *Stages) Done(name string) {
	now := time.Now()
	s.List = append(s.List, NewStage(name, now.Sub(s.last)))
	s.last = now
}

// Add takes over stages that something else measured until now.
func (s *Stages) Add(list ...Stage) {
	s.List, s.last = append(s.List, list...), time.Now()
}

// NewStage rounds d to microseconds.
func NewStage(name string, d time.Duration) Stage {
	return Stage{Name: name, DurationMS: float64(d.Microseconds()) / 1000}
}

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
	Schema        *SchemaRef      `json:"schema,omitempty"`
	Policy        *PolicyRef      `json:"policy,omitempty"`
	PlanID        string          `json:"plan_id,omitempty"`
	Generation    *Generation     `json:"generation,omitempty"`
	// Stages is what ran for this answer.
	Stages []Stage `json:"stages"`
	// Execution is set when the request asked for it and there is a query.
	Execution *Execution `json:"execution,omitempty"`
}

// StatusError is the Status of an Execution that failed; otherwise StatusOK.
const StatusError = "error"

// Execution is what became of running a generated query. A failure does not
// take the plan away from the caller. Exactly one of Result and Error is set.
type Execution struct {
	Status string          `json:"status"`
	Result *ResultSet      `json:"result,omitempty"`
	Error  *ExecutionError `json:"error,omitempty"`
}

// ExecutionError is the error that execute would have answered with.
type ExecutionError struct {
	Code    apierror.Code     `json:"code"`
	Message string            `json:"message"`
	Details []apierror.Detail `json:"details,omitempty"`
}

// Generation is the provenance of a model-generated response: which
// provider, model and prompt version produced it and how many model calls
// it took. It never contains prompts, model text or token secrets.
type Generation struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	PromptVersion string `json:"prompt_version"`
	// Calls counts provider requests, including transient retries.
	Calls int `json:"calls"`
	// Repairs counts answers rejected and sent back to the model.
	Repairs int `json:"repairs"`
	// Retrieval is what the model was shown.
	Retrieval *Retrieval `json:"retrieval,omitempty"`
}

// Schema scopes of a Retrieval.
const (
	SchemaScopeFull     = "full"
	SchemaScopeSelected = "selected"
	// SchemaScopeOverview: nothing matched, so only names and descriptions.
	SchemaScopeOverview = "overview"
)

// Retrieval describes which metadata the model was given for a question.
type Retrieval struct {
	// SchemaScope is "full" (the complete effective schema), "selected" or
	// "overview" (only names and descriptions of resources).
	SchemaScope string `json:"schema_scope"`
	// Method is how metadata was searched: "lexical" or "hybrid".
	Method string `json:"method"`
	// Resources lists the selected resources, best match first; empty when
	// the scope is full.
	Resources []string `json:"resources"`
	// Joined lists the members of Resources that did not match the question
	// themselves: they connect the others or are what those refer to.
	Joined []string `json:"joined"`
	// Vocabulary lists the values offered to the model.
	Vocabulary []VocabularyMatch `json:"vocabulary"`
}

// VocabularyMatch is one stored value the question may refer to.
type VocabularyMatch struct {
	ID       string `json:"id"`
	Resource string `json:"resource"`
	Column   string `json:"column"`
	Value    string `json:"value"`
	Match    string `json:"match"`
}

// CompiledQuery is a parameterized query preview. Values never appear in
// Text; they are only in Parameters.
type CompiledQuery struct {
	Dialect    string         `json:"dialect"`
	Text       string         `json:"text"`
	Parameters []Parameter    `json:"parameters"`
	Columns    []OutputColumn `json:"columns"`
}

// Parameter is one bind parameter. How the text refers to it and what Type
// means depend on the dialect; for PostgreSQL they are $1, $2, ... and the
// type the placeholder is cast to. See docs/adapters/README.md.
type Parameter struct {
	Position int    `json:"position"`
	Type     string `json:"type"`
	Value    any    `json:"value"`
}

// OutputColumn describes one result column.
type OutputColumn struct {
	Name     string          `json:"name"`
	Category schema.Category `json:"category"`
	Array    bool            `json:"array"`
	Enum     string          `json:"enum,omitempty"`
	Nullable bool            `json:"nullable"`
}

// Clarification asks the end user to disambiguate.
type Clarification struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

// Warning is a non-fatal note about a response. Path, when set, is a JSON
// pointer into the IR.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
}

// SchemaRef identifies the schema a plan was validated and compiled
// against.
type SchemaRef struct {
	SnapshotVersion   int    `json:"snapshot_version"`
	SnapshotSHA256    string `json:"snapshot_sha256"`
	OverridesRevision int    `json:"overrides_revision"`
	EffectiveSHA256   string `json:"effective_sha256"`
}

// PolicyRef identifies the access policy a plan was checked against.
type PolicyRef struct {
	Revision int    `json:"revision"`
	SHA256   string `json:"sha256"`
}

// ValidateRequest is the POST /v1/queries/validate body.
type ValidateRequest struct {
	DatasourceID string          `json:"datasource_id"`
	IR           json.RawMessage `json:"ir"`
}

// ValidateResponse reports IR validity and, when valid, the canonical IR
// and the compiled query.
type ValidateResponse struct {
	Valid        bool            `json:"valid"`
	DatasourceID string          `json:"datasource_id"`
	Issues       []ir.Issue      `json:"issues"`
	Warnings     []Warning       `json:"warnings"`
	IR           json.RawMessage `json:"ir,omitempty"`
	Query        *CompiledQuery  `json:"query,omitempty"`
	Schema       *SchemaRef      `json:"schema"`
	Policy       *PolicyRef      `json:"policy,omitempty"`
	PlanID       string          `json:"plan_id,omitempty"`
}

// ExecuteRequest is the POST /v1/queries/execute body. Execution takes IR,
// never SQL text: client-supplied SQL is never executed.
type ExecuteRequest struct {
	DatasourceID string          `json:"datasource_id"`
	IR           json.RawMessage `json:"ir"`
	// PlanID, from generate or validate, makes execution fail when the
	// query would now do something else than what the caller was shown.
	PlanID string `json:"plan_id,omitempty"`
}

// ExecuteResponse is returned by execute. Rows hold one value per column of
// Columns; docs/api/README.md describes the encoding.
type ExecuteResponse struct {
	Status       string          `json:"status"`
	DatasourceID string          `json:"datasource_id"`
	PlanID       string          `json:"plan_id"`
	IR           json.RawMessage `json:"ir"`
	Query        *CompiledQuery  `json:"query"`
	ResultSet
	Warnings []Warning  `json:"warnings"`
	Schema   *SchemaRef `json:"schema"`
	Policy   *PolicyRef `json:"policy"`
}

// ResultSet holds the rows of a query.
type ResultSet struct {
	Columns  []OutputColumn    `json:"columns"`
	Rows     []json.RawMessage `json:"rows"`
	RowCount int               `json:"row_count"`
	// Truncated: the gateway's row or byte cap left rows out. Reaching the
	// IR's own limit is not a truncation.
	Truncated  bool  `json:"truncated"`
	DurationMS int64 `json:"duration_ms"`
}

// GenerateInput is everything an engine may use for one request.
type GenerateInput struct {
	Principal  auth.Principal
	Datasource datasource.Datasource
	// Schema is the datasource's effective schema without what Principal may
	// not see (hidden objects are removed for everyone);
	// nil only for engines that do not need one (UnavailableEngine).
	Schema *schema.Effective
	// Vocabulary holds the values retrieval may resolve words to, already
	// restricted to Schema.
	Vocabulary []vocab.Entry
	Request    GenerateRequest
	// Now is the time Check resolves relative values with. Engines may tell
	// a model the date; the zero value means unknown.
	Now time.Time
	// Restricted: Schema leaves out something because of the policy.
	Restricted bool
	// Check validates and compiles candidate IR exactly as the gateway will
	// before responding (same schema, principal and tenant scope). Engines
	// may use it to repair their output; the gateway checks the final IR
	// again regardless.
	Check func(raw json.RawMessage) (Plan, error)
}

// Engine turns a question into a qb.ir/v1 document (or a clarification)
// for one authorized principal, datasource and effective schema. The IR it
// returns is untrusted: callers validate and compile it with Planner.
// Implementations must honour ctx and return *apierror.Error for
// caller-visible failures.
type Engine interface {
	Name() string
	Generate(ctx context.Context, in GenerateInput) (GenerateResponse, error)
}
