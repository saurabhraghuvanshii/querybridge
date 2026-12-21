// Package builtin lists the adapters compiled into the gateway. To add your
// own, append it in New (see docs/adapters/tutorial.md).
package builtin

import (
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/efl"
	"github.com/saurabhraghuvanshii/querybridge/internal/mongodb"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgsql"
)

// New returns the gateway's adapter registry. discover introspects
// PostgreSQL datasources and execute runs queries on them; nil disables
// either.
func New(discover adapter.SchemaDiscoverer, execute adapter.Executor) (*adapter.Registry, error) {
	return adapter.NewRegistry(
		pgsql.With(discover, execute),
		mongodb.Adapter{},
		efl.Adapter{},
	)
}
