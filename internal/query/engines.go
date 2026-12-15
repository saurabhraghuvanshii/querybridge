package query

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
)

// Engine names accepted by configuration (QB_ENGINE).
const (
	EngineUnavailable = "unavailable"
	EngineFake        = "fake"
)

// UnavailableEngine is the production default until the real pipeline
// exists: every call fails closed with 503 engine_unavailable.
type UnavailableEngine struct{}

// Name implements Engine.
func (UnavailableEngine) Name() string { return EngineUnavailable }

func unavailable() error {
	return apierror.New(http.StatusServiceUnavailable, apierror.CodeEngineUnavailable,
		"no query engine is configured on this gateway")
}

// Generate implements Engine.
func (UnavailableEngine) Generate(context.Context, auth.Principal, datasource.Datasource, GenerateRequest) (GenerateResponse, error) {
	return GenerateResponse{}, unavailable()
}

// Validate implements Engine.
func (UnavailableEngine) Validate(context.Context, auth.Principal, datasource.Datasource, json.RawMessage) (ValidateResponse, error) {
	return ValidateResponse{}, unavailable()
}

// FakeEngine is a deterministic stand-in used for SDK development, contract
// tests and the example integration. It never calls a model, never reads
// customer data and never interpolates input into query text. Every
// response has simulated=true and a "simulated_engine" warning.
type FakeEngine struct{}

// Name implements Engine.
func (FakeEngine) Name() string { return EngineFake }

// fakeResources maps the IR resources the fake engine understands to fixed,
// pre-quoted SQL. Identifiers come only from this allowlist.
var fakeResources = map[string]string{
	"orders":    `SELECT "id", "status", "total_amount", "placed_at" FROM "shop"."orders"`,
	"customers": `SELECT "id", "full_name", "country", "tier" FROM "shop"."customers"`,
	"products":  `SELECT "id", "sku", "name", "unit_price" FROM "shop"."products"`,
}

const defaultFakeLimit = 50

func simulatedWarning() Warning {
	return Warning{Code: "simulated_engine",
		Message: "response produced by the fake engine; it does not reflect the question or real schema"}
}

type fakeIR struct {
	Version  string `json:"version"`
	Resource string `json:"resource"`
	Limit    int    `json:"limit"`
}

// Generate implements Engine. "revenue" questions return a clarification
// (the fixture mixes USD and EUR); a question naming customers or products
// targets that resource; everything else targets orders.
func (FakeEngine) Generate(_ context.Context, p auth.Principal, ds datasource.Datasource, req GenerateRequest) (GenerateResponse, error) {
	resp := GenerateResponse{
		Mode: string(datasource.ModeGenerationOnly), DatasourceID: ds.ID, Engine: EngineFake,
		Simulated: true, Warnings: []Warning{simulatedWarning()},
	}
	q := strings.ToLower(req.Question)
	if strings.Contains(q, "revenue") {
		resp.Status = StatusClarificationNeeded
		resp.Clarification = &Clarification{
			Question: "Revenue is recorded in more than one currency. Which currency should be used?",
			Options:  []string{"USD", "EUR"},
		}
		return resp, nil
	}
	ir := fakeIR{Version: IRDraftVersion, Resource: "orders", Limit: defaultFakeLimit}
	switch {
	case strings.Contains(q, "customer"):
		ir.Resource = "customers"
	case strings.Contains(q, "product"):
		ir.Resource = "products"
	}
	if req.Options != nil && req.Options.MaxRows != nil {
		ir.Limit = *req.Options.MaxRows
	}
	raw, err := json.Marshal(ir)
	if err != nil {
		return GenerateResponse{}, err
	}
	resp.Status = StatusOK
	resp.IR = raw
	resp.Query = compileFake(ir, p.Tenant)
	return resp, nil
}

// Validate implements Engine with a strict allowlist: unknown IR fields
// (including any attempt to set tenant) are rejected.
func (FakeEngine) Validate(_ context.Context, p auth.Principal, ds datasource.Datasource, raw json.RawMessage) (ValidateResponse, error) {
	resp := ValidateResponse{DatasourceID: ds.ID, Engine: EngineFake, Simulated: true, Issues: []ValidationIssue{}}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var ir fakeIR
	if err := dec.Decode(&ir); err != nil {
		resp.Issues = append(resp.Issues, ValidationIssue{Path: "", Code: "malformed_ir", Message: decodeMessage(err)})
		return resp, nil
	}
	if ir.Version != IRDraftVersion {
		resp.Issues = append(resp.Issues, ValidationIssue{Path: "/version", Code: "unsupported_version",
			Message: fmt.Sprintf("version must be %q", IRDraftVersion)})
	}
	if _, ok := fakeResources[ir.Resource]; !ok {
		resp.Issues = append(resp.Issues, ValidationIssue{Path: "/resource", Code: "unknown_resource",
			Message: "resource must be one of " + strings.Join(sortedResources(), ", ")})
	}
	if ir.Limit < 1 || ir.Limit > MaxRowsLimit {
		resp.Issues = append(resp.Issues, ValidationIssue{Path: "/limit", Code: "out_of_range",
			Message: fmt.Sprintf("limit must be between 1 and %d", MaxRowsLimit)})
	}
	if len(resp.Issues) == 0 {
		resp.Valid = true
		resp.Query = compileFake(ir, p.Tenant)
	}
	return resp, nil
}

func decodeMessage(err error) string {
	msg := err.Error()
	if field, ok := strings.CutPrefix(msg, "json: unknown field "); ok {
		return "unknown field " + field + " (tenant and identity are derived from authentication)"
	}
	return "ir must be a JSON object matching the draft IR"
}

func sortedResources() []string {
	names := make([]string, 0, len(fakeResources))
	for k := range fakeResources {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// compileFake builds a parameterized preview. The tenant is always bound
// from the authenticated principal, never from input.
func compileFake(ir fakeIR, tenant string) *CompiledQuery {
	return &CompiledQuery{
		Dialect: "postgresql",
		Text:    fakeResources[ir.Resource] + ` WHERE "tenant_id" = $1 ORDER BY "id" LIMIT $2`,
		Parameters: []Parameter{
			{Position: 1, Type: "text", Value: tenant},
			{Position: 2, Type: "integer", Value: ir.Limit},
		},
	}
}

// NewEngine returns the engine for a configured name.
func NewEngine(name string) (Engine, error) {
	switch name {
	case EngineUnavailable, "":
		return UnavailableEngine{}, nil
	case EngineFake:
		return FakeEngine{}, nil
	default:
		return nil, fmt.Errorf("unknown engine %q", name)
	}
}
