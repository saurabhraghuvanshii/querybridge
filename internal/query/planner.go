package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// WarnNotTenantScoped is added when a datasource has no tenant_column.
const WarnNotTenantScoped = "not_tenant_scoped"

// Planner validates IR against a datasource's latest registered schema and
// compiles it with the adapter for the datasource's kind. It holds no
// per-request state.
type Planner struct {
	Registry schema.Registry
	Adapters *adapter.Registry
	// Now is the clock for relative time values; time.Now when nil.
	Now func() time.Time
}

// SchemaContext is one datasource's schema, loaded for a request.
type SchemaContext struct {
	Effective schema.Effective
	Ref       SchemaRef
	catalog   *ir.Catalog
	compile   *adapter.Schema
}

// Plan is the outcome of validating and compiling one IR document.
type Plan struct {
	Valid    bool
	Issues   []ir.Issue
	Warnings []Warning
	IR       json.RawMessage // canonical, when valid
	Query    *CompiledQuery
}

// ErrSchemaNotRegistered is returned (as *apierror.Error, 409) when the
// datasource has no schema snapshot.
func errSchemaNotRegistered() error {
	return apierror.New(http.StatusConflict, apierror.CodeSchemaNotRegistered,
		"no schema is registered for this datasource; discover or upload a snapshot first")
}

// Load reads the latest snapshot and the overrides of ds (scoped to
// tenant) and prepares them for validation and compilation.
func (p *Planner) Load(ctx context.Context, tenant string, ds datasource.Datasource) (*SchemaContext, error) {
	rec, err := p.Registry.GetSnapshot(ctx, tenant, ds.ID, 0)
	if errors.Is(err, schema.ErrNotFound) {
		return nil, errSchemaNotRegistered()
	}
	if err != nil {
		return nil, fmt.Errorf("query: load snapshot: %w", err)
	}
	ov, err := p.Registry.GetOverrides(ctx, tenant, ds.ID)
	if err != nil {
		return nil, fmt.Errorf("query: load overrides: %w", err)
	}
	sc := &SchemaContext{Effective: schema.Merge(rec.Document, ov.Overrides, rec.Version, ov.Revision)}
	sc.Ref = SchemaRef{SnapshotVersion: rec.Version, SnapshotSHA256: sc.Effective.SnapshotSHA256,
		OverridesRevision: ov.Revision, EffectiveSHA256: sc.Effective.EffectiveSHA256}
	sc.catalog = ir.NewCatalog(&sc.Effective)
	doc := rec.Document
	if sc.compile, err = adapter.NewSchema(&doc, &sc.Effective); err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	return sc, nil
}

// Plan validates raw against sc and compiles it for principal. Validation
// and compilation problems are returned in Plan.Issues; only unexpected
// failures are errors.
func (p *Planner) Plan(ctx context.Context, sc *SchemaContext, principal auth.Principal, ds datasource.Datasource, raw json.RawMessage) (Plan, error) {
	q, res := ir.Check(raw, sc.catalog)
	out := Plan{Issues: res.Issues, Warnings: []Warning{}}
	for _, w := range res.Warnings {
		out.Warnings = append(out.Warnings, Warning{Code: w.Code, Message: w.Message, Path: w.Path})
	}
	if !res.Valid {
		return out, nil
	}
	req := adapter.Request{Query: q, Schema: sc.compile, Now: p.now()}
	if ds.TenantColumn != nil {
		req.Tenant = &adapter.TenantScope{Column: *ds.TenantColumn, Value: principal.Tenant}
	} else {
		out.Warnings = append(out.Warnings, Warning{Code: WarnNotTenantScoped,
			Message: "the datasource has no tenant_column, so the query is not restricted to the caller's tenant"})
	}
	c, issues, err := p.Adapters.Compile(ctx, string(ds.Kind), req)
	if errors.Is(err, adapter.ErrUnknownKind) {
		return Plan{}, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"this gateway has no adapter for "+string(ds.Kind)+" datasources")
	}
	if err != nil {
		return Plan{}, fmt.Errorf("query: compile: %w", err)
	}
	if len(issues) > 0 {
		out.Issues = issues
		return out, nil
	}
	canonical, err := ir.Marshal(q)
	if err != nil {
		return Plan{}, err
	}
	out.Valid, out.IR = true, canonical
	out.Query = &CompiledQuery{Dialect: c.Dialect, Text: c.Text,
		Parameters: make([]Parameter, len(c.Params)), Columns: make([]OutputColumn, len(c.Columns))}
	for i, prm := range c.Params {
		out.Query.Parameters[i] = Parameter{Position: prm.Position, Type: prm.Type, Value: prm.Value}
	}
	for i, col := range c.Columns {
		out.Query.Columns[i] = OutputColumn{Name: col.Name, Category: col.Type.Category, Array: col.Type.Array,
			Enum: col.Type.Enum, Nullable: col.Type.Nullable}
	}
	return out, nil
}

func (p *Planner) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
