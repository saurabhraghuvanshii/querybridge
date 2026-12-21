package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// Now is the clock of the evaluation. The data ends shortly before it.
var Now = time.Date(2026, 6, 24, 9, 30, 0, 0, time.UTC)

const (
	datasourceID = "ds_eval"
	tenantColumn = "tenant_id"
	// maxRows is asked for in every question; no gold result is longer.
	maxRows = 200
)

// Env is the gateway's own planner, over the dataset's schema and policy.
type Env struct {
	Data    *Dataset
	planner *query.Planner
	// callers holds what each principal of the dataset may see.
	callers map[string]*caller
	// raw is the schema with nothing removed, for the search index.
	raw        schema.Effective
	rawEntries []vocab.Entry
}

type caller struct {
	principal auth.Principal
	ds        datasource.Datasource
	schema    *query.SchemaContext
	entries   []vocab.Entry
}

// NewEnv registers the dataset in in-memory stores.
func NewEnv(ctx context.Context, d *Dataset) (*Env, error) {
	exists := func(context.Context, string, string) bool { return true }
	reg, policies := schema.NewMemoryRegistry(exists), policy.NewMemoryStore(exists)
	adapters, err := builtin.New(nil, nil)
	if err != nil {
		return nil, err
	}
	e := &Env{Data: d, callers: map[string]*caller{},
		planner: &query.Planner{Registry: reg, Policies: policies, Adapters: adapters, RequirePolicy: true, Now: func() time.Time { return Now }}}
	seen := map[string]bool{}
	for _, p := range d.Principals {
		if seen[p.Tenant] {
			continue
		}
		if len(seen) == 0 { // the registry keeps snapshots per datasource
			if _, _, err := reg.PutSnapshot(ctx, p.Tenant, datasourceID, "upload", d.Snapshot, schema.Actor{}); err != nil {
				return nil, err
			}
			if _, err := reg.PutOverrides(ctx, p.Tenant, datasourceID, 0, d.Overrides, schema.Actor{}); err != nil {
				return nil, err
			}
			if _, err := policies.Put(ctx, p.Tenant, datasourceID, 0, d.Policy, schema.Actor{}); err != nil {
				return nil, err
			}
		}
		seen[p.Tenant] = true
	}
	tc := tenantColumn
	for name, p := range d.Principals {
		c := &caller{principal: p, ds: datasource.Datasource{ID: datasourceID, TenantID: p.Tenant, Name: "eval",
			Kind: datasource.KindPostgreSQL, Mode: datasource.ModeGenerationOnly, TenantColumn: &tc}}
		if c.schema, err = e.planner.Load(ctx, p, c.ds); err != nil {
			return nil, fmt.Errorf("eval: principal %q: %w", name, err)
		}
		c.entries, _ = vocab.Resolve(&c.schema.Effective, d.Terms, &tc)
		e.callers[name] = c
	}
	e.raw = schema.Merge(d.Snapshot, d.Overrides, 1, 1)
	var issues []schema.Problem
	if e.rawEntries, issues = vocab.Resolve(&e.raw, d.Terms, &tc); len(issues) > 0 || len(e.raw.Issues) > 0 {
		return nil, fmt.Errorf("eval: vocabulary or overrides do not fit the schema: %v %v", issues, e.raw.Issues)
	}
	return e, nil
}

// plan validates, authorizes and compiles raw as the gateway would.
func (e *Env) plan(ctx context.Context, principal string, raw json.RawMessage) (query.Plan, error) {
	return e.planner.Plan(ctx, e.callers[principal].schema, raw)
}
