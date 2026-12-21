package adapter

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// ErrUnknownKind is returned for a kind no registered adapter serves.
var ErrUnknownKind = errors.New("adapter: no adapter is registered for this datasource kind")

// Registry holds the adapters of a gateway. It is built once at startup and
// immutable afterwards. A nil Registry has no adapters.
type Registry struct {
	kinds    []string // sorted
	adapters map[string]Adapter
}

// NewRegistry checks every manifest and returns a registry of the adapters.
func NewRegistry(adapters ...Adapter) (*Registry, error) {
	r := &Registry{adapters: map[string]Adapter{}}
	for i, a := range adapters {
		if a == nil {
			return nil, fmt.Errorf("adapter: adapter %d is nil", i)
		}
		m := a.Manifest()
		if err := m.Validate(); err != nil {
			return nil, err
		}
		if r.adapters[m.Kind] != nil {
			return nil, fmt.Errorf("adapter: kind %q is registered twice", m.Kind)
		}
		r.adapters[m.Kind] = a
		r.kinds = append(r.kinds, m.Kind)
	}
	slices.Sort(r.kinds)
	return r, nil
}

// Get returns the adapter for kind, or nil.
func (r *Registry) Get(kind string) Adapter {
	if r == nil {
		return nil
	}
	return r.adapters[kind]
}

// Kinds returns the registered kinds, sorted.
func (r *Registry) Kinds() []string {
	if r == nil {
		return nil
	}
	return slices.Clone(r.kinds)
}

// Manifests returns the registered manifests, sorted by kind. Lists an
// adapter left out are empty rather than nil, so that they encode as [].
func (r *Registry) Manifests() []Manifest {
	out := []Manifest{}
	for _, k := range r.Kinds() {
		m := r.adapters[k].Manifest()
		c := &m.Capabilities
		c.Logic = append([]ir.Op{}, c.Logic...)
		c.Types = append([]TypeSupport{}, c.Types...)
		for i := range c.Types {
			t := &c.Types[i]
			t.Operators = append([]ir.Op{}, t.Operators...)
			t.Aggregates = append([]ir.Func{}, t.Aggregates...)
			t.Buckets = append([]ir.Unit{}, t.Buckets...)
		}
		out = append(out, m)
	}
	return out
}

// Compiled is a checked compilation result.
type Compiled struct {
	Dialect string
	Text    string
	Params  []Param
	Columns []Column
}

