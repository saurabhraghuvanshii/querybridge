package eval

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgguard"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

const (
	statementTimeout = 3 * time.Second
	resultCap        = 5000 // rows read of any result
)

// Database runs gold queries and queries written by a model. The latter are
// hostile input, so Open accepts nothing but the disposable fixture on this
// machine and a role that cannot write, and every query runs in a read-only
// transaction with timeouts that is rolled back.
type Database struct {
	conn    *pgx.Conn
	Version string
}

// Open connects to the fixture database.
func Open(ctx context.Context, dsn string, schemas []string) (*Database, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("eval: the DSN is not valid") // the error may contain it
	}
	if ip := net.ParseIP(cfg.Host); ip == nil || !ip.IsLoopback() || cfg.Database != "shop_fixture" {
		return nil, errors.New("eval: only the database shop_fixture on a loopback IP address is accepted")
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("eval: connect: %w", err)
	}
	db := &Database{conn: conn}
	err = pgguard.ReadTx(ctx, conn, scope("eval_check"), func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SHOW server_version").Scan(&db.Version); err != nil {
			return err
		}
		r, err := pgguard.CheckRole(ctx, tx, schemas)
		if err == nil && !r.Safe() {
			return fmt.Errorf("the role %s can write or bypass security", r.Role)
		}
		return err
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("eval: %w", err)
	}
	return db, nil
}

// Close closes the connection.
func (db *Database) Close() { _ = db.conn.Close(context.Background()) }

func scope(tenant string) pgguard.Scope {
	return pgguard.Scope{Tenant: tenant, Subject: "eval", StatementTimeout: statementTimeout, LockTimeout: time.Second}
}

// Snapshot introspects schemas, to compare them with the dataset's.
func (db *Database) Snapshot(ctx context.Context, schemas []string) (s schema.Snapshot, err error) {
	err = pgguard.ReadTx(ctx, db.conn, scope("eval_check"), func(tx pgx.Tx) error {
		s, err = introspect.Run(ctx, tx, introspect.Options{Schemas: schemas})
		return err
	})
	return s, err
}

// errQuery is a query that PostgreSQL refused, as opposed to a failure of
// the harness.
type errQuery struct{ code, message string }

func (e *errQuery) Error() string { return "PostgreSQL " + e.code + ": " + e.message }

// Run executes one statement for tenant. Numbers are rounded to digits.
// Only one statement can be sent this way, whatever the text says.
func (db *Database) Run(ctx context.Context, tenant, text string, digits int, args ...any) (out Rows, err error) {
	if db.conn.IsClosed() {
		return out, errors.New("eval: the database connection is closed")
	}
	err = pgguard.ReadTx(ctx, db.conn, scope(tenant), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('timezone', 'UTC', true), set_config('datestyle', 'ISO', true)"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, text, append([]any{pgx.QueryResultFormats{pgx.TextFormatCode}}, args...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		fields := rows.FieldDescriptions()
		for _, f := range fields {
			out.Columns = append(out.Columns, f.Name)
		}
		for rows.Next() {
			if len(out.Rows) == resultCap {
				return &errQuery{"-", "more rows than the evaluation reads"}
			}
			row := make([]string, len(fields))
			for i, v := range rows.RawValues() {
				row[i] = normalize(fields[i].DataTypeOID, v, digits)
			}
			out.Rows = append(out.Rows, row)
		}
		return rows.Err()
	})
	if err == nil {
		return out, nil
	}
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return Rows{}, &errQuery{pe.Code, pe.Message}
	}
	if ctx.Err() == nil && !db.conn.IsClosed() { // for example a "$1" without a value
		return Rows{}, &errQuery{"-", err.Error()}
	}
	return Rows{}, err
}

// RunPlan executes a compiled query of the gateway.
func (db *Database) RunPlan(ctx context.Context, tenant string, q *query.CompiledQuery, digits int) (Rows, error) {
	args := make([]any, len(q.Parameters))
	for i, p := range q.Parameters {
		args[i] = p.Value
	}
	return db.Run(ctx, tenant, q.Text, digits, args...)
}

// normalize writes a value so that equal answers are equal strings: numbers
// of every type alike, a time at midnight UTC like a date, char(n) without
// its padding.
func normalize(oid uint32, v []byte, digits int) string {
	if v == nil {
		return null
	}
	s := string(v)
	switch oid {
	case pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID, pgtype.Float4OID, pgtype.Float8OID, pgtype.NumericOID:
		return number(s, digits)
	case pgtype.TimestampOID, pgtype.TimestamptzOID:
		return strings.TrimSuffix(strings.TrimSuffix(s, "+00"), " 00:00:00")
	case pgtype.BPCharOID:
		return strings.TrimRight(s, " ")
	}
	return s
}
