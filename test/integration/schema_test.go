//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// envAdminDSN is a superuser DSN for shop_fixture in the DISPOSABLE
// environment, used only to create throwaway roles and scratch schemas.
const envAdminDSN = "QB_TEST_ADMIN_DATABASE_URL"

var update = flag.Bool("update", false, "rewrite golden files")

const goldenShop = "testdata/shop_schema.golden.json"

func randSuffix(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func adminConn(t *testing.T) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(ctx(t), mustEnv(t, envAdminDSN))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func exec(t *testing.T, c *pgx.Conn, sql string) {
	t.Helper()
	if _, err := c.Exec(ctx(t), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// withUser returns dsn with different credentials.
func withUser(t *testing.T, dsn, user, password string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, password)
	return u.String()
}

func discover(t *testing.T, dsn string, schemas ...string) schema.Snapshot {
	t.Helper()
	s, err := introspect.Discover(ctx(t), dsn, introspect.Options{Schemas: schemas})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	return s
}

// TestIntrospectShopMatchesFixture: acceptance — introspection of the
// disposable database matches the fixture schema. Explicit assertions are
// checked first (so a wrong golden file cannot hide a bug), then the full
// normalized document is compared with the reviewed golden file.
func TestIntrospectShopMatchesFixture(t *testing.T) {
	snap := discover(t, mustEnv(t, envReadonlyDSN), "shop")
	idx := snap.Index()
	var ids []string
	for _, r := range snap.Resources {
		ids = append(ids, r.ID)
	}
	want := []string{"shop.customers", "shop.order_items", "shop.orders", "shop.products", "shop.refunds", "shop.tenants"}
	if !slices.Equal(ids, want) {
		t.Fatalf("resources = %v, want %v", ids, want)
	}
	if len(snap.Warnings) != 0 {
		t.Fatalf("qb_readonly can read everything in shop; warnings: %v", snap.Warnings)
	}
	oi := idx["shop.order_items"]
	if oi.PrimaryKey == nil || !slices.Equal(oi.PrimaryKey.Columns, []string{"order_id", "line_no"}) {
		t.Fatalf("order_items composite PK: %+v", oi.PrimaryKey)
	}
	col := func(res, name string) schema.Column {
		for _, c := range idx[res].Columns {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("column %s.%s missing", res, name)
		return schema.Column{}
	}
	if c := col("shop.customers", "country"); !c.Nullable || c.Category != schema.CategoryText || c.Type != "character(2)" ||
		!strings.Contains(c.Description, "ISO 3166-1") {
		t.Fatalf("customers.country: %+v", c)
	}
	if c := col("shop.orders", "status"); c.Category != schema.CategoryEnum || c.Enum != "shop.order_status" {
		t.Fatalf("orders.status: %+v", c)
	}
	if c := col("shop.orders", "total_amount"); c.Category != schema.CategoryDecimal || c.Type != "numeric(12,2)" || !c.HasDefault {
		t.Fatalf("orders.total_amount: %+v", c)
	}
	if c := col("shop.customers", "tier"); !c.HasDefault || c.Enum != "shop.customer_tier" {
		t.Fatalf("customers.tier: %+v", c)
	}
	enums := map[string][]string{}
	for _, e := range snap.Enums {
		enums[e.ID] = e.Values
	}
	if !slices.Equal(enums["shop.order_status"], []string{"pending", "paid", "shipped", "delivered", "cancelled", "refunded"}) ||
		!slices.Equal(enums["shop.customer_tier"], []string{"standard", "silver", "gold"}) {
		t.Fatalf("enums: %v", enums)
	}
	rels := map[string]schema.Relationship{}
	for _, r := range snap.Relationships {
		rels[r.ID] = r
	}
	if len(rels) != 6 {
		t.Fatalf("expected 6 foreign keys, got %d: %v", len(rels), rels)
	}
	fk := rels["shop.orders.orders_tenant_id_customer_id_fkey"]
	if fk.To.Resource != "shop.customers" || !slices.Equal(fk.From.Columns, []string{"tenant_id", "customer_id"}) ||
		!slices.Equal(fk.To.Columns, []string{"tenant_id", "id"}) || fk.Cardinality != schema.ManyToOne || fk.Optional {
		t.Fatalf("orders->customers composite FK: %+v", fk)
	}
	for _, id := range []string{"shop.order_items.order_items_tenant_id_order_id_fkey", "shop.order_items.order_items_tenant_id_product_id_fkey",
		"shop.refunds.refunds_tenant_id_order_id_fkey", "shop.customers.customers_tenant_id_fkey", "shop.products.products_tenant_id_fkey"} {
		if _, ok := rels[id]; !ok {
			t.Fatalf("relationship %s missing", id)
		}
	}
	orders := idx["shop.orders"]
	var idxNames []string
	for _, x := range orders.Indexes {
		idxNames = append(idxNames, x.Name)
	}
	if !slices.Contains(idxNames, "orders_tenant_placed_at_idx") || !slices.Contains(idxNames, "orders_pkey") {
		t.Fatalf("orders indexes: %v", idxNames)
	}
	if len(orders.Checks) != 1 || !strings.Contains(orders.Checks[0].Expression, "total_amount >= ") {
		t.Fatalf("orders checks: %+v", orders.Checks)
	}
	if !strings.Contains(idx["shop.customers"].Description, "shoppers or buyers") {
		t.Fatalf("table comment: %q", idx["shop.customers"].Description)
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.MkdirAll(filepath.Dir(goldenShop), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenShop, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wantGolden, err := os.ReadFile(goldenShop)
	if err != nil {
		t.Fatalf("golden file missing (run with -update and review it): %v", err)
	}
	if string(got) != string(wantGolden) {
		t.Fatalf("introspection differs from %s; rerun with -update and review the diff", goldenShop)
	}
	// Repeated introspection is byte-for-byte deterministic.
	if again := discover(t, mustEnv(t, envReadonlyDSN), "shop"); schema.ContentHash(again) != schema.ContentHash(snap) {
		t.Fatal("introspection is not deterministic")
	}
}

// TestPermissionScopedDiscovery: acceptance — a role sees only what it is
// granted, and nothing it cannot read leaks through names, comments, keys,
// indexes, relationships, enums or warnings.
func TestPermissionScopedDiscovery(t *testing.T) {
	admin := adminConn(t)
	suffix := randSuffix(t)
	limited, noUsage := "qb_it_limited_"+suffix, "qb_it_nousage_"+suffix
	pw := "pw_" + randSuffix(t)
	t.Cleanup(func() {
		for _, r := range []string{limited, noUsage} {
			_, _ = admin.Exec(context.Background(), "DROP OWNED BY "+r)
			_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+r)
		}
	})
	for _, r := range []string{limited, noUsage} {
		exec(t, admin, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' NOINHERIT", r, pw))
		exec(t, admin, "GRANT CONNECT ON DATABASE shop_fixture TO "+r)
	}
	exec(t, admin, "GRANT USAGE ON SCHEMA shop TO "+limited)
	exec(t, admin, "GRANT SELECT ON shop.products TO "+limited)
	exec(t, admin, "GRANT SELECT (id, tenant_id, status, placed_at) ON shop.orders TO "+limited)

	adminDSN := mustEnv(t, envAdminDSN)
	snap := discover(t, withUser(t, adminDSN, limited, pw), "shop", "does_not_exist")
	var ids []string
	for _, r := range snap.Resources {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"shop.orders", "shop.products"}) {
		t.Fatalf("visible resources = %v", ids)
	}
	orders := snap.Index()["shop.orders"]
	var cols []string
	for _, c := range orders.Columns {
		cols = append(cols, c.Name)
	}
	if !slices.Equal(cols, []string{"id", "tenant_id", "status", "placed_at"}) {
		t.Fatalf("visible orders columns = %v", cols)
	}
	if len(snap.Relationships) != 0 {
		t.Fatalf("relationships to unreadable tables leaked: %+v", snap.Relationships)
	}
	if len(orders.Checks) != 0 {
		t.Fatalf("check on unreadable column leaked: %+v", orders.Checks)
	}
	var idxNames []string
	for _, x := range orders.Indexes {
		idxNames = append(idxNames, x.Name)
	}
	if !slices.Equal(idxNames, []string{"orders_pkey", "orders_tenant_id_id_key", "orders_tenant_placed_at_idx"}) {
		t.Fatalf("orders indexes = %v", idxNames)
	}
	if len(snap.Enums) != 1 || snap.Enums[0].ID != "shop.order_status" {
		t.Fatalf("enums = %+v", snap.Enums)
	}
	raw, _ := json.Marshal(snap)
	doc := string(raw)
	for _, hidden := range []string{`"customers"`, `"shop.customers"`, `"total_amount"`, `"customer_id"`, `"email"`,
		`"order_items"`, `"refunds"`, `"tenants"`, "customer_tier", "Sum of line amounts", "orders_tenant_customer_idx",
		"orders_tenant_id_customer_id_fkey", "orders_total_amount_check", `"currency"`} {
		if strings.Contains(doc, hidden) {
			t.Fatalf("unreadable object %s leaked into the snapshot", hidden)
		}
	}
	if len(snap.Warnings) != 2 || !strings.Contains(snap.Warnings[0], `"does_not_exist"`) ||
		!strings.Contains(snap.Warnings[1], "omitted") {
		t.Fatalf("warnings = %v", snap.Warnings)
	}

	// No USAGE on the schema: nothing visible, reported like a missing schema.
	_, err := introspect.Discover(ctx(t), withUser(t, adminDSN, noUsage, pw), introspect.Options{Schemas: []string{"shop"}})
	if !errors.Is(err, introspect.ErrNothingVisible) {
		t.Fatalf("role without usage: %v", err)
	}

	// Introspection runs read-only: the session cannot write even when the
	// role could (admin is a superuser).
	tx, err := admin.BeginTx(ctx(t), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := introspect.Run(ctx(t), tx, introspect.Options{Schemas: []string{"shop"}}); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx(t), "CREATE TABLE shop.should_fail (id int)")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "25006" {
		t.Fatalf("write in introspection transaction: %v", err)
	}
}

// TestSchemaChangeVersioningAndDiff: acceptance — a schema change produces a
// new registry version with an accurate diff; an unchanged schema does not;
// overrides survive and report stale references; stored snapshots are
// immutable and integrity-checked.
func TestSchemaChangeVersioningAndDiff(t *testing.T) {
	admin := adminConn(t)
	adminDSN := mustEnv(t, envAdminDSN)
	scratch := "qb_it_scratch_" + randSuffix(t)
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+scratch+" CASCADE") })
	exec(t, admin, "CREATE SCHEMA "+scratch)
	exec(t, admin, fmt.Sprintf(`CREATE TABLE %[1]s.a (id int PRIMARY KEY, name text);
		CREATE TABLE %[1]s.b (id int PRIMARY KEY, a_id int REFERENCES %[1]s.a (id));`, scratch))

	meta := openMeta(t)
	if _, err := meta.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	ds := newDS(t, "alpha_outfitters", uniqueName("scratch"))
	if _, err := datasource.NewPGStore(meta.Pool()).Create(ctx(t), ds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = meta.Pool().Exec(context.Background(), "DELETE FROM qb_meta.datasources WHERE id = $1", ds.ID)
	})
	reg := schema.NewPGRegistry(meta.Pool())
	by := schema.Actor{App: "it_app", Subject: "it"}
	put := func(s schema.Snapshot) (schema.SnapshotMeta, bool) {
		t.Helper()
		m, created, err := reg.PutSnapshot(ctx(t), "alpha_outfitters", ds.ID, schema.MethodIntrospection, s, by)
		if err != nil {
			t.Fatal(err)
		}
		return m, created
	}

	v1 := discover(t, adminDSN, scratch)
	if m, created := put(v1); !created || m.Version != 1 {
		t.Fatalf("v1: %+v %v", m, created)
	}
	if m, created := put(discover(t, adminDSN, scratch)); created || m.Version != 1 {
		t.Fatalf("unchanged schema created a version: %+v", m)
	}

	// Overrides referencing objects that will disappear.
	o := schema.Overrides{Resources: map[string]schema.ResourceOverride{
		scratch + ".b": {Columns: map[string]schema.ColumnOverride{"a_id": {Synonyms: []string{"parent"}}}}}}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.PutOverrides(ctx(t), "alpha_outfitters", ds.ID, 0, o, by); err != nil {
		t.Fatal(err)
	}

	exec(t, admin, fmt.Sprintf(`ALTER TABLE %[1]s.a ADD COLUMN email text;
		ALTER TABLE %[1]s.a ALTER COLUMN name SET NOT NULL;
		COMMENT ON TABLE %[1]s.a IS 'Parents';
		ALTER TABLE %[1]s.b DROP COLUMN a_id;
		CREATE TABLE %[1]s.c (id bigint PRIMARY KEY);`, scratch))
	v2snap := discover(t, adminDSN, scratch)
	m2, created := put(v2snap)
	if !created || m2.Version != 2 {
		t.Fatalf("v2: %+v %v", m2, created)
	}

	r1, err := reg.GetSnapshot(ctx(t), "alpha_outfitters", ds.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := reg.GetSnapshot(ctx(t), "alpha_outfitters", ds.ID, 0)
	if err != nil || r2.Version != 2 {
		t.Fatalf("latest: %v %d", err, r2.Version)
	}
	d := schema.Compare(r1.Document, r2.Document)
	a, b := scratch+".a", scratch+".b"
	if !slices.Equal(d.AddedResources, []string{scratch + ".c"}) || len(d.RemovedResources) != 0 ||
		!slices.Equal(d.RemovedRelationships, []string{b + ".b_a_id_fkey"}) {
		t.Fatalf("diff: %+v", d)
	}
	changes := map[string]schema.ResourceChange{}
	for _, c := range d.ChangedResources {
		changes[c.ID] = c
	}
	ca, cb := changes[a], changes[b]
	if !slices.Equal(ca.AddedColumns, []string{"email"}) || !slices.Equal(ca.Changed, []string{"description"}) ||
		len(ca.ChangedColumns) != 1 || ca.ChangedColumns[0].Name != "name" ||
		!slices.Equal(ca.ChangedColumns[0].Changed, []string{"nullable"}) {
		t.Fatalf("change a: %+v", ca)
	}
	if !slices.Equal(cb.RemovedColumns, []string{"a_id"}) || len(cb.ChangedColumns) != 0 {
		t.Fatalf("change b: %+v", cb)
	}

	// Overrides survive re-introspection; the stale one is reported.
	ov, err := reg.GetOverrides(ctx(t), "alpha_outfitters", ds.ID)
	if err != nil || ov.Revision != 1 {
		t.Fatalf("overrides: %v %+v", err, ov)
	}
	eff := schema.Merge(r2.Document, ov.Overrides, r2.Version, ov.Revision)
	if len(eff.Issues) != 1 || eff.Issues[0].Path != "resources."+b+".columns.a_id" {
		t.Fatalf("issues: %+v", eff.Issues)
	}

	// Tenant scoping in the registry.
	if _, err := reg.GetSnapshot(ctx(t), "beta_books", ds.ID, 0); !errors.Is(err, schema.ErrNotFound) {
		t.Fatalf("cross-tenant get: %v", err)
	}
	if _, _, err := reg.PutSnapshot(ctx(t), "beta_books", ds.ID, schema.MethodUpload, v1, by); !errors.Is(err, schema.ErrNotFound) {
		t.Fatalf("cross-tenant put: %v", err)
	}
	if _, err := reg.PutOverrides(ctx(t), "alpha_outfitters", ds.ID, 0, o, by); !errors.Is(err, schema.ErrRevisionConflict) {
		t.Fatalf("revision conflict: %v", err)
	}

	// Concurrent writers of the same new content create exactly one version.
	exec(t, admin, fmt.Sprintf("ALTER TABLE %s.c ADD COLUMN note text", scratch))
	v3snap := discover(t, adminDSN, scratch)
	var wg sync.WaitGroup
	var mu sync.Mutex
	createdCount := 0
	for range 4 {
		wg.Go(func() {
			_, created, err := reg.PutSnapshot(context.Background(), "alpha_outfitters", ds.ID, schema.MethodIntrospection, v3snap, by)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			if created {
				createdCount++
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	if createdCount != 1 {
		t.Fatalf("concurrent identical puts created %d versions", createdCount)
	}

	// Snapshots are immutable; a tampered document fails the integrity check.
	_, err = meta.Pool().Exec(ctx(t), `UPDATE qb_meta.schema_snapshots SET method = 'upload' WHERE datasource_id = $1`, ds.ID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23000" {
		t.Fatalf("update of snapshot allowed: %v", err)
	}
	tamper := `ALTER TABLE qb_meta.schema_snapshots DISABLE TRIGGER schema_snapshots_no_update;
		UPDATE qb_meta.schema_snapshots SET document = jsonb_set(document, '{resources,0,description}', '"tampered"')
		  WHERE datasource_id = '` + ds.ID + `' AND version = 1;
		ALTER TABLE qb_meta.schema_snapshots ENABLE TRIGGER schema_snapshots_no_update;`
	if _, err := meta.Pool().Exec(ctx(t), tamper); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.GetSnapshot(ctx(t), "alpha_outfitters", ds.ID, 1); !errors.Is(err, schema.ErrIntegrity) {
		t.Fatalf("tampering not detected: %v", err)
	}
}

// TestGatewayDiscoveryOverPostgres drives the HTTP API end to end: gateway
// side discovery with a tenant-namespaced reference, CLI-style upload of the
// same schema (identical content hash, no new version), effective schema,
// and tenant isolation.
func TestGatewayDiscoveryOverPostgres(t *testing.T) {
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
	env := map[string]string{"QB_DSN_ALPHA_OUTFITTERS__SHOP": mustEnv(t, envReadonlyDSN)}
	disc := introspect.NewGatewayDiscoverer(credentials.Resolver{LookupEnv: func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}}, 2, 30*time.Second)
	srv := httptest.NewServer(api.NewHandler(api.Deps{Auth: auth.NewAuthenticator(kf, nil),
		Datasources: datasource.NewPGStore(s.Pool()), Schemas: schema.NewPGRegistry(s.Pool()), Policies: policy.NewPGStore(s.Pool()),
		Adapters: builtinAdapters(t, disc), Engine: query.FakeEngine{}}))
	defer srv.Close()

	call := func(method, path, tenant, body string) (int, map[string]any, string) {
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
		var raw json.RawMessage
		_ = json.NewDecoder(resp.Body).Decode(&raw)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return resp.StatusCode, m, string(raw)
	}

	name := uniqueName("disc")
	code, ds, raw := call("POST", "/v1/datasources", "alpha_outfitters",
		`{"name":"`+name+`","kind":"postgresql","introspection_credential_ref":"env:QB_DSN_ALPHA_OUTFITTERS__SHOP"}`)
	if code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	id := ds["id"].(string)
	base := "/v1/datasources/" + id + "/schema"
	t.Cleanup(func() {
		_, _ = s.Pool().Exec(context.Background(), "DELETE FROM qb_meta.datasources WHERE id = $1", id)
	})

	code, m, raw := call("POST", base+"/discover", "alpha_outfitters", `{"schemas":["shop"]}`)
	if code != 201 || m["snapshot"].(map[string]any)["resource_count"] != float64(6) {
		t.Fatalf("discover: %d %s", code, raw)
	}
	gatewayHash := m["snapshot"].(map[string]any)["content_sha256"].(string)
	if strings.Contains(raw, "qb_readonly") || strings.Contains(raw, "postgres://") {
		t.Fatalf("credential details in response: %s", raw)
	}

	// CLI path: the host introspects with its own credentials and uploads.
	cli := discover(t, mustEnv(t, envReadonlyDSN), "shop")
	if schema.ContentHash(cli) != gatewayHash {
		t.Fatal("CLI and gateway introspection disagree")
	}
	body, _ := json.Marshal(cli)
	code, m, raw = call("POST", base+"/snapshots", "alpha_outfitters", string(body))
	if code != 200 || m["created"] != false {
		t.Fatalf("CLI upload of identical schema: %d %s", code, raw)
	}

	code, m, raw = call("GET", base, "alpha_outfitters", "")
	if code != 200 || len(m["resources"].([]any)) != 6 || m["snapshot_version"] != float64(1) {
		t.Fatalf("effective: %d %s", code, raw)
	}

	// Tenant isolation: beta cannot reach alpha's datasource, and a beta
	// datasource cannot use alpha's credential reference.
	if code, _, raw := call("POST", base+"/discover", "beta_books", `{"schemas":["shop"]}`); code != 404 {
		t.Fatalf("beta discover alpha ds: %d %s", code, raw)
	}
	if code, _, raw := call("POST", "/v1/datasources", "beta_books",
		`{"name":"`+name+`","kind":"postgresql","introspection_credential_ref":"env:QB_DSN_ALPHA_OUTFITTERS__SHOP"}`); code != 400 {
		t.Fatalf("beta registering alpha's ref: %d %s", code, raw)
	}
	code, bds, _ := call("POST", "/v1/datasources", "beta_books",
		`{"name":"`+name+`","kind":"postgresql","introspection_credential_ref":"env:QB_DSN_BETA_BOOKS__SHOP"}`)
	if code != 201 {
		t.Fatalf("beta create: %d", code)
	}
	bid := bds["id"].(string)
	t.Cleanup(func() {
		_, _ = s.Pool().Exec(context.Background(), "DELETE FROM qb_meta.datasources WHERE id = $1", bid)
	})
	code, m, raw = call("POST", "/v1/datasources/"+bid+"/schema/discover", "beta_books", `{"schemas":["shop"]}`)
	if code != 502 || m["error"].(map[string]any)["code"] != "introspection_failed" {
		t.Fatalf("unprovisioned ref: %d %s", code, raw)
	}
}
