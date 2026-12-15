//go:build integration

// Package integration holds tests that require the disposable Compose
// fixture database. Run via scripts/integration.sh, which provisions the
// database and exports the DSNs. Missing DSNs FAIL (not skip) so an
// integration run can never silently pass without a database.
package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/querybridge/internal/health"
	"github.com/saurabhraghuvanshii/querybridge/internal/httpserver"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
)

const (
	envMetaDSN     = "QB_TEST_METADATA_DATABASE_URL"
	envReadonlyDSN = "QB_TEST_READONLY_DATABASE_URL"
)

func mustEnv(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Fatalf("%s is not set; run scripts/integration.sh", key)
	}
	return v
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestMetadataStoreReadiness(t *testing.T) {
	store, err := metastore.Open(ctx(t), mustEnv(t, envMetaDSN))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// Readiness requires all migrations (phase 02); apply them first.
	if _, err := store.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if err := store.Check(ctx(t)); err != nil {
		t.Fatalf("metadata store check failed: %v", err)
	}

	h := health.NewHandler("querybridge-gateway", "it", 2*time.Second, nil, store)
	srv := httptest.NewServer(httpserver.NewHandler(h, nil, nil))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body health.ReadinessResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body.Status != health.StatusReady ||
		body.Checks[metastore.CheckName] != health.CheckOK {
		t.Fatalf("readyz = %d %+v", resp.StatusCode, body)
	}
}

func TestMetadataStoreWrongPasswordFailsClosed(t *testing.T) {
	u, err := url.Parse(mustEnv(t, envMetaDSN))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(u.User.Username(), "definitely-wrong-password")
	store, err := metastore.Open(ctx(t), u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := health.NewHandler("querybridge-gateway", "it", 2*time.Second, nil, store)
	rec := httptest.NewRecorder()
	h.Readiness(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "password") || strings.Contains(rec.Body.String(), u.User.Username()) {
		t.Fatalf("readiness body leaks details: %s", rec.Body.String())
	}
}

func TestReadonlyRoleCanReadSeed(t *testing.T) {
	conn, err := pgx.Connect(ctx(t), mustEnv(t, envReadonlyDSN))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	rows, err := conn.Query(ctx(t),
		"SELECT tenant_id, count(*) FROM shop.orders GROUP BY tenant_id ORDER BY tenant_id")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for rows.Next() {
		var tenant string
		var n int64
		if err := rows.Scan(&tenant, &n); err != nil {
			t.Fatal(err)
		}
		got[tenant] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"alpha_outfitters": 50, "beta_books": 50, "gamma_gadgets": 50}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("got %v want %v", got, want)
		}
	}

	// Values are bound as parameters, never interpolated.
	var revenue string
	err = conn.QueryRow(ctx(t),
		"SELECT sum(total_amount)::text FROM shop.orders WHERE tenant_id = $1 AND status <> 'cancelled'",
		"alpha_outfitters").Scan(&revenue)
	if err != nil || revenue != "8859.83" {
		t.Fatalf("revenue = %q, err = %v", revenue, err)
	}
}

func TestReadonlyRoleCannotWrite(t *testing.T) {
	conn, err := pgx.Connect(ctx(t), mustEnv(t, envReadonlyDSN))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	tests := []struct {
		name     string
		sql      string
		wantCode string
	}{
		// default_transaction_read_only = on for the role.
		{"insert in default tx", "INSERT INTO shop.tenants (id, name, region, created_at) VALUES ('evil_tenant','x','x',now())", "25006"},
		{"delete in default tx", "DELETE FROM shop.orders", "25006"},
		{"ddl in default tx", "CREATE TABLE shop.evil (id int)", "25006"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := conn.Exec(ctx(t), tc.sql)
			assertPgCode(t, err, tc.wantCode)
		})
	}

	// Even if the session escapes read-only mode, privileges deny writes.
	t.Run("insert in explicit read-write tx", func(t *testing.T) {
		tx, err := conn.BeginTx(ctx(t), pgx.TxOptions{AccessMode: pgx.ReadWrite})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		_, err = tx.Exec(ctx(t), "UPDATE shop.orders SET total_amount = 0")
		assertPgCode(t, err, "42501") // insufficient_privilege
	})
}

func TestReadonlyRoleCannotReachMetadataDB(t *testing.T) {
	u, err := url.Parse(mustEnv(t, envReadonlyDSN))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/querybridge_meta"
	conn, err := pgx.Connect(ctx(t), u.String())
	if err == nil {
		_ = conn.Close(context.Background())
		t.Fatal("qb_readonly connected to the metadata database")
	}
	assertPgCode(t, err, "42501")
}

func TestReadonlyStatementTimeout(t *testing.T) {
	conn, err := pgx.Connect(ctx(t), mustEnv(t, envReadonlyDSN))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var timeout string
	if err := conn.QueryRow(ctx(t), "SHOW statement_timeout").Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != "5s" {
		t.Fatalf("statement_timeout = %q, want 5s", timeout)
	}
}

func assertPgCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected PostgreSQL error %s, got %v", code, err)
	}
	if pgErr.Code != code {
		t.Fatalf("expected SQLSTATE %s, got %s (%s)", code, pgErr.Code, pgErr.Message)
	}
}
