//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/health"
	"github.com/saurabhraghuvanshii/querybridge/internal/httpserver"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func openMeta(t *testing.T) *metastore.Store {
	t.Helper()
	s, err := metastore.Open(ctx(t), mustEnv(t, envMetaDSN))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// TestMigrationsIdempotentAndConcurrent runs the migrator from several
// goroutines at once (advisory lock) and again afterwards (no-op).
func TestMigrationsIdempotentAndConcurrent(t *testing.T) {
	s := openMeta(t)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Migrate(ctx(t))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}
	applied, err := s.Migrate(ctx(t))
	if err != nil || len(applied) != 0 {
		t.Fatalf("second migrate applied %v err %v", applied, err)
	}
	var n int
	if err := s.Pool().QueryRow(ctx(t), "SELECT count(*) FROM qb_meta.schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	ms, _ := metastore.Migrations()
	if n != len(ms) {
		t.Fatalf("schema_migrations has %d rows, want %d", n, len(ms))
	}
	if err := s.Check(ctx(t)); err != nil {
		t.Fatalf("readiness after migrate: %v", err)
	}
}

// TestMigrationDriftFailsClosed tampers with schema_migrations and checks
// both the readiness probe and the migrator refuse to proceed.
func TestMigrationDriftFailsClosed(t *testing.T) {
	s := openMeta(t)
	if _, err := s.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	pool := s.Pool()
	var orig string
	if err := pool.QueryRow(ctx(t), "SELECT checksum FROM qb_meta.schema_migrations WHERE version = 1").Scan(&orig); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	exec("UPDATE qb_meta.schema_migrations SET checksum = 'tampered' WHERE version = 1")
	t.Cleanup(func() { exec("UPDATE qb_meta.schema_migrations SET checksum = $1 WHERE version = 1", orig) })
	if err := s.Check(ctx(t)); !errors.Is(err, metastore.ErrChecksumMismatch) {
		t.Fatalf("check with tampered checksum: %v", err)
	}
	if _, err := s.Migrate(ctx(t)); !errors.Is(err, metastore.ErrChecksumMismatch) {
		t.Fatalf("migrate with tampered checksum: %v", err)
	}
	exec("UPDATE qb_meta.schema_migrations SET checksum = $1 WHERE version = 1", orig)

	exec("INSERT INTO qb_meta.schema_migrations (version, name, checksum) VALUES (999, 'future', 'x')")
	t.Cleanup(func() { exec("DELETE FROM qb_meta.schema_migrations WHERE version = 999") })
	if err := s.Check(ctx(t)); !errors.Is(err, metastore.ErrUnknownMigration) {
		t.Fatalf("check with newer database: %v", err)
	}
	exec("DELETE FROM qb_meta.schema_migrations WHERE version = 999")

	exec("DELETE FROM qb_meta.schema_migrations WHERE version = 1")
	t.Cleanup(func() {
		exec(`INSERT INTO qb_meta.schema_migrations (version, name, checksum) VALUES (1, 'datasources', $1)
		      ON CONFLICT (version) DO NOTHING`, orig)
	})
	if err := s.Check(ctx(t)); !errors.Is(err, metastore.ErrPendingMigration) {
		t.Fatalf("check with pending migration: %v", err)
	}
	h := health.NewHandler("querybridge-gateway", "it", 2*time.Second, nil, s)
	rec := httptest.NewRecorder()
	h.Readiness(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with pending migration: %d", rec.Code)
	}
}

func newDS(t *testing.T, tenant, name string) datasource.Datasource {
	t.Helper()
	id, err := datasource.NewID()
	if err != nil {
		t.Fatal(err)
	}
	return datasource.Datasource{ID: id, TenantID: tenant, Name: name, Kind: datasource.KindPostgreSQL,
		Mode: datasource.ModeGenerationOnly, CreatedByApp: "it_app", CreatedBySubject: "it-user"}
}

func uniqueName(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
}

func TestPGStoreTenantScoping(t *testing.T) {
	s := openMeta(t)
	if _, err := s.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	store := datasource.NewPGStore(s.Pool())
	name := uniqueName("it_shop")
	a, err := store.Create(ctx(t), newDS(t, "alpha_outfitters", name))
	if err != nil {
		t.Fatal(err)
	}
	if a.CreatedAt.IsZero() || a.UpdatedAt.IsZero() {
		t.Fatal("timestamps not assigned")
	}
	if _, err := store.Create(ctx(t), newDS(t, "alpha_outfitters", name)); !errors.Is(err, datasource.ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := store.Create(ctx(t), newDS(t, "beta_books", name)); err != nil {
		t.Fatalf("same name in other tenant: %v", err)
	}
	if _, err := store.Get(ctx(t), "beta_books", a.ID); !errors.Is(err, datasource.ErrNotFound) {
		t.Fatalf("cross-tenant get: %v", err)
	}
	got, err := store.Get(ctx(t), "alpha_outfitters", a.ID)
	if err != nil || got.Name != name || got.CredentialRef != nil {
		t.Fatalf("get: %+v %v", got, err)
	}

	for i := range 3 {
		if _, err := store.Create(ctx(t), newDS(t, "gamma_gadgets", uniqueName("page")+string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	after := ""
	for {
		items, next, err := store.List(ctx(t), "gamma_gadgets", datasource.ListOptions{Limit: 2, After: after})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.TenantID != "gamma_gadgets" {
				t.Fatal("list leaked another tenant")
			}
			ids = append(ids, it.ID)
		}
		if next == "" {
			break
		}
		after = next
	}
	if len(ids) < 3 {
		t.Fatalf("paged %d items", len(ids))
	}
}

// TestDatabaseConstraintsBackstopValidation shows the table rejects invalid
// rows even if application validation were bypassed.
func TestDatabaseConstraintsBackstopValidation(t *testing.T) {
	s := openMeta(t)
	if _, err := s.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	store := datasource.NewPGStore(s.Pool())
	secret := "postgres://u:pw@db/x"
	cases := map[string]func(*datasource.Datasource){
		"generation_only with credential": func(d *datasource.Datasource) { ref := "env:X"; d.CredentialRef = &ref },
		"execution without credential":    func(d *datasource.Datasource) { d.Mode = datasource.ModeExecution },
		"raw DSN as credential": func(d *datasource.Datasource) {
			d.Mode = datasource.ModeExecution
			d.CredentialRef = &secret
		},
		"bad tenant":                   func(d *datasource.Datasource) { d.TenantID = "Alpha" },
		"bad id":                       func(d *datasource.Datasource) { d.ID = "1; DROP TABLE x" },
		"bad kind":                     func(d *datasource.Datasource) { d.Kind = "My SQL" },
		"raw DSN as introspection ref": func(d *datasource.Datasource) { d.IntrospectionCredentialRef = &secret },
		"qualified tenant column":      func(d *datasource.Datasource) { c := "shop.tenant_id"; d.TenantColumn = &c },
		"empty tenant column":          func(d *datasource.Datasource) { c := ""; d.TenantColumn = &c },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			d := newDS(t, "alpha_outfitters", uniqueName("bad"))
			mutate(&d)
			_, err := store.Create(ctx(t), d)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Fatalf("expected check_violation, got %v", err)
			}
		})
	}
}

// TestAPIOverPostgres drives the real HTTP stack with the Postgres store.
func TestAPIOverPostgres(t *testing.T) {
	s := openMeta(t)
	if _, err := s.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	k, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kf := auth.KeyFile{Version: 1, Keys: []auth.KeyRecord{{ID: k.KeyID, ApplicationID: "it_app",
		SecretSHA256: k.SecretSHA256, Tenants: []string{"alpha_outfitters", "beta_books"}, Scopes: auth.AllScopes()}}}
	v1 := api.NewHandler(api.Deps{Auth: auth.NewAuthenticator(kf, nil),
		Datasources: datasource.NewPGStore(s.Pool()), Schemas: schema.NewPGRegistry(s.Pool()), Policies: policy.NewPGStore(s.Pool()), Adapters: builtinAdapters(t, nil), Engine: query.FakeEngine{}})
	hh := health.NewHandler("querybridge-gateway", "it", 2*time.Second, nil, s)
	srv := httptest.NewServer(httpserver.NewHandler(hh, v1, nil))
	defer srv.Close()

	call := func(method, path, tenant, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+k.Token)
		req.Header.Set("QB-Tenant", tenant)
		req.Header.Set("QB-Subject", "it-user")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}

	name := uniqueName("api")
	code, ds := call("POST", "/v1/datasources", "alpha_outfitters", `{"name":"`+name+`","kind":"postgresql","tenant_column":"tenant_id"}`)
	if code != 201 || ds["tenant_column"] != "tenant_id" {
		t.Fatalf("create: %d %v", code, ds)
	}
	id := ds["id"].(string)
	if code, _ := call("GET", "/v1/datasources/"+id, "beta_books", ""); code != 404 {
		t.Fatalf("cross-tenant get: %d", code)
	}
	code, m := call("POST", "/v1/queries/generate", "alpha_outfitters", `{"datasource_id":"`+id+`","question":"orders"}`)
	if code != 409 || m["error"].(map[string]any)["code"] != "schema_not_registered" {
		t.Fatalf("generate without schema: %d %v", code, m)
	}
	snap, _ := json.Marshal(discover(t, mustEnv(t, envReadonlyDSN), "shop"))
	if code, m := call("POST", "/v1/datasources/"+id+"/schema/snapshots", "alpha_outfitters", string(snap)); code != 201 {
		t.Fatalf("upload: %d %v", code, m)
	}
	code, m = call("POST", "/v1/queries/generate", "alpha_outfitters", `{"datasource_id":"`+id+`","question":"orders"}`)
	if code != 200 || m["simulated"] != true {
		t.Fatalf("generate: %d %v", code, m)
	}
	q := m["query"].(map[string]any)
	if !strings.Contains(q["text"].(string), `t0."tenant_id" = $1::text`) ||
		q["parameters"].([]any)[0].(map[string]any)["value"] != "alpha_outfitters" {
		t.Fatalf("generate not tenant scoped: %v", q)
	}
	// tenant_column persists, and clearing it is recorded (and warned about).
	if code, m := call("PATCH", "/v1/datasources/"+id, "alpha_outfitters", `{"tenant_column":null}`); code != 200 || m["tenant_column"] != nil {
		t.Fatalf("clear tenant_column: %d %v", code, m)
	}
	code, m = call("POST", "/v1/queries/validate", "alpha_outfitters",
		`{"datasource_id":"`+id+`","ir":{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}]}}`)
	if code != 200 || m["valid"] != true || m["warnings"].([]any)[0].(map[string]any)["code"] != "not_tenant_scoped" {
		t.Fatalf("validate unscoped: %d %v", code, m)
	}
	code, m = call("POST", "/v1/datasources", "alpha_outfitters", `{"name":"x_`+name+`","kind":"postgresql","tenant_id":"beta_books"}`)
	if code != 400 || m["error"].(map[string]any)["code"] != "forbidden_field" {
		t.Fatalf("tenant in body: %d %v", code, m)
	}
	resp, err := http.Get(srv.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("readyz: %d", resp.StatusCode)
	}
}

// builtinAdapters returns the gateway's own registry.
func builtinAdapters(t *testing.T, d adapter.SchemaDiscoverer) *adapter.Registry {
	t.Helper()
	reg, err := builtin.New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}
