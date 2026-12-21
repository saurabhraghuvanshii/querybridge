package pgsql

import (
	"context"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Version is the PostgreSQL adapter's version.
const Version = "1.1.0"

// Adapter serves "postgresql" datasources. It supports the whole IR.
type Adapter struct{}

// With returns the PostgreSQL adapter with gateway-side introspection by d
// and execution by x. Without one of them (nil) the adapter does not
// implement that interface.
func With(d adapter.SchemaDiscoverer, x adapter.Executor) adapter.Adapter {
	switch {
	case d != nil && x != nil:
		return struct {
			Adapter
			adapter.SchemaDiscoverer
			adapter.Executor
		}{SchemaDiscoverer: d, Executor: x}
	case d != nil:
		return struct {
			Adapter
			adapter.SchemaDiscoverer
		}{SchemaDiscoverer: d}
	case x != nil:
		return struct {
			Adapter
			adapter.Executor
		}{Executor: x}
	}
	return Adapter{}
}

// Manifest implements adapter.Adapter.
func (Adapter) Manifest() adapter.Manifest {
	c := adapter.Capabilities{
		TenantScope: true, RowFilters: true, Rows: true, Aggregates: true, Having: true, OrderBy: true, NullsFirst: true, Offset: true,
		Arrays: true, CaseInsensitive: true, CaseSensitive: true,
		Logic:     []ir.Op{ir.OpAnd, ir.OpOr, ir.OpNot, ir.OpExists},
		FieldHops: ir.MaxPathHops, ExistsHops: ir.MaxPathHops,
	}
	for _, cat := range schema.AllCategories() {
		c.Types = append(c.Types, adapter.FullSupport(cat))
	}
	return adapter.Manifest{Kind: "postgresql", Version: Version, Interface: adapter.InterfaceVersion,
		IRVersion: ir.Version, Dialect: Dialect, Placeholder: "${n}", Capabilities: c}
}

// Compile implements adapter.Adapter.
func (a Adapter) Compile(ctx context.Context, req adapter.Request) (*adapter.Output, error) {
	if err := adapter.Preflight(ctx, a.Manifest(), req); err != nil {
		return nil, err
	}
	c, err := Compile(req.Query, req.Schema, Options{Now: req.Now, Tenant: req.Tenant, RowFilters: req.RowFilters})
	if err != nil {
		return nil, err
	}
	return &adapter.Output{Text: c.Text, Params: c.Params}, nil
}