// Compile compiles req with the adapter for kind. Constructs the adapter
// does not support, resources that cannot be tenant scoped and unsafe joins
// are returned as issues, with a nil result. Anything else that goes wrong,
// including an adapter that breaks its contract, is an error: no query text
// is returned.
func (r *Registry) Compile(ctx context.Context, kind string, req Request) (*Compiled, []ir.Issue, error) {
	a := r.Get(kind)
	if a == nil {
		return nil, nil, ErrUnknownKind
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := CheckRequest(req); err != nil {
		return nil, nil, err
	}
	m := a.Manifest()
	if req.Tenant != nil && !m.Capabilities.TenantScope {
		return nil, []ir.Issue{{Path: "", Code: CodeTenantScope,
			Message: kind + " datasources cannot restrict queries to one tenant"}}, nil
	}
	cols, err := Columns(req.Query)
	if err != nil {
		return nil, nil, err
	}
	issues, err := unsupported(m, req)
	if err != nil {
		return nil, nil, err
	}
	if len(issues) > 0 {
		return nil, issues, nil
	}
	out, err := a.Compile(ctx, req)
	if err != nil {
		var ae *Error
		if errors.As(err, &ae) {
			switch ae.Code {
			case CodeTenantScope, CodeUnsafeJoin, CodeUnsupported:
				return nil, []ir.Issue{{Path: ae.Path, Code: ae.Code, Message: ae.Message}}, nil
			}
		}
		return nil, nil, fmt.Errorf("adapter %s: %w", kind, err)
	}
	if err := checkOutput(m, req, out); err != nil {
		return nil, nil, fmt.Errorf("adapter %s: %w", kind, err)
	}
	return &Compiled{Dialect: m.Dialect, Text: out.Text, Params: out.Params, Columns: cols}, nil, nil
}

// unsupported lists what the query and the row filters need but m does not
// declare.
func unsupported(m Manifest, req Request) ([]ir.Issue, error) {
	issues, err := negotiate(m, req.Query)
	if err != nil {
		return nil, err
	}
	more, err := rowFilterIssues(m, req)
	return append(issues, more...), err
}

// checkRowFilter rejects what a row filter must not contain: it applies to
// one row of one resource.
func checkRowFilter(resource string, p *ir.Predicate) error {
	bad := errors.New("adapter: invalid row filter for " + resource)
	if p == nil || p.Op == ir.OpExists || p.Ref != "" {
		return bad
	}
	if p.Field != nil {
		if r := p.Field.Resolved(); len(p.Field.Via) > 0 || r == nil || r.Resource != resource {
			return bad
		}
		return nil
	}
	children := p.Args
	if p.Op == ir.OpNot {
		children = []*ir.Predicate{p.Arg}
	}
	if len(children) == 0 {
		return bad
	}
	for _, a := range children {
		if err := checkRowFilter(resource, a); err != nil {
			return err
		}
	}
	return nil
}

// CheckRequest verifies what every adapter relies on.
func CheckRequest(req Request) error {
	switch {
	case req.Query == nil || req.Query.Version != ir.Version:
		return &Error{Code: CodeNotValidated, Message: "query must be a validated " + ir.Version + " document"}
	case req.Schema == nil:
		return errors.New("adapter: Request.Schema is required")
	case req.Now.IsZero():
		return errors.New("adapter: Request.Now is required")
	case req.Tenant != nil && (!schema.ValidIdentifier(req.Tenant.Column) || req.Tenant.Value == ""):
		return errors.New("adapter: invalid tenant scope")
	}
	for id, p := range req.RowFilters {
		if err := checkRowFilter(id, p); err != nil {
			return err
		}
	}
	if _, err := ir.LoadTimezone(req.Query.Timezone); err != nil {
		return &Error{Path: "/timezone", Code: CodeNotValidated, Message: err.Error()}
	}
	return nil
}

// Preflight is the standard start of an adapter's Compile: it returns an
// error if ctx is done, the request is incomplete or the query needs
// something m does not declare. Registry.Compile checks the same; doing it
// again keeps an adapter safe wherever it is called from.
func Preflight(ctx context.Context, m Manifest, req Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := CheckRequest(req); err != nil {
		return err
	}
	if req.Tenant != nil && !m.Capabilities.TenantScope {
		return &Error{Code: CodeTenantScope, Message: m.Kind + " datasources cannot restrict queries to one tenant"}
	}
	issues, err := unsupported(m, req)
	if err != nil {
		return err
	}
	if len(issues) > 0 {
		return &Error{Path: issues[0].Path, Code: issues[0].Code, Message: issues[0].Message}
	}
	return nil
}

// checkOutput enforces the parts of the contract that can be checked
// without knowing the language: positions are 1..n, every parameter is used
// and, with a tenant scope, the tenant is one of the bound parameters. It is
// a backstop against adapter bugs, not a proof that the query is right.
func checkOutput(m Manifest, req Request, out *Output) error {
	if out == nil || strings.TrimSpace(out.Text) == "" {
		return errors.New("returned no query")
	}
	tenantBound := req.Tenant == nil
	for i, p := range out.Params {
		if p.Position != i+1 {
			return fmt.Errorf("parameter %d has position %d", i+1, p.Position)
		}
		if !UsesPlaceholder(m.Placeholder, out.Text, p.Position) {
			return fmt.Errorf("parameter %d is not used in the query", p.Position)
		}
		if req.Tenant != nil && p.Value == req.Tenant.Value {
			tenantBound = true
		}
	}
	if !tenantBound {
		return errors.New("the query does not bind the tenant")
	}
	return nil
}

// UsesPlaceholder reports whether text refers to parameter n in the notation
// of placeholder (a Manifest.Placeholder).
func UsesPlaceholder(placeholder, text string, n int) bool {
	ph := strings.ReplaceAll(placeholder, "{n}", strconv.Itoa(n))
	for rest := text; ; {
		i := strings.Index(rest, ph)
		if i < 0 {
			return false
		}
		rest = rest[i+len(ph):]
		// $1 must not match inside $10.
		if rest == "" || rest[0] < '0' || rest[0] > '9' {
			return true
		}
	}
}

var (
	kindPattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)
	versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
)

