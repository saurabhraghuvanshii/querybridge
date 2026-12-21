// Package adapter defines the contract between the gateway and the code
// that turns validated IR into one query language (PostgreSQL, a MongoDB
// aggregation, an enterprise filter language, ...).
//
// An adapter is trusted Go code compiled into the gateway. It declares what
// it supports in a Manifest and implements one method, Compile. Everything
// that must hold for every language is enforced here, outside the adapter:
// Registry.Compile refuses IR the manifest does not cover before the adapter
// runs, and checks the result afterwards (placeholders, tenant binding).
//
// The contract is versioned by InterfaceVersion. New optional abilities are
// added as separate interfaces (see SchemaDiscoverer), which an adapter may
// implement; changing Adapter or the meaning of a Manifest field needs a new
// version. See docs/adapters/README.md and the conformance package.
package adapter

import (
	"context"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// InterfaceVersion identifies this contract. The registry refuses adapters
// built for another version.
const InterfaceVersion = "qb.adapter/v1"

// Adapter compiles validated IR to one query language. Implementations must
// be deterministic, safe for concurrent use and free of side effects, and
// must return ctx.Err() when ctx is done.
type Adapter interface {
	Manifest() Manifest
	// Compile compiles req.Query, which has passed ir.Check against the
	// schema req.Schema was built from. Problems that the caller can act on
	// are returned as *Error. Values from the query and the tenant must only
	// ever appear in Output.Params, never in Output.Text.
	Compile(ctx context.Context, req Request) (*Output, error)
}

// SchemaDiscoverer is implemented by adapters whose schema the gateway can
// read itself, using a tenant-namespaced credential reference. Datasources
// of other kinds get their schema by snapshot upload.
type SchemaDiscoverer interface {
	Discover(ctx context.Context, tenant, credentialRef string, schemas []string) (schema.Snapshot, error)
}

// Manifest describes an adapter. It is static.
type Manifest struct {
	// Kind is the datasource kind the adapter serves, e.g. "postgresql".
	Kind string `json:"kind"`
	// Version is the adapter's own semantic version.
	Version string `json:"version"`
	// Interface is the contract the adapter implements (InterfaceVersion).
	Interface string `json:"interface"`
	// IRVersion is the IR the adapter compiles (ir.Version).
	IRVersion string `json:"ir_version"`
	// Dialect names the query language in compiled queries.
	Dialect string `json:"dialect"`
	// Placeholder shows how Output.Text refers to parameter n, with "{n}"
	// for the position: "${n}" means $1, $2, ...
	Placeholder  string       `json:"placeholder"`
	Capabilities Capabilities `json:"capabilities"`
}

// Capabilities is what an adapter supports. Anything not listed is refused
// with CodeUnsupported before the adapter is called. A capability may only
// be declared if the adapter implements the IR's exact semantics for it
// (docs/ir/README.md), including nulls.
type Capabilities struct {
	// TenantScope: the adapter can restrict every resource it reads to one
	// tenant. Without it, datasources with a tenant column are refused.
	TenantScope bool `json:"tenant_scope"`
	// RowFilters: the adapter applies Request.RowFilters to every reference
	// to the resources they name. Without it, queries that a policy limits
	// to some rows are refused.
	RowFilters bool `json:"row_filters"`
	// Rows and Aggregates are the two query shapes.
	Rows       bool `json:"rows"`
	Aggregates bool `json:"aggregates"`
	Having     bool `json:"having"`
	OrderBy    bool `json:"order_by"`
	NullsFirst bool `json:"nulls_first"`
	Offset     bool `json:"offset"`
	Arrays     bool `json:"arrays"`
	// CaseInsensitive and CaseSensitive are the text matching modes.
	CaseInsensitive bool `json:"case_insensitive"`
	CaseSensitive   bool `json:"case_sensitive"`
	// Logic lists the supported non-leaf operators: and, or, not, exists.
	Logic []ir.Op `json:"logic"`
	// FieldHops and ExistsHops limit relationship steps; 0 means none.
	FieldHops  int `json:"field_hops"`
	ExistsHops int `json:"exists_hops"`
	// Types lists the column types that may be used at all.
	Types []TypeSupport `json:"types"`
}

// TypeSupport is what an adapter supports for one type category.
type TypeSupport struct {
	Category   schema.Category `json:"category"`
	Operators  []ir.Op         `json:"operators"`
	Aggregates []ir.Func       `json:"aggregates"`
	Group      bool            `json:"group"`
	Sort       bool            `json:"sort"`
	// Buckets lists the group-by truncation units.
	Buckets []ir.Unit `json:"buckets"`
	// RelativeTime allows {"relative": ...} values.
	RelativeTime bool `json:"relative_time"`
}

// Request is one compilation.
type Request struct {
	Query  *ir.Query
	Schema *Schema
	// Now is the evaluation instant for relative time values.
	Now time.Time
	// Tenant, when non-nil, must restrict every resource the query reads.
	Tenant *TenantScope
	// RowFilters maps resource IDs to conditions that every reference to
	// the resource must satisfy: where the query starts, on a related
	// resource (as part of the join, so that a row it excludes counts as
	// missing) and inside exists. They come from the policy. They are
	// validated, only use columns of the resource itself and may use columns
	// that the query's author cannot see. Their literals are parameters.
	RowFilters map[string]*ir.Predicate
}

// TenantScope restricts every resource reference to rows whose Column
// equals Value. Value comes from the authenticated principal, never from IR.
type TenantScope struct {
	Column string
	Value  string
}

// Output is a parameterized query in the adapter's language.
type Output struct {
	Text   string
	Params []Param
}

// Param is one bind parameter. Type is the target system's name for the
// parameter's type. Value is an int64, float64, bool or string (decimals,
// dates and times are exact text).
type Param struct {
	Position int    `json:"position"`
	Type     string `json:"type"`
	Value    any    `json:"value"`
}

// Column describes one output column, in order.
type Column struct {
	Name string  `json:"name"`
	Type ir.Type `json:"type"`
}

// Error codes returned in *Error.
const (
	CodeNotValidated   = "not_validated"
	CodeTenantScope    = "tenant_scope_unavailable"
	CodeUnsafeJoin     = "unsafe_join"
	CodeSchemaMismatch = "schema_mismatch"
	CodeUnsupported    = "unsupported_by_adapter"
)

// Error is a compilation failure located by a JSON pointer into the IR.
// CodeTenantScope, CodeUnsafeJoin and CodeUnsupported are reported to the
// caller as issues with the IR; other codes mean a bug and are internal.
type Error struct {
	Path    string
	Code    string
	Message string
}

func (e *Error) Error() string { return "adapter: " + e.Code + " at " + e.Path + ": " + e.Message }

// Columns returns q's output columns, which are the same for every adapter.
// q must be validated.
func Columns(q *ir.Query) ([]Column, error) {
	var out []Column
	add := func(f *ir.FieldRef, as string) error {
		r := f.Resolved()
		if r == nil {
			return &Error{Code: CodeNotValidated, Message: "field was not resolved by validation"}
		}
		if as == "" {
			as = f.Column
		}
		out = append(out, Column{Name: as, Type: r.Type})
		return nil
	}
	for i := range q.Select {
		if err := add(&q.Select[i].Field, q.Select[i].As); err != nil {
			return nil, err
		}
	}
	for i := range q.GroupBy {
		if err := add(&q.GroupBy[i].Field, q.GroupBy[i].As); err != nil {
			return nil, err
		}
	}
	for i := range q.Aggregates {
		a := &q.Aggregates[i]
		var in ir.Type
		if a.Field != nil {
			r := a.Field.Resolved()
			if r == nil {
				return nil, &Error{Code: CodeNotValidated, Message: "field was not resolved by validation"}
			}
			in = r.Type
		}
		out = append(out, Column{Name: a.As, Type: ir.AggregateType(a.Fn, in)})
	}
	return out, nil
}
