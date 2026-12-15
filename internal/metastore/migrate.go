package metastore

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migrationLockKey is the pg_advisory_lock key serialising migrators
// ("QBMIGRAT" as ASCII bytes).
const migrationLockKey int64 = 0x51424d4947524154

var migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)

// Migration is one embedded, versioned SQL migration.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

// Migration errors. All are fail-closed: the gateway refuses to proceed.
var (
	ErrChecksumMismatch = errors.New("applied migration checksum differs from embedded migration")
	ErrUnknownMigration = errors.New("database has a migration this binary does not know (database is newer)")
	ErrPendingMigration = errors.New("metadata store has pending migrations")
)

// Migrations returns embedded migrations sorted by version. Versions must be
// contiguous from 1 so gaps from bad merges are caught at build/test time.
func Migrations() ([]Migration, error) { return loadMigrations(migrationFS) }

func loadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration %q: name must be NNNN_name.sql", e.Name())
		}
		v, _ := strconv.Atoi(m[1])
		body, err := fs.ReadFile(fsys, "migrations/"+e.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(body)
		out = append(out, Migration{Version: v, Name: m[2], SQL: string(body), Checksum: hex.EncodeToString(sum[:])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, m := range out {
		if m.Version != i+1 {
			return nil, fmt.Errorf("migration versions must be contiguous from 1; found %04d at position %d", m.Version, i+1)
		}
	}
	return out, nil
}

const createMigrationsTable = `CREATE TABLE IF NOT EXISTS qb_meta.schema_migrations (
  version     integer PRIMARY KEY,
  name        text NOT NULL,
  checksum    text NOT NULL,
  applied_at  timestamptz NOT NULL DEFAULT now()
)`

// Migrate applies pending migrations. It holds a session-level advisory lock
// so concurrent gateways cannot interleave, verifies checksums of already
// applied migrations, and applies each pending migration in its own
// transaction. It returns the versions it applied.
func (s *Store) Migrate(ctx context.Context) ([]int, error) {
	if s == nil || s.pool == nil {
		return nil, ErrNotConfigured
	}
	return migrate(ctx, s.pool, migrationFS)
}

func migrate(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]int, error) {
	migrations, err := loadMigrations(fsys)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("metastore: acquire: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLockKey); err != nil {
		return nil, fmt.Errorf("metastore: advisory lock: %w", err)
	}
	defer func() {
		// Use a fresh context: the caller's may already be cancelled.
		_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", migrationLockKey)
	}()

	if _, err := conn.Exec(ctx, createMigrationsTable); err != nil {
		return nil, fmt.Errorf("metastore: create schema_migrations: %w", err)
	}
	applied, err := appliedMigrations(ctx, conn.Conn())
	if err != nil {
		return nil, err
	}
	if err := verifyApplied(applied, migrations); err != nil {
		return nil, err
	}

	var done []int
	for _, m := range migrations {
		if _, ok := applied[m.Version]; ok {
			continue
		}
		err := pgx.BeginFunc(ctx, conn.Conn(), func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				return err
			}
			_, err := tx.Exec(ctx,
				"INSERT INTO qb_meta.schema_migrations (version, name, checksum) VALUES ($1, $2, $3)",
				m.Version, m.Name, m.Checksum)
			return err
		})
		if err != nil {
			return done, fmt.Errorf("metastore: migration %04d_%s: %w", m.Version, m.Name, err)
		}
		done = append(done, m.Version)
	}
	return done, nil
}

func appliedMigrations(ctx context.Context, conn *pgx.Conn) (map[int]string, error) {
	rows, err := conn.Query(ctx, "SELECT version, checksum FROM qb_meta.schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("metastore: read schema_migrations: %w", err)
	}
	applied := map[int]string{}
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		applied[v] = sum
	}
	return applied, rows.Err()
}

func verifyApplied(applied map[int]string, migrations []Migration) error {
	known := map[int]string{}
	for _, m := range migrations {
		known[m.Version] = m.Checksum
	}
	for v, sum := range applied {
		want, ok := known[v]
		if !ok {
			return fmt.Errorf("%w: version %04d", ErrUnknownMigration, v)
		}
		if want != sum {
			return fmt.Errorf("%w: version %04d", ErrChecksumMismatch, v)
		}
	}
	return nil
}

// checkSchema verifies every embedded migration is applied with a matching
// checksum. Used by the readiness probe; it never modifies the database.
func (s *Store) checkSchema(ctx context.Context) error {
	migrations, err := Migrations()
	if err != nil {
		return err
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT to_regclass('qb_meta.schema_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return fmt.Errorf("metastore: probe migrations: %w", err)
	}
	if !exists {
		return ErrPendingMigration
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("metastore: acquire: %w", err)
	}
	defer conn.Release()
	applied, err := appliedMigrations(ctx, conn.Conn())
	if err != nil {
		return err
	}
	if err := verifyApplied(applied, migrations); err != nil {
		return err
	}
	if len(applied) < len(migrations) {
		return ErrPendingMigration
	}
	return nil
}