// Validate checks that m is well formed, was built for this contract and
// does not claim more than the IR allows.
func (m Manifest) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("adapter %q: %s", m.Kind, fmt.Sprintf(format, args...))
	}
	c := m.Capabilities
	switch {
	case !kindPattern.MatchString(m.Kind):
		return bad("kind must match %s", kindPattern)
	case !versionPattern.MatchString(m.Version):
		return bad("version %q is not MAJOR.MINOR.PATCH", m.Version)
	case m.Interface != InterfaceVersion:
		return bad("implements %q, this gateway needs %q", m.Interface, InterfaceVersion)
	case m.IRVersion != ir.Version:
		return bad("compiles %q, this gateway uses %q", m.IRVersion, ir.Version)
	case m.Dialect == "":
		return bad("dialect is required")
	case strings.Count(m.Placeholder, "{n}") != 1:
		return bad("placeholder must contain {n} once")
	case !c.Rows && !c.Aggregates:
		return bad("supports neither rows nor aggregates")
	case c.FieldHops < 0 || c.FieldHops > ir.MaxPathHops || c.ExistsHops < 0 || c.ExistsHops > ir.MaxPathHops:
		return bad("relationship steps must be 0 to %d", ir.MaxPathHops)
	case slices.Contains(c.Logic, ir.OpExists) != (c.ExistsHops > 0):
		return bad("exists and exists_hops must be declared together")
	case len(c.Types) == 0:
		return bad("supports no types")
	}
	for _, op := range c.Logic {
		if !slices.Contains([]ir.Op{ir.OpAnd, ir.OpOr, ir.OpNot, ir.OpExists}, op) {
			return bad("%q is not a logic operator", op)
		}
	}
	seen := map[schema.Category]bool{}
	for _, t := range c.Types {
		full := FullSupport(t.Category)
		switch {
		case seen[t.Category]:
			return bad("type %s is listed twice", t.Category)
		case !subset(t.Operators, full.Operators), !subset(t.Aggregates, full.Aggregates), !subset(t.Buckets, full.Buckets),
			t.Group && !full.Group, t.Sort && !full.Sort, t.RelativeTime && !full.RelativeTime:
			return bad("type %s claims more than %s allows", t.Category, ir.Version)
		}
		seen[t.Category] = true
	}
	return nil
}

func subset[T comparable](a, b []T) bool {
	return !slices.ContainsFunc(a, func(x T) bool { return !slices.Contains(b, x) })
}

// FullSupport returns everything the IR allows for a type category.
// Adapters can start from it and remove what they do not support.
func FullSupport(c schema.Category) TypeSupport {
	caps := schema.CapabilitiesFor(c, false)
	t := TypeSupport{Category: c, Operators: ir.LeafOperators(c, false), Aggregates: ir.Aggregates(c, false),
		Group: caps.Filter, Sort: caps.Sort, Buckets: []ir.Unit{}}
	switch c {
	case schema.CategoryDate:
		t.Buckets = []ir.Unit{ir.UnitDay, ir.UnitWeek, ir.UnitMonth, ir.UnitQuarter, ir.UnitYear}
		t.RelativeTime = true
	case schema.CategoryTimestamp, schema.CategoryTimestampTZ:
		t.Buckets = []ir.Unit{ir.UnitHour, ir.UnitDay, ir.UnitWeek, ir.UnitMonth, ir.UnitQuarter, ir.UnitYear}
		t.RelativeTime = true
	}
	return t
}

// ResolveTime returns the instant a relative value denotes for q.
func ResolveTime(r *ir.Relative, q *ir.Query, now time.Time) (time.Time, error) {
	loc, err := ir.LoadTimezone(q.Timezone)
	if err != nil {
		return time.Time{}, &Error{Path: "/timezone", Code: CodeNotValidated, Message: err.Error()}
	}
	return r.Resolve(now, loc), nil
}
