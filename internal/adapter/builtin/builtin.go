// Package builtin lists the adapters compiled into the gateway. To add one to
// this repository, append it in New (see docs/adapters/tutorial.md). A host
// passes adapters from other modules as extra (docs/adapters/authoring.md).
package builtin

import (
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/efl"
	"github.com/saurabhraghuvanshii/querybridge/internal/mongodb"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgsql"
)

// New returns the gateway's adapter registry. discover introspects
// PostgreSQL datasources and execute runs queries on them; nil disables
// either. extra are the host's own adapters; they cannot replace a built-in
// one, because a kind may be registered only once.
func New(discover adapter.SchemaDiscoverer, execute adapter.Executor, extra ...adapter.Adapter) (*adapter.Registry, error) {
	return adapter.NewRegistry(append([]adapter.Adapter{
		pgsql.With(discover, execute),
		mongodb.Adapter{},
		efl.Adapter{},
	}, extra...)...)
}
