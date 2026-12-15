package introspect

import (
	"context"
	"errors"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// ErrBusy is returned when the gateway is already running its maximum
// number of concurrent introspections.
var ErrBusy = errors.New("introspect: too many concurrent introspections")

// GatewayDiscoverer introspects datasources on behalf of tenants using
// tenant-namespaced credential references. It bounds concurrency and total
// duration; secrets are resolved per call and never retained or logged.
type GatewayDiscoverer struct {
	Resolver credentials.Resolver
	Timeout  time.Duration
	sem      chan struct{}
}

// NewGatewayDiscoverer returns a discoverer allowing maxConcurrent
// simultaneous introspections, each bounded by timeout.
func NewGatewayDiscoverer(r credentials.Resolver, maxConcurrent int, timeout time.Duration) *GatewayDiscoverer {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return &GatewayDiscoverer{Resolver: r, Timeout: timeout, sem: make(chan struct{}, maxConcurrent)}
}

// Discover implements api.Discoverer.
func (g *GatewayDiscoverer) Discover(ctx context.Context, tenant, ref string, schemas []string) (schema.Snapshot, error) {
	select {
	case g.sem <- struct{}{}:
		defer func() { <-g.sem }()
	default:
		return schema.Snapshot{}, ErrBusy
	}
	dsn, err := g.Resolver.Resolve(tenant, ref)
	if err != nil {
		return schema.Snapshot{}, err
	}
	if g.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.Timeout)
		defer cancel()
	}
	return Discover(ctx, dsn, Options{Schemas: schemas})
}
