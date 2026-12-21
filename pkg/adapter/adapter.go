// Package adapter is the public contract for adapters written outside this
// repository. An adapter turns a validated qb.ir/v1 query into the text and
// parameters of one query language.
//
// Everything here is an alias of, or a thin wrapper around, the types the
// gateway itself uses, so an adapter from another module is the same thing to
// the gateway as a built-in one. Only what Compile needs is exported.
//
// An adapter is trusted code: it is compiled into the program that hosts the
// gateway and runs with that program's rights. The guide is
// docs/adapters/authoring.md. Package conformance has the test suite. What
// may change in this package is in docs/compatibility.md.
package adapter

import (
	"context"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
)

// InterfaceVersion is the version of this contract. Put it in
// Manifest.Interface: a gateway refuses adapters built for another version.
const InterfaceVersion = adapter.InterfaceVersion

type (
	// Adapter compiles validated queries. Implementations must be
	// deterministic, safe for concurrent use and free of side effects.
	Adapter = adapter.Adapter
	// Manifest describes an adapter. It must not change while the gateway runs.
	Manifest = adapter.Manifest
	// Capabilities is what an adapter supports. The gateway refuses queries
	// that need anything else before it calls the adapter.
	Capabilities = adapter.Capabilities
	// TypeSupport is what an adapter supports for one column category.
	TypeSupport = adapter.TypeSupport
	// Request is one compilation: Query, Schema, Now, Tenant and RowFilters.
	// Tenant and RowFilters must restrict every use of a resource.
	Request = adapter.Request
	// TenantScope restricts a resource to rows whose Column equals Value.
	TenantScope = adapter.TenantScope
	// Output is a query text with its parameters. Values belong in Params.
	Output = adapter.Output
	// Param is one bind parameter; positions are 1..n.
	Param = adapter.Param
	// Schema gives access to all columns and relationships of a datasource.
	Schema = adapter.Schema
	// Hop is one relationship step, as returned by Schema.Follow.
	Hop = adapter.Hop
	// Error is a compilation failure at a JSON pointer into the query.
	Error = adapter.Error
)

// Codes for Error.Code. CodeUnsupported, CodeTenantScope and CodeUnsafeJoin
// are reported to the caller as problems of the query. The others mean a bug.
const (
	CodeUnsupported    = adapter.CodeUnsupported
	CodeTenantScope    = adapter.CodeTenantScope
	CodeUnsafeJoin     = adapter.CodeUnsafeJoin
	CodeSchemaMismatch = adapter.CodeSchemaMismatch
	CodeNotValidated   = adapter.CodeNotValidated
)

// Preflight must be the first call in Compile. It returns an error if ctx is
// done, req is incomplete or the query needs something m does not declare.
func Preflight(ctx context.Context, m Manifest, req Request) error {
	return adapter.Preflight(ctx, m, req)
}

// FullSupport returns everything the IR allows for a category. Start from it
// and remove what the target cannot do with the IR's exact meaning.
func FullSupport(c Category) TypeSupport { return adapter.FullSupport(c) }

// ResolveTime returns the instant a relative value such as "7 days ago"
// denotes, in the query's time zone. now is Request.Now.
func ResolveTime(r *Relative, q *Query, now time.Time) (time.Time, error) {
	return adapter.ResolveTime(r, q, now)
}

// UnsafeJoin is the error for following h to one row when h.Unique is false.
func UnsafeJoin(h Hop, path string) *Error { return adapter.UnsafeJoin(h, path) }
