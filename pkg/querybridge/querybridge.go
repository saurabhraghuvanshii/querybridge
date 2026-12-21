// Package querybridge runs a QueryBridge gateway inside another Go program.
//
// It is the same gateway as the standalone service, with the same settings,
// API and checks. The host mounts Handler in its own server and needs no
// second process:
//
//	gw, err := querybridge.New(ctx, querybridge.Options{})
//	if err != nil { ... }
//	defer gw.Close()
//	mux.Handle("/querybridge/", http.StripPrefix("/querybridge", asCurrentUser(gw.Handler())))
//
// Requests still need an API key and the QB-Tenant and QB-Subject headers.
// The host adds them after it has authenticated its user, and must replace
// whatever the client sent; examples/embedded shows how. The gateway then
// shares the host's memory: code of the host can read its credentials.
package querybridge

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/gateway"
	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

// Options configure a Gateway.
type Options struct {
	// Settings returns the value of a QB_* setting (docs/development.md) or
	// of an env: credential reference; os.LookupEnv when nil. Settings of the
	// HTTP listener and the log level have no effect here.
	Settings func(name string) (string, bool)
	// Logger receives the gateway's logs; slog.Default() when nil.
	Logger *slog.Logger
	// Adapters are the host's own datasource kinds (docs/adapters/authoring.md).
	// New fails if one is invalid, built for another contract version, or of a
	// kind that is already taken.
	Adapters []adapter.Adapter
}

func (o Options) load() (config.Config, config.Lookup, *slog.Logger, error) {
	lookup, logger := config.Lookup(o.Settings), o.Logger
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if logger == nil {
		logger = slog.Default()
	}
	cfg, err := config.Load(lookup)
	return cfg, lookup, logger, err
}

// Gateway is a running gateway.
type Gateway struct{ gw *gateway.Gateway }

// New builds a gateway. It fails when a setting is invalid, but not when the
// metadata store is down: GET /readyz reports that.
func New(ctx context.Context, o Options) (*Gateway, error) {
	cfg, lookup, logger, err := o.load()
	if err != nil {
		return nil, err
	}
	gw, err := gateway.New(ctx, cfg, lookup, logger, o.Adapters...)
	if err != nil {
		return nil, err
	}
	logger.Info("embedded gateway ready", gw.Summary...)
	return &Gateway{gw}, nil
}

// Handler serves /v1/, /healthz and /readyz.
func (g *Gateway) Handler() http.Handler { return g.gw.Handler }

// Close cancels running queries and closes all database connections. Stop
// the HTTP server first.
func (g *Gateway) Close() { g.gw.Close() }

// Migrate brings the metadata store up to date, like `querybridge migrate`,
// and returns the versions it applied. Several processes may call it at once.
func Migrate(ctx context.Context, o Options) ([]int, error) {
	cfg, _, _, err := o.load()
	if err != nil {
		return nil, err
	}
	return gateway.Migrate(ctx, cfg)
}
