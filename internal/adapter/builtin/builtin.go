// Package builtin lists the adapters compiled into the gateway. To add your
// own, append it in New (see docs/adapters/tutorial.md).
package builtin

import (
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/efl"
	"github.com/saurabhraghuvanshii/querybridge/internal/mongodb"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgsql"
)

// New returns the gateway's adapter registry. postgres introspects
// PostgreSQL datasources; nil disables gateway-side discovery.
func New(postgres adapter.SchemaDiscoverer) (*adapter.Registry, error) {
	var pg adapter.Adapter = pgsql.Adapter{}
	if postgres != nil {
		pg = pgsql.WithDiscovery(postgres)
	}
	return adapter.NewRegistry(
		pg,
		mongodb.Adapter{},
		efl.Adapter{},
	)
}
