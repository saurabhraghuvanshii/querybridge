package query

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Engine names accepted by configuration (QB_ENGINE).
const (
	EngineUnavailable = "unavailable"
	EngineFake        = "fake"
	// EngineModel is the model-backed engine (internal/intent); it needs a
	// provider and is built by the gateway's main package.
	EngineModel = "model"
)

// UnavailableEngine is the production default until the real pipeline
// exists: every call fails closed with 503 engine_unavailable.
type UnavailableEngine struct{}

// Name implements Engine.
func (UnavailableEngine) Name() string { return EngineUnavailable }

// Generate implements Engine.
func (UnavailableEngine) Generate(context.Context, GenerateInput) (GenerateResponse, error) {
	return GenerateResponse{}, apierror.New(http.StatusServiceUnavailable, apierror.CodeEngineUnavailable,
		"no query engine is configured on this gateway")
}

// FakeEngine is a deterministic stand-in used for SDK development, contract
// tests and the example integration. It never calls a model and never reads
// customer data: it picks a resource of the effective schema by keyword and
// projects a few of its columns. Every response has simulated=true and a
// "simulated_engine" warning. Its IR is validated and compiled like any
// other.
type FakeEngine struct{}

// Name implements Engine.
func (FakeEngine) Name() string { return EngineFake }

const (
	defaultFakeLimit   = DefaultMaxRows
	fakeProjectedLimit = 4
)

func simulatedWarning() Warning {
	return Warning{Code: "simulated_engine",
		Message: "response produced by the fake engine; it does not reflect the question beyond simple keywords"}
}

// Generate implements Engine. "revenue" questions return a clarification
// (the fixture mixes USD and EUR). Otherwise the first resource (by ID)
// whose name or synonyms match a word of the question is used, falling back
// to a resource named like "orders", then to the first resource.
func (FakeEngine) Generate(_ context.Context, in GenerateInput) (GenerateResponse, error) {
	ds, eff, req := in.Datasource, in.Schema, in.Request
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
	res := pickResource(eff, q)
	if res == nil {
		resp.Status = StatusClarificationNeeded
		resp.Clarification = &Clarification{Question: "This datasource has no queryable resources.", Options: []string{}}
		return resp, nil
	}
	limit := defaultFakeLimit
	if req.Options != nil && req.Options.MaxRows != nil {
		limit = *req.Options.MaxRows
	}
	raw, err := json.Marshal(fakePlan(res, ds.TenantColumn, limit))
	if err != nil {
		return GenerateResponse{}, err
	}
	resp.Status = StatusOK
	resp.IR = raw
	return resp, nil
}

func words(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') })
}

func pickResource(eff *schema.Effective, q string) *schema.EffectiveResource {
	if len(eff.Resources) == 0 {
		return nil
	}
	ws := words(q)
	matches := func(name string) bool {
		name = strings.ToLower(name)
		single := strings.TrimSuffix(name, "s")
		for _, w := range ws {
			if w == name || w == single || strings.TrimSuffix(w, "s") == single {
				return true
			}
		}
		return false
	}
	for i := range eff.Resources {
		r := &eff.Resources[i]
		if matches(r.Name) || slices.ContainsFunc(r.Synonyms, matches) {
			return r
		}
	}
	for i := range eff.Resources {
		if strings.Contains(eff.Resources[i].Name, "order") {
			return &eff.Resources[i]
		}
	}
	return &eff.Resources[0]
}

type fakeField struct {
	Column string `json:"column"`
}

type fakeSelect struct {
	Field fakeField `json:"field"`
}

type fakeOrder struct {
	Field fakeField `json:"field"`
}

type fakeIR struct {
	Version  string       `json:"version"`
	Resource string       `json:"resource"`
	Select   []fakeSelect `json:"select"`
	OrderBy  []fakeOrder  `json:"order_by,omitempty"`
	Limit    int          `json:"limit"`
}

// fakePlan projects up to four columns (skipping the tenant column) and
// orders by the sortable primary key columns.
func fakePlan(r *schema.EffectiveResource, tenantColumn *string, limit int) fakeIR {
	plan := fakeIR{Version: ir.Version, Resource: r.ID, Limit: limit}
	for _, c := range r.Columns {
		if tenantColumn != nil && c.Name == *tenantColumn {
			continue
		}
		if len(plan.Select) < fakeProjectedLimit {
			plan.Select = append(plan.Select, fakeSelect{Field: fakeField{Column: c.Name}})
		}
	}
	if len(plan.Select) == 0 && len(r.Columns) > 0 {
		plan.Select = append(plan.Select, fakeSelect{Field: fakeField{Column: r.Columns[0].Name}})
	}
	if r.PrimaryKey != nil {
		for _, k := range r.PrimaryKey.Columns {
			for _, c := range r.Columns {
				if c.Name == k && c.Capabilities.Sort {
					plan.OrderBy = append(plan.OrderBy, fakeOrder{Field: fakeField{Column: k}})
				}
			}
		}
	}
	return plan
}

// NewEngine returns the engine for a configured name. EngineModel is not
// handled here (it needs a provider); see internal/intent.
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
