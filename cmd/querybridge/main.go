// Command querybridge runs the QueryBridge gateway.
//
// Usage:
//
//	querybridge                 # serve HTTP (configured via QB_* env vars)
//	querybridge -healthcheck    # probe the local /healthz endpoint; exit 0 if healthy
//	querybridge -version        # print version and exit
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/buildinfo"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/health"
	"github.com/saurabhraghuvanshii/querybridge/internal/httpserver"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr, nil); err != nil {
		fmt.Fprintln(os.Stderr, "querybridge:", err)
		os.Exit(1)
	}
}

// run is the testable entry point. If ready is non-nil, the bound listener
// address is sent on it once the server is accepting connections.
func run(ctx context.Context, args []string, lookup config.Lookup, stdout, stderr io.Writer, ready chan<- string) error {
	fs := flag.NewFlagSet("querybridge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print version and exit")
	healthcheck := fs.Bool("healthcheck", false, "probe the local /healthz endpoint and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintf(stdout, "%s %s (%s)\n", buildinfo.ServiceName, buildinfo.Version, buildinfo.Commit)
		return err
	}

	cfg, err := config.Load(lookup)
	if err != nil {
		return err
	}
	if *healthcheck {
		return probe(ctx, cfg.HTTPAddr)
	}

	logger := newLogger(stdout, cfg.LogLevel)

	var check health.Check = metastore.NotConfiguredCheck{}
	if cfg.MetadataDSN != "" {
		store, err := metastore.Open(ctx, cfg.MetadataDSN)
		if err != nil {
			return err
		}
		defer store.Close()
		check = store
	} else {
		logger.Warn("metadata store not configured; /readyz will report not_ready",
			"env", config.EnvMetadataDSN)
	}

	hh := health.NewHandler(buildinfo.ServiceName, buildinfo.Version, cfg.ReadinessTimeout, logger, check)
	srv := httpserver.NewServer(cfg.HTTPAddr, httpserver.NewHandler(hh, logger), cfg.ReadHeaderTimeout, logger)

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	logger.Info("gateway starting",
		"addr", ln.Addr().String(),
		"version", buildinfo.Version,
		"metadata_store", config.RedactDSN(cfg.MetadataDSN),
		"readiness_checks", hh.CheckNames())

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	if ready != nil {
		ready <- ln.Addr().String()
	}

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	logger.Info("gateway shutting down", "timeout", cfg.ShutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	logger.Info("gateway stopped")
	return nil
}

func newLogger(w io.Writer, level string) *slog.Logger {
	var l slog.Level
	_ = l.UnmarshalText([]byte(level)) // validated by config.Load
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l}))
}

// probe is used as the container HEALTHCHECK (the runtime image has no shell
// or curl). Wildcard listen addresses are probed via loopback.
func probe(ctx context.Context, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: status %d", resp.StatusCode)
	}
	return nil
}
