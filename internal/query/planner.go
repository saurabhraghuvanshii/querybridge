package query

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// Warning codes added by the Planner.
const (
	// WarnNotTenantScoped: the datasource has no tenant_column.
	WarnNotTenantScoped = "not_tenant_scoped"
	// WarnNoPolicy: the datasource has no policy, so only the tenant
	// restricts what the caller can query.
	WarnNoPolicy = "no_policy"
	// WarnRowsRestricted: the policy leaves out rows of a resource the
	// query reads.
	WarnRowsRestricted = "rows_restricted"
)

// Planner validates IR against what a principal may see of a datasource's
// latest registered schema, applies the datasource's policy, and compiles
// the result with the adapter for the datasource's kind. It holds no
// per-request state.
type Planner struct {
	Registry schema.Registry
	// Policies is required: without it every Load fails.
	Policies policy.Store
	Adapters *adapter.Registry
	// RequirePolicy refuses datasources without a policy.
	RequirePolicy bool
	// Now is the clock for relative time values; time.Now when nil.
	Now func() time.Time
}

// SchemaContext is one datasource's schema as one principal may see it,
// loaded for a request.
type SchemaContext struct {
	Effective schema.Effective
	Ref       SchemaRef
	// Policy identifies the policy in force; nil without one.
	Policy *PolicyRef
	// Restricted: the policy hides resources or columns from the principal.
	Restricted bool

	principal  auth.Principal
	datasource datasource.Datasource
	access     *policy.Access // nil without a policy
	document   *policy.Document
	exposed    []string // schemas of the snapshot
	catalog    *ir.Catalog
	compile    *adapter.Schema
}

// Plan is the outcome of validating and compiling one IR document.
type Plan struct {
	Valid    bool
	Issues   []ir.Issue
	Warnings []Warning
	IR       json.RawMessage // canonical, when valid
	Query    *CompiledQuery
	// Schema and Policy are what the query was checked against; Policy is nil
	// without one.
	Schema *SchemaRef
	Policy *PolicyRef
	// Stages is how far checking and compiling got.
	Stages []Stage
	// ID identifies who asked for which query under which schema and
	// policy; see SchemaContext.planID.
	ID string

	compiled *adapter.Compiled
	// execution is only set by Authorize, so nothing else can be run.
	execution *adapter.Execution
	kind      string
}

// ErrSchemaNotRegistered is returned (as *apierror.Error, 409) when the
// datasource has no schema snapshot.
func errSchemaNotRegistered() error {
	return apierror.New(http.StatusConflict, apierror.CodeSchemaNotRegistered,
		"no schema is registered for this datasource; discover or upload a snapshot first")
}

func errPolicyRequired() error {
	return apierror.New(http.StatusForbidden, apierror.CodePolicyRequired,
		"this datasource has no access policy, and one is required")
}

func errPlanChanged(what string) error {
	return apierror.New(http.StatusConflict, apierror.CodePlanChanged, what)
}

// LoadUnrestricted returns ds's effective schema with everything in it. It
// is for work on the metadata itself (building the search index, checking
// the vocabulary); its result must not reach a caller who may only query.
func (p *Planner) LoadUnrestricted(ctx context.Context, tenant string, ds datasource.Datasource) (schema.Effective, SchemaRef, error) {
	_, eff, ref, err := p.schema(ctx, tenant, ds.ID)
	return eff, ref, err
}

