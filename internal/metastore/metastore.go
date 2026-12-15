// Package metastore owns the connection to the QueryBridge control-plane
// metadata database (PostgreSQL + pgvector). It holds schema registry and
// index metadata in later phases; it must never hold customer row data.
//
// It provides connection lifecycle, embedded schema migrations and a
// readiness probe.
package metastore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// CheckName is the readiness check identifier for the metadata store.
const CheckName = "metadata_store"

// ErrNotConfigured is returned by the readiness probe when no DSN was given.
var ErrNotConfigured = errors.New("metadata store not configured")

// Pool limits are deliberately small for the phase 01 control plane; they
// are revisited with measurements in the reliability phase.
const (
	maxConns          = 4
	maxConnIdleTime   = 5 * time.Minute
	healthCheckPeriod = 30 * time.Second
	connectTimeout    = 5 * time.Second
)

// Store wraps a pgx pool for the metadata database.
type Store struct {
	pool *pgxpool.Pool
}

// Open parses dsn and creates a lazily-connecting pool. It does not block on
// the database being reachable, so the gateway can start and report
// not-ready instead of crash-looping. Errors never include the DSN.
func Open(ctx context.Context, dsn string) (*Store, error) {
	if dsn == "" {
		return nil, ErrNotConfigured
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("metastore: invalid connection string")
	}
	cfg.MaxConns = maxConns
	cfg.MaxConnIdleTime = maxConnIdleTime
	cfg.HealthCheckPeriod = healthCheckPeriod
	cfg.ConnConfig.ConnectTimeout = connectTimeout
	// The control plane identifies itself in pg_stat_activity.
	cfg.ConnConfig.RuntimeParams["application_name"] = "querybridge-gateway"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("metastore: create pool: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Name implements health.Check.
func (s *Store) Name() string { return CheckName }

// Check implements health.Check by verifying connectivity, that the pgvector
// extension is installed, and that every embedded migration is applied with
// a matching checksum (pending or unknown migrations fail closed).
func (s *Store) Check(ctx context.Context) error {
	if s == nil || s.pool == nil {
		return ErrNotConfigured
	}
	var hasVector bool
	err := s.pool.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector')").Scan(&hasVector)
	if err != nil {
		return fmt.Errorf("metastore: probe: %w", err)
	}
	if !hasVector {
		return errors.New("metastore: pgvector extension not installed")
	}
	return s.checkSchema(ctx)
}

// Pool exposes the connection pool to repositories in other modules.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Close releases pool resources. It is safe on a nil Store.
func (s *Store) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

// NotConfiguredCheck is registered when no metadata DSN is configured so
// readiness fails closed with an explicit, named check.
type NotConfiguredCheck struct{}

// Name implements health.Check.
func (NotConfiguredCheck) Name() string { return CheckName }

// Check implements health.Check.
func (NotConfiguredCheck) Check(context.Context) error { return ErrNotConfigured }
