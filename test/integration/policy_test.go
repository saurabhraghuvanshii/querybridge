//go:build integration

package integration

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/querybridge/internal/pgguard"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
)

func mustDecode(t *testing.T, doc string) policy.Document {
	t.Helper()
	d, err := policy.Decode([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPolicyStore(t *testing.T) {
	e := newSearchEnv(t)
	s := policy.NewPGStore(e.meta.Pool())
	tenant, id := e.scope.Tenant, e.ds.ID
	// 1e2 and the key order would not survive jsonb.
	d := mustDecode(t, `{"format":"qb.policy/v1","rules":[{"id":"r","roles":["*"],"resources":{"shop.orders":{"columns":["id"],
	  "rows":{"op":"gt","field":{"column":"total_amount"},"value":1e2}}}}]}`)

	if rec, err := s.Get(ctx(t), tenant, id); err != nil || rec.Revision != 0 || rec.Policy != nil {
		t.Fatalf("no policy: %+v %v", rec, err)
	}
	put, err := s.Put(ctx(t), tenant, id, 0, d, actor)
	if err != nil || put.Revision != 1 || put.UpdatedAt == nil {
		t.Fatalf("%+v %v", put, err)
	}
	got, err := s.Get(ctx(t), tenant, id)
	if err != nil || got.Revision != 1 || got.SHA256 != d.Hash() || got.Policy.Hash() != d.Hash() || *got.UpdatedBySubject != actor.Subject {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.Put(ctx(t), tenant, id, 0, d, actor); !errors.Is(err, policy.ErrRevisionConflict) {
		t.Fatalf("old revision: %v", err)
	}
	if _, err := s.Get(ctx(t), "beta_books", id); !errors.Is(err, policy.ErrNotFound) {
		t.Fatalf("other tenant get: %v", err)
	}
	if _, err := s.Put(ctx(t), "beta_books", id, 1, d, actor); !errors.Is(err, policy.ErrNotFound) {
		t.Fatalf("other tenant put: %v", err)
	}

	// Two administrators save at once: exactly one wins.
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.Put(t.Context(), tenant, id, 1, d, actor)
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if (a == nil) == (b == nil) || a != nil && !errors.Is(a, policy.ErrRevisionConflict) || b != nil && !errors.Is(b, policy.ErrRevisionConflict) {
		t.Fatalf("concurrent puts: %v, %v", a, b)
	}

	_, err = e.meta.Pool().Exec(ctx(t), `UPDATE qb_meta.policies SET sha256 = sha256 WHERE datasource_id = $1`, id)
	assertPgCode(t, err, "23000")
	var kept int
	if err := e.meta.Pool().QueryRow(ctx(t), `SELECT count(*) FROM qb_meta.policies WHERE datasource_id = $1`, id).Scan(&kept); err != nil || kept != 2 {
		t.Fatalf("%d revisions kept, %v", kept, err)
	}

	// A row that was not written by Put is not trusted.
	if _, err := e.meta.Pool().Exec(ctx(t), `INSERT INTO qb_meta.policies
	  (tenant_id, datasource_id, revision, sha256, document, created_by_app, created_by_subject)
	  SELECT tenant_id, datasource_id, 3, sha256, '{"format":"qb.policy/v1","rules":[]}', 'x', 'x' FROM qb_meta.policies
	  WHERE datasource_id = $1 AND revision = 2`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx(t), tenant, id); !errors.Is(err, policy.ErrIntegrity) {
		t.Fatalf("tampered policy: %v", err)
	}
}

func checkRole(t *testing.T, dsn string, schemas ...string) pgguard.Report {
	t.Helper()
	conn, err := pgx.Connect(ctx(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx(t)) }()
	tx, err := conn.BeginTx(ctx(t), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	r, err := pgguard.CheckRole(ctx(t), tx, schemas)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// codes lists findings as "code object".
func codes(r pgguard.Report) string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, strings.TrimSpace(f.Code+" "+f.Object))
	}
	return strings.Join(out, "\n")
}

func TestCheckRole(t *testing.T) {
	admin, suffix := adminConn(t), randSuffix(t)
	ns, reader, writer := "qb_guard_"+suffix, "qb_reader_"+suffix, "qb_writer_"+suffix
	t.Cleanup(func() {
		exec(t, admin, `DROP SCHEMA IF EXISTS `+ns+` CASCADE; DROP OWNED BY `+writer+`, `+reader+`; DROP ROLE `+writer+`, `+reader)
	})
	exec(t, admin, `
	CREATE ROLE `+reader+` LOGIN PASSWORD 'pw';
	CREATE ROLE `+writer+` LOGIN CREATEDB PASSWORD 'pw';
	GRANT CONNECT ON DATABASE shop_fixture TO `+reader+`, `+writer+`;
	GRANT pg_write_all_data TO `+writer+`;
	CREATE SCHEMA `+ns+`;
	GRANT USAGE ON SCHEMA `+ns+` TO `+reader+`, `+writer+`;
	GRANT CREATE ON SCHEMA `+ns+` TO `+writer+`;
	SET search_path = `+ns+`;
	CREATE TABLE plain (tenant_id text); CREATE TABLE no_policy (tenant_id text); CREATE TABLE open_policy (tenant_id text);
	CREATE TABLE restricted (tenant_id text); CREATE TABLE good (tenant_id text); CREATE TABLE col_write (tenant_id text);
	CREATE TABLE owned (tenant_id text); CREATE TABLE unreadable (tenant_id text);
	ALTER TABLE owned OWNER TO `+writer+`;
	ALTER TABLE no_policy ENABLE ROW LEVEL SECURITY; ALTER TABLE open_policy ENABLE ROW LEVEL SECURITY;
	ALTER TABLE restricted ENABLE ROW LEVEL SECURITY; ALTER TABLE good ENABLE ROW LEVEL SECURITY; ALTER TABLE col_write ENABLE ROW LEVEL SECURITY;
	CREATE POLICY p ON no_policy FOR SELECT TO `+writer+` USING (true);
	CREATE POLICY everyone ON open_policy USING (true);
	CREATE POLICY everyone ON restricted USING (true);
	CREATE POLICY tenant ON restricted AS RESTRICTIVE USING (tenant_id = current_setting('qb.tenant', true));
	CREATE POLICY tenant ON good USING (tenant_id = current_setting('qb.tenant', true));
	CREATE POLICY tenant ON col_write USING (tenant_id = current_setting('qb.tenant', true));
	CREATE VIEW v AS SELECT * FROM good;
	CREATE VIEW v_ok WITH (security_invoker = true) AS SELECT * FROM good;
	GRANT SELECT ON plain, no_policy, open_policy, restricted, good, col_write, v, v_ok TO `+reader+`, `+writer+`;
	RESET search_path`)
	dsn := mustEnv(t, envAdminDSN)

	r := checkRole(t, withUser(t, dsn, reader, "pw"), ns)
	want := strings.Join([]string{
		"no_row_level_security " + ns + ".plain",
		"row_level_security_without_policy " + ns + ".no_policy",
		"row_level_security_not_tenant_scoped " + ns + ".open_policy",
		"view_bypasses_row_level_security " + ns + ".v",
	}, "\n")
	if got := codes(r); got != want || !r.Safe() || r.Role != reader {
		t.Errorf("reader %+v\ngot:\n%s\nwant:\n%s", r, got, want)
	}

	// One column that can be updated is enough to be unsafe.
	exec(t, admin, `GRANT UPDATE (tenant_id) ON `+ns+`.col_write TO `+reader)
	if r := checkRole(t, withUser(t, dsn, reader, "pw"), ns); r.Safe() || !strings.Contains(codes(r), "can_write "+ns+".col_write") {
		t.Errorf("column privilege not found:\n%s", codes(r))
	}

	w := checkRole(t, withUser(t, dsn, writer, "pw"), ns)
	for _, c := range []string{"role_attribute", "role_membership pg_write_all_data", "can_create " + ns, "owner " + ns + ".owned", "can_write " + ns + ".good"} {
		if !strings.Contains(codes(w), c) {
			t.Errorf("writer: %q not found in\n%s", c, codes(w))
		}
	}
	if w.Safe() || checkRole(t, dsn, ns).Safe() {
		t.Error("a writer or a superuser was reported as safe")
	}

	if r := checkRole(t, mustEnv(t, envReadonlyDSN), "shop"); !r.Safe() || strings.Count(codes(r), "no_row_level_security shop.") != 6 {
		t.Errorf("qb_readonly:\n%s", codes(r))
	}
}

// TestRowLevelSecurity runs the generated policies and shows that the
// database itself keeps tenants apart, even for a query that forgets them.
func TestRowLevelSecurity(t *testing.T) {
	admin, suffix := adminConn(t), randSuffix(t)
	ns, role := "qb_rls_"+suffix, "qb_rls_role_"+suffix
	t.Cleanup(func() {
		exec(t, admin, `DROP SCHEMA IF EXISTS `+ns+` CASCADE; DROP OWNED BY `+role+`; DROP ROLE `+role)
	})
	exec(t, admin, `
	CREATE ROLE `+role+` LOGIN PASSWORD 'pw';
	GRANT CONNECT ON DATABASE shop_fixture TO `+role+`;
	CREATE SCHEMA `+ns+`; GRANT USAGE ON SCHEMA `+ns+` TO `+role+`;
	CREATE TABLE `+ns+`."Odd ""name" (tenant_id text NOT NULL, id int);
	CREATE TABLE `+ns+`.by_uuid (tenant_id uuid, id int);
	CREATE TABLE `+ns+`.shared (id int);
	INSERT INTO `+ns+`."Odd ""name" VALUES ('alpha', 1), ('alpha', 2), ('beta', 3), ('', 4);
	INSERT INTO `+ns+`.by_uuid VALUES ('00000000-0000-0000-0000-00000000000a', 1), (NULL, 2);
	INSERT INTO `+ns+`.shared VALUES (1);
	GRANT SELECT ON ALL TABLES IN SCHEMA `+ns+` TO `+role)
	dsn := withUser(t, mustEnv(t, envAdminDSN), role, "pw")
	sql, err := pgguard.RLS(discover(t, dsn, ns), "tenant_id", role)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, admin, sql)
	if r := checkRole(t, dsn, ns); !r.Safe() || codes(r) != "no_row_level_security "+ns+".shared" {
		t.Errorf("after the generated SQL:\n%s", codes(r))
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1 // every transaction uses the same connection
	pool, err := pgxpool.NewWithConfig(ctx(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	table := ns + `."Odd ""name"`
	count := func(q pgx.Tx, table string) (n int) {
		t.Helper()
		if err := q.QueryRow(ctx(t), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	scope := func(tenant string) pgguard.Scope {
		return pgguard.Scope{Tenant: tenant, Subject: "s", StatementTimeout: time.Second, LockTimeout: time.Second}
	}
	for _, tc := range []struct {
		tenant, table string
		want          int
	}{
		{"alpha", table, 2}, {"beta", table, 1}, {"gamma", table, 0}, {"x' OR '1'='1", table, 0},
		{"00000000-0000-0000-0000-00000000000a", ns + ".by_uuid", 1}, {"alpha", ns + ".by_uuid", 0},
	} {
		if err := pgguard.ReadTx(ctx(t), pool, scope(tc.tenant), func(tx pgx.Tx) error {
			if got := count(tx, tc.table); got != tc.want {
				t.Errorf("tenant %q sees %d rows of %s, want %d", tc.tenant, got, tc.table, tc.want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The tenant is gone when the transaction ends, though the connection
	// is the same. Only the '' tenant's row could match an unset one.
	tx, err := pool.Begin(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	var setting string
	if err := tx.QueryRow(ctx(t), `SELECT current_setting('qb.tenant', true)`).Scan(&setting); err != nil || setting != "" {
		t.Errorf("tenant left behind: %q %v", setting, err)
	}
	if n := count(tx, table); n > 1 {
		t.Errorf("%d rows without a tenant", n)
	}
	_ = tx.Rollback(ctx(t))

	// Writes fail even where the role would be allowed to write.
	exec(t, admin, `GRANT INSERT ON `+ns+`.shared TO `+role)
	err = pgguard.ReadTx(ctx(t), pool, scope("alpha"), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx(t), `INSERT INTO `+ns+`.shared VALUES (2)`)
		return err
	})
	assertPgCode(t, err, "25006")
	short := scope("alpha")
	short.StatementTimeout = 50 * time.Millisecond
	err = pgguard.ReadTx(ctx(t), pool, short, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx(t), `SELECT pg_sleep(5)`)
		return err
	})
	assertPgCode(t, err, "57014")
	if err := pgguard.ReadTx(ctx(t), pool, scope("alpha"), func(tx pgx.Tx) error { count(tx, table); return nil }); err != nil {
		t.Errorf("connection unusable after a timeout: %v", err)
	}
}