func (p *Planner) schema(ctx context.Context, tenant, id string) (schema.SnapshotRecord, schema.Effective, SchemaRef, error) {
	var none schema.Effective
	rec, err := p.Registry.GetSnapshot(ctx, tenant, id, 0)
	if errors.Is(err, schema.ErrNotFound) {
		return rec, none, SchemaRef{}, errSchemaNotRegistered()
	}
	if err != nil {
		return rec, none, SchemaRef{}, fmt.Errorf("query: load snapshot: %w", err)
	}
	ov, err := p.Registry.GetOverrides(ctx, tenant, id)
	if err != nil {
		return rec, none, SchemaRef{}, fmt.Errorf("query: load overrides: %w", err)
	}
	eff := schema.Merge(rec.Document, ov.Overrides, rec.Version, ov.Revision)
	return rec, eff, SchemaRef{SnapshotVersion: rec.Version, SnapshotSHA256: eff.SnapshotSHA256,
		OverridesRevision: ov.Revision, EffectiveSHA256: eff.EffectiveSHA256}, nil
}

// Load reads the latest snapshot, overrides and policy of ds within
// principal's tenant, and cuts the schema down to what principal may see.
// Nothing in the result, including its hash, depends on what was removed
// apart from the snapshot's own version and hash.
func (p *Planner) Load(ctx context.Context, principal auth.Principal, ds datasource.Datasource) (_ *SchemaContext, err error) {
	ctx, span := telemetry.Start(ctx, telemetry.StageLoad)
	defer func() { span.End(err) }()
	if p.Policies == nil {
		return nil, errors.New("query: Planner needs a policy store")
	}
	pol, err := p.Policies.Get(ctx, principal.Tenant, ds.ID)
	if err != nil {
		return nil, fmt.Errorf("query: load policy: %w", err)
	}
	if pol.Revision == 0 && p.RequirePolicy {
		return nil, errPolicyRequired()
	}
	rec, eff, ref, err := p.schema(ctx, principal.Tenant, ds.ID)
	if err != nil {
		return nil, err
	}
	sc := &SchemaContext{Effective: eff, Ref: ref, principal: principal, datasource: ds}
	for i := range rec.Document.Resources {
		if s := rec.Document.Resources[i].Schema; !slices.Contains(sc.exposed, s) {
			sc.exposed = append(sc.exposed, s)
		}
	}
	if pol.Revision > 0 {
		raw := schema.Merge(rec.Document, schema.Overrides{}, rec.Version, 0)
		sc.access = policy.Resolve(*pol.Policy, &raw, &eff, ds.TenantColumn, principal)
		sc.document = pol.Policy
		sc.Policy = &PolicyRef{Revision: pol.Revision, SHA256: pol.SHA256}
		sc.Effective = sc.access.Schema()
		sc.Restricted = countColumns(&sc.Effective) != countColumns(&eff)
		sc.Ref.EffectiveSHA256 = sc.Effective.EffectiveSHA256
	}
	sc.catalog = ir.NewCatalog(&sc.Effective)
	doc := rec.Document
	if sc.compile, err = adapter.NewSchema(&doc, &sc.Effective); err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	return sc, nil
}

func countColumns(e *schema.Effective) int {
	n := 0
	for i := range e.Resources {
		n += len(e.Resources[i].Columns)
	}
	return n
}

// MaxRows is the largest limit the policy accepts.
func (sc *SchemaContext) MaxRows() int {
	if sc.access == nil {
		return MaxRowsLimit
	}
	return sc.access.MaxRows()
}

// Queryable fails when no query on the datasource can be accepted because
// nothing would keep tenants apart.
func (sc *SchemaContext) Queryable() error {
	if sc.document != nil && sc.datasource.TenantColumn == nil && !sc.document.AllowUnscoped {
		return apierror.New(http.StatusConflict, apierror.CodeTenantScopeRequired,
			"this datasource has no tenant_column, so its queries would not be restricted to one tenant; its policy does not allow that")
	}
	return nil
}

// Executable fails when nothing on the datasource can be executed, because
// execution needs a policy.
func (sc *SchemaContext) Executable() error {
	if sc.access == nil {
		return errPolicyRequired()
	}
	return nil
}

// Changed reports whether other, loaded later for the same principal and
// datasource, could lead to a different answer.
func (sc *SchemaContext) Changed(other *SchemaContext) bool {
	return sc.Ref != other.Ref || !equal(sc.Policy, other.Policy) || !equal(sc.datasource.TenantColumn, other.datasource.TenantColumn)
}

func equal[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// Plan validates raw, applies the policy and compiles it for the principal
// sc was loaded for. What is wrong with the query is returned in
// Plan.Issues; an error means that no query on this datasource would do, or
// an unexpected failure.
func (p *Planner) Plan(ctx context.Context, sc *SchemaContext, raw json.RawMessage) (Plan, error) {
	stages := StartStages()
	plan, err := p.plan(ctx, sc, raw, stages)
	plan.Stages = stages.List
	return plan, err
}

func (p *Planner) plan(ctx context.Context, sc *SchemaContext, raw json.RawMessage, stages *Stages) (Plan, error) {
	if err := sc.Queryable(); err != nil {
		return Plan{}, err
	}
	tenantColumn := sc.datasource.TenantColumn
	_, span := telemetry.Start(ctx, telemetry.StageValidation)
	q, res := ir.Check(raw, sc.catalog)
	stages.Done(StageValidation)
	out := Plan{Issues: res.Issues, Warnings: []Warning{}, Schema: &sc.Ref, Policy: sc.Policy}
	for _, w := range res.Warnings {
		out.Warnings = append(out.Warnings, Warning{Code: w.Code, Message: w.Message, Path: w.Path})
	}
	if !res.Valid {
		span.EndAs("invalid")
		return out, nil
	}
	req := adapter.Request{Query: q, Schema: sc.compile, Now: p.Clock()}
	if tenantColumn != nil {
		req.Tenant = &adapter.TenantScope{Column: *tenantColumn, Value: sc.principal.Tenant}
	} else {
		out.Warnings = append(out.Warnings, Warning{Code: WarnNotTenantScoped,
			Message: "the datasource has no tenant_column, so the query is not restricted to the caller's tenant"})
	}
	if sc.access == nil {
		out.Warnings = append(out.Warnings, Warning{Code: WarnNoPolicy,
			Message: "the datasource has no access policy, so the query is not restricted by the caller's roles"})
	} else {
		d, issues := sc.access.Authorize(q)
		stages.Done(StagePolicy)
		if len(issues) > 0 {
			span.EndAs("denied")
			out.Issues = issues
			return out, nil
		}
		req.RowFilters = d.RowFilters
		if len(d.RowFilters) > 0 {
			out.Warnings = append(out.Warnings, Warning{Code: WarnRowsRestricted,
				Message: "the access policy limits which rows this query can see"})
		}
	}
	span.End(nil)
	cctx, compiling := telemetry.Start(ctx, telemetry.StageCompile)
	c, issues, err := p.Adapters.Compile(cctx, string(sc.datasource.Kind), req)
	if err == nil && len(issues) > 0 {
		compiling.EndAs("unsupported")
	} else {
		compiling.End(err)
	}
	stages.Done(StageCompilation)
	if errors.Is(err, adapter.ErrUnknownKind) {
		return Plan{}, apierror.New(http.StatusServiceUnavailable, apierror.CodeServiceUnavailable,
			"this gateway has no adapter for "+string(sc.datasource.Kind)+" datasources")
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
	out.Valid, out.IR, out.compiled = true, canonical, c
	out.Query = &CompiledQuery{Dialect: c.Dialect, Text: c.Text,
		Parameters: make([]Parameter, len(c.Params)), Columns: make([]OutputColumn, len(c.Columns))}
	for i, prm := range c.Params {
		out.Query.Parameters[i] = Parameter{Position: prm.Position, Type: prm.Type, Value: prm.Value}
	}
	for i, col := range c.Columns {
		out.Query.Columns[i] = OutputColumn{Name: col.Name, Category: col.Type.Category, Array: col.Type.Array,
			Enum: col.Type.Enum, Nullable: col.Type.Nullable}
	}
	out.ID, err = sc.planID(out)
	return out, err
}

// Authorize is the check before execution. It decides again, from the
// current schema and policy and never from what a client says was approved
// earlier, whether principal may run raw, and refuses more than validation
// does: the datasource must have a policy. planID, when given, is the ID
// under which the caller saw the query; a different one now means that the
// schema, the policy or the principal's access has changed.
func (p *Planner) Authorize(ctx context.Context, principal auth.Principal, ds datasource.Datasource, raw json.RawMessage, planID string) (Plan, error) {
	sc, err := p.Load(ctx, principal, ds)
	if err != nil {
		return Plan{}, err
	}
	if err := sc.Executable(); err != nil {
		return Plan{}, err
	}
	plan, err := p.Plan(ctx, sc, raw)
	if err != nil {
		return Plan{}, err
	}
	if !plan.Valid {
		details := make([]apierror.Detail, len(plan.Issues))
		for i, is := range plan.Issues {
			details[i] = apierror.Detail{Field: "ir" + is.Path, Reason: is.Code + ": " + is.Message}
		}
		return plan, apierror.New(http.StatusUnprocessableEntity, apierror.CodeInvalidQuery,
			"the query is not valid for this datasource and caller", details...)
	}
	if planID != "" && planID != plan.ID {
		return plan, errPlanChanged("the query would no longer do what it did when it was validated; validate it again and review the result")
	}
	plan.kind = string(ds.Kind)
	plan.execution = &adapter.Execution{Tenant: principal.Tenant, Subject: principal.Subject, Schemas: sc.exposed,
		Text: plan.compiled.Text, Params: plan.compiled.Params, Columns: plan.compiled.Columns}
	if ds.CredentialRef != nil {
		plan.execution.CredentialRef = *ds.CredentialRef
	}
	return plan, nil
}

// Execute runs a plan that Authorize returned, with the executor of the
// adapter for its datasource's kind.
func (p *Planner) Execute(ctx context.Context, plan Plan) (*adapter.Result, error) {
	x, ok := p.Adapters.Get(plan.kind).(adapter.Executor)
	if !ok || plan.execution == nil {
		return nil, errors.New("query: the plan was not authorized for execution")
	}
	return x.Execute(ctx, *plan.execution)
}

// CheckUnchanged fails when ds's schema or policy, or ds itself, is not
// what sc was loaded from. It guards answers that took long to make.
func (p *Planner) CheckUnchanged(ctx context.Context, sc *SchemaContext, ds datasource.Datasource) error {
	now, err := p.Load(ctx, sc.principal, ds)
	if err != nil {
		return err
	}
	if sc.Changed(now) {
		return errPlanChanged("the datasource's schema or access policy changed while the query was generated; try again")
	}
	return nil
}

// planID hashes everything that decides what a plan does: the principal
// (a policy may look at each part), the datasource, the schema and policy,
// and the query itself. Values that depend on the time of day are left out,
// so that a query on "the last 7 days" keeps its ID; they are still in the
// IR. The ID is no secret and grants nothing.
func (sc *SchemaContext) planID(plan Plan) (string, error) {
	roles := slices.Sorted(slices.Values(sc.principal.Roles))
	b, err := json.Marshal(struct {
		App, Tenant, Subject string
		Roles                []string
		Datasource           string
		Schema               SchemaRef
		Policy               *PolicyRef
		TenantColumn         *string
		IR                   json.RawMessage
		Dialect, Text        string
	}{sc.principal.ApplicationID, sc.principal.Tenant, sc.principal.Subject, roles, sc.datasource.ID,
		sc.Ref, sc.Policy, sc.datasource.TenantColumn, plan.IR, plan.Query.Dialect, plan.Query.Text})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "plan_" + hex.EncodeToString(sum[:]), nil
}

// Clock returns the time relative values are resolved with.
func (p *Planner) Clock() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
