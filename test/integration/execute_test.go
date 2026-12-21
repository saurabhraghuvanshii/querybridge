//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgexec"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/pkg/querybridge"
)

const (
	alphaRef = "env:QB_DSN_ALPHA_OUTFITTERS__SHOP"
	betaRef  = "env:QB_DSN_BETA_BOOKS__SHOP"
)

// execEnv is a scratch schema with row-level security, and a role that has
// no default_transaction_read_only and may call a function that writes. Only
// the executor's own transaction keeps it from writing.
type execEnv struct {
	t        *testing.T
	admin    *pgx.Conn
	ns, role string
	dsn      string

	mu      sync.Mutex
	secrets map[string]string
	read    []string // names that were looked up
}

func newExecEnv(t *testing.T) *execEnv {
	t.Helper()
	admin, suffix := adminConn(t), randSuffix(t)
	e := &execEnv{t: t, admin: admin, ns: "qb_exec_" + suffix, role: "qb_exec_role_" + suffix}
	t.Cleanup(func() {
		exec(t, admin, `DROP SCHEMA IF EXISTS `+e.ns+` CASCADE; DROP OWNED BY `+e.role+`; DROP ROLE `+e.role)
	})
	exec(t, admin, strings.NewReplacer("$ns", e.ns, "$role", e.role).Replace(`
	CREATE ROLE $role LOGIN PASSWORD 'pw';
	GRANT CONNECT ON DATABASE shop_fixture TO $role;
	CREATE SCHEMA $ns;
	GRANT USAGE ON SCHEMA $ns TO $role;
	CREATE TABLE $ns.items (tenant_id text NOT NULL, id bigint NOT NULL, label text NOT NULL, PRIMARY KEY (tenant_id, id));
	INSERT INTO $ns.items SELECT t, n, t || n FROM unnest(ARRAY['alpha_outfitters', 'beta_books']) t, generate_series(1, 50) n;
	ALTER TABLE $ns.items ENABLE ROW LEVEL SECURITY;
	CREATE POLICY tenant ON $ns.items USING (tenant_id = current_setting('qb.tenant', true));
	CREATE VIEW $ns.slow WITH (security_invoker = true) AS SELECT i.tenant_id, i.id FROM $ns.items i, LATERAL pg_sleep(20 + i.id * 0);
	GRANT SELECT ON $ns.items, $ns.slow TO $role;
	CREATE TABLE $ns.written (at timestamptz);
	CREATE FUNCTION $ns.write() RETURNS integer LANGUAGE sql SECURITY DEFINER AS 'INSERT INTO $ns.written VALUES (now()); SELECT 1';`))
	e.dsn = withUser(t, mustEnv(t, envAdminDSN), e.role, "pw")
	e.secrets = map[string]string{alphaRef[4:]: e.dsn, betaRef[4:]: e.dsn}
	return e
}

func (e *execEnv) set(name, value string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if value == "" {
		delete(e.secrets, name)
		return
	}
	e.secrets[name] = value
}

func (e *execEnv) lookup(name string) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.read = append(e.read, name)
	v, ok := e.secrets[name]
	return v, ok
}

func (e *execEnv) executor(edit func(*pgexec.Config)) *pgexec.Executor {
	cfg := pgexec.Config{Timeout: 10 * time.Second, StatementTimeout: 8 * time.Second, LockTimeout: time.Second,
		MaxConcurrent: 8, MaxPerTenant: 4, MaxPools: 4, MaxRows: 1000, MaxBytes: 1 << 20}
	if edit != nil {
		edit(&cfg)
	}
	x := pgexec.New(credentials.Resolver{LookupEnv: e.lookup}, cfg, slog.New(slog.DiscardHandler))
	e.t.Cleanup(x.Close)
	return x
}

// alphaQuery is text to run for alpha_outfitters. $ns stands for the scratch
// schema. Its columns are given by category.
func (e *execEnv) alphaQuery(text string, columns ...schema.Category) adapter.Execution {
	x := adapter.Execution{Tenant: "alpha_outfitters", Subject: "ann", CredentialRef: alphaRef, Schemas: []string{e.ns},
		Text: strings.ReplaceAll(text, "$ns", e.ns)}
	for _, c := range columns {
		x.Columns = append(x.Columns, adapter.Column{Type: ir.Type{Category: c}})
	}
	return x
}

func beta(x adapter.Execution) adapter.Execution {
	x.Tenant, x.Subject, x.CredentialRef = "beta_books", "bob", betaRef
	return x
}

func rows(r *adapter.Result) string {
	if r == nil {
		return "no result"
	}
	out := make([]string, len(r.Rows))
	for i, raw := range r.Rows {
		out[i] = string(raw)
	}
	return strings.Join(out, " ")
}

func assertExec(t *testing.T, name string, err error, reason, detail string) {
	t.Helper()
	var ee *adapter.ExecError
	if !errors.As(err, &ee) || ee.Reason != reason || !strings.Contains(ee.Detail, detail) {
		t.Errorf("%s: got %v, want %s %s", name, err, reason, detail)
	}
}

// waitFor polls until ok or fails after a few seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// active counts running statements of the scratch role.
func (e *execEnv) active() (n int) {
	e.t.Helper()
	if err := e.admin.QueryRow(ctx(e.t), `SELECT count(*) FROM pg_stat_activity WHERE usename = $1 AND state = 'active'`, e.role).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *execEnv) count(sql string) (n int) {
	e.t.Helper()
	if err := e.admin.QueryRow(ctx(e.t), strings.ReplaceAll(sql, "$ns", e.ns)).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestExecuteIsReadOnly(t *testing.T) {
	e := newExecEnv(t)
	x := e.executor(nil)
	write := e.alphaQuery(`SELECT $ns.write()`, schema.CategoryInteger)
	_, err := x.Execute(ctx(t), write)
	assertExec(t, "write", err, adapter.ExecFailed, "SQLSTATE 25006")
	if n := e.count(`SELECT count(*) FROM $ns.written`); n != 0 {
		t.Errorf("%d rows written", n)
	}
	// Without the executor's transaction the same role does write.
	conn, err := pgx.Connect(ctx(t), e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx(t)) }()
	exec(t, conn, write.Text)
	if n := e.count(`SELECT count(*) FROM $ns.written`); n != 1 {
		t.Errorf("the test proves nothing: %d rows written", n)
	}
	// Two statements are one too many for the protocol.
	_, err = x.Execute(ctx(t), e.alphaQuery(`SELECT 1; SELECT 2`, schema.CategoryInteger))
	assertExec(t, "two statements", err, adapter.ExecFailed, "SQLSTATE 42601")
}

// TestExecuteKeepsTenantsApart: with the same database role for both, each
// has its own connections, and the database is told whose query it is.
func TestExecuteKeepsTenantsApart(t *testing.T) {
	e := newExecEnv(t)
	x := e.executor(nil)
	own := e.alphaQuery(`SELECT DISTINCT tenant_id, current_setting('qb.subject') FROM $ns.items`, schema.CategoryText, schema.CategoryText)
	pid := e.alphaQuery(`SELECT pg_backend_pid()`, schema.CategoryInteger)
	pids := map[string]map[string]bool{"alpha": {}, "beta": {}}
	for range 3 {
		for tenant, tc := range map[string]struct {
			own, pid adapter.Execution
			want     string
		}{
			"alpha": {own, pid, `["alpha_outfitters","ann"]`},
			"beta":  {beta(own), beta(pid), `["beta_books","bob"]`},
		} {
			// The query has no tenant condition: row-level security adds it.
			res, err := x.Execute(ctx(t), tc.own)
			if err != nil || rows(res) != tc.want {
				t.Errorf("%s: %s %v", tenant, rows(res), err)
			}
			if res, err = x.Execute(ctx(t), tc.pid); err != nil {
				t.Fatal(err)
			}
			pids[tenant][rows(res)] = true
		}
	}
	for p := range pids["alpha"] {
		if pids["beta"][p] {
			t.Errorf("both tenants used connection %s", p)
		}
	}
	// Another tenant's reference is refused before anything is looked up.
	foreign := own
	foreign.CredentialRef = betaRef
	_, err := x.Execute(ctx(t), foreign)
	assertExec(t, "foreign reference", err, adapter.ExecCredential, "namespace")
}

func TestExecuteCancellation(t *testing.T) {
	e := newExecEnv(t)
	for name, stop := range map[string]func(*pgexec.Executor, context.CancelFunc){
		"caller gone":    func(_ *pgexec.Executor, cancel context.CancelFunc) { cancel() },
		"gateway closes": func(x *pgexec.Executor, _ context.CancelFunc) { x.Close() },
	} {
		x := e.executor(nil)
		c, cancel := context.WithCancel(ctx(t))
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := x.Execute(c, e.alphaQuery(`SELECT 1 FROM pg_sleep(20)`, schema.CategoryInteger))
			done <- err
		}()
		waitFor(t, "query to start", func() bool { return e.active() == 1 })
		start := time.Now()
		stop(x, cancel)
		assertExec(t, name, <-done, adapter.ExecCanceled, "")
		waitFor(t, name+": statement still running in the database", func() bool { return e.active() == 0 })
		if d := time.Since(start); d > 4*time.Second {
			t.Errorf("%s: took %s", name, d)
		}
	}
}

func TestExecuteDeadlines(t *testing.T) {
	e := newExecEnv(t)
	sleep := e.alphaQuery(`SELECT 1 FROM pg_sleep(20)`, schema.CategoryInteger)
	x := e.executor(func(c *pgexec.Config) { c.StatementTimeout = 200 * time.Millisecond })
	_, err := x.Execute(ctx(t), sleep)
	assertExec(t, "statement timeout", err, adapter.ExecTimeout, "SQLSTATE 57014")
	if res, err := x.Execute(ctx(t), e.alphaQuery(`SELECT 1`, schema.CategoryInteger)); err != nil || rows(res) != "[1]" {
		t.Errorf("after a timeout: %s %v", rows(res), err)
	}

	x = e.executor(func(c *pgexec.Config) { c.Timeout = 500 * time.Millisecond })
	_, err = x.Execute(ctx(t), sleep)
	assertExec(t, "total deadline", err, adapter.ExecTimeout, "total deadline")
	waitFor(t, "statement still running after the total deadline", func() bool { return e.active() == 0 })

	x = e.executor(func(c *pgexec.Config) { c.LockTimeout = 200 * time.Millisecond })
	tx, err := e.admin.Begin(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx(t)) }()
	if _, err := tx.Exec(ctx(t), `LOCK TABLE `+e.ns+`.items IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	_, err = x.Execute(ctx(t), e.alphaQuery(`SELECT id FROM $ns.items`, schema.CategoryInteger))
	assertExec(t, "lock timeout", err, adapter.ExecTimeout, "SQLSTATE 55P03")
}

func TestExecuteCapsResults(t *testing.T) {
	e := newExecEnv(t)
	x := e.executor(func(c *pgexec.Config) { c.MaxRows, c.MaxBytes = 10, 64<<10 })
	for _, tc := range []struct {
		name, text string
		rows       int
		truncated  bool
	}{
		{"as many rows as the cap", `SELECT id::text FROM $ns.items ORDER BY id LIMIT 10`, 10, false},
		{"one row more", `SELECT id::text FROM $ns.items ORDER BY id LIMIT 11`, 10, true},
		{"endless", `SELECT generate_series(1, 1000000000)::text`, 10, true},
		{"bytes", `SELECT repeat('x', 30000) FROM generate_series(1, 9)`, 2, true},
		{"one value over the cap", `SELECT repeat('x', 65536)`, 0, true},
		{"one value over the message limit", `SELECT repeat('x', 100000000)`, 0, true},
		{"empty", `SELECT 'x' WHERE false`, 0, false},
	} {
		start := time.Now()
		res, err := x.Execute(ctx(t), e.alphaQuery(tc.text, schema.CategoryText))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		size := 0
		for _, r := range res.Rows {
			size += len(r)
		}
		if len(res.Rows) != tc.rows || res.Truncated != tc.truncated || size > 64<<10 || res.Rows == nil {
			t.Errorf("%s: %d rows, %d bytes, truncated %v", tc.name, len(res.Rows), size, res.Truncated)
		}
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("%s: took %s", tc.name, d)
		}
	}
	// The value over the message limit is refused, not read and thrown away.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := x.Execute(ctx(t), e.alphaQuery(`SELECT repeat('x', 100000000)`, schema.CategoryText)); err != nil {
		t.Error(err)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 10<<20 {
		t.Errorf("%d bytes allocated for a value that is not returned", n)
	}
	waitFor(t, "a truncated query still runs", func() bool { return e.active() == 0 })
}

func TestExecuteConcurrency(t *testing.T) {
	e := newExecEnv(t)
	x := e.executor(func(c *pgexec.Config) { c.MaxConcurrent, c.MaxPerTenant = 3, 2 })
	sleep, quick := e.alphaQuery(`SELECT 1 FROM pg_sleep(20)`, schema.CategoryInteger), e.alphaQuery(`SELECT 1`, schema.CategoryInteger)
	c, cancel := context.WithCancel(ctx(t))
	var wg sync.WaitGroup
	hold := func(q adapter.Execution, running int) {
		wg.Go(func() { _, _ = x.Execute(c, q) })
		waitFor(t, "slow query to start", func() bool { return e.active() == running })
	}
	refused := func(name string, q adapter.Execution) {
		start := time.Now()
		_, err := x.Execute(ctx(t), q)
		assertExec(t, name, err, adapter.ExecBusy, "concurrency limit")
		if d := time.Since(start); d > 100*time.Millisecond {
			t.Errorf("%s: refused after %s", name, d)
		}
	}
	hold(sleep, 1)
	hold(sleep, 2)
	refused("tenant limit", quick)
	if _, err := x.Execute(ctx(t), beta(quick)); err != nil {
		t.Errorf("one tenant blocks another: %v", err)
	}
	hold(beta(sleep), 3)
	refused("total limit", beta(quick))
	cancel()
	wg.Wait()
	if _, err := x.Execute(ctx(t), quick); err != nil {
		t.Errorf("slots not returned: %v", err)
	}
}

func TestExecuteChecksTheRole(t *testing.T) {
	e := newExecEnv(t)
	quick := e.alphaQuery(`SELECT 1`, schema.CategoryInteger)
	strict := func(c *pgexec.Config) { c.RequireRLS = true }
	if _, err := e.executor(strict).Execute(ctx(t), quick); err != nil {
		t.Errorf("role restricted by row-level security: %v", err)
	}
	e.set(alphaRef[4:], mustEnv(t, envAdminDSN))
	_, err := e.executor(nil).Execute(ctx(t), quick)
	assertExec(t, "superuser", err, adapter.ExecUnsafeRole, "role_attribute")

	e.set(alphaRef[4:], e.dsn)
	exec(t, e.admin, `GRANT UPDATE (label) ON `+e.ns+`.items TO `+e.role)
	x := e.executor(nil)
	_, err = x.Execute(ctx(t), quick)
	assertExec(t, "one writable column", err, adapter.ExecUnsafeRole, "can_write")
	// A refusal is not remembered.
	exec(t, e.admin, `REVOKE UPDATE (label) ON `+e.ns+`.items FROM `+e.role)
	if _, err := x.Execute(ctx(t), quick); err != nil {
		t.Errorf("after the grant was removed: %v", err)
	}

	// qb_readonly cannot write, but the shop tables have no row-level security.
	e.set(alphaRef[4:], mustEnv(t, envReadonlyDSN))
	shop := quick
	shop.Schemas = []string{"shop"}
	if _, err := e.executor(nil).Execute(ctx(t), shop); err != nil {
		t.Errorf("qb_readonly: %v", err)
	}
	_, err = e.executor(strict).Execute(ctx(t), shop)
	assertExec(t, "no row-level security", err, adapter.ExecUnsafeRole, "no_row_level_security")
}

func TestExecuteCredentialRotation(t *testing.T) {
	e := newExecEnv(t)
	x := e.executor(nil)
	name := e.alphaQuery(`SELECT current_setting('application_name') || ' ' || pg_backend_pid()`, schema.CategoryText)
	first, err := x.Execute(ctx(t), name)
	if err != nil || !strings.HasPrefix(rows(first), `["querybridge-execute `) {
		t.Fatalf("%s %v", rows(first), err)
	}
	if again, err := x.Execute(ctx(t), name); err != nil || rows(again) != rows(first) {
		t.Errorf("connection not reused: %s, then %s %v", rows(first), rows(again), err)
	}
	exec(t, e.admin, `ALTER ROLE `+e.role+` PASSWORD 'pw2'`)
	e.set(alphaRef[4:], withUser(t, e.dsn, e.role, "pw2"))
	if after, err := x.Execute(ctx(t), name); err != nil || rows(after) == rows(first) {
		t.Errorf("rotated: %s, then %s %v", rows(first), rows(after), err)
	}
	// The connections of the old secret are closed.
	waitFor(t, "old connection still open", func() bool {
		return e.count(`SELECT count(*) FROM pg_stat_activity WHERE usename = '`+e.role+`'`) == 1
	})
	e.set(alphaRef[4:], "")
	_, err = x.Execute(ctx(t), name)
	assertExec(t, "removed", err, adapter.ExecCredential, "not available")
	waitFor(t, "connection open without a credential", func() bool {
		return e.count(`SELECT count(*) FROM pg_stat_activity WHERE usename = '`+e.role+`'`) == 0
	})
	e.set(alphaRef[4:], e.dsn) // the old password
	_, err = x.Execute(ctx(t), name)
	assertExec(t, "wrong password", err, adapter.ExecFailed, "SQLSTATE 28P01")
}

// TestExecuteValues compares the JSON with what PostgreSQL stores, on a
// role whose own settings would format values differently.
func TestExecuteValues(t *testing.T) {
	e := newExecEnv(t)
	exec(t, e.admin, `ALTER ROLE `+e.role+` SET DateStyle = 'German'; ALTER ROLE `+e.role+` SET TimeZone = 'Asia/Kolkata';
	  ALTER ROLE `+e.role+` SET extra_float_digits = 0; ALTER ROLE `+e.role+` SET IntervalStyle = 'sql_standard';
	  CREATE TYPE `+e.ns+`.state AS ENUM ('paid', 'on hold')`)
	x := e.executor(nil)
	for _, tc := range []struct {
		sql   string
		c     schema.Category
		array bool
		want  string
	}{
		{`9007199254740991::bigint`, schema.CategoryInteger, false, `9007199254740991`},
		{`9007199254740993::bigint`, schema.CategoryInteger, false, `"9007199254740993"`},
		{`(-32768)::smallint`, schema.CategoryInteger, false, `-32768`},
		{`12345678901234567890.123456789012345678900::numeric`, schema.CategoryDecimal, false, `"12345678901234567890.123456789012345678900"`},
		{`'NaN'::numeric`, schema.CategoryDecimal, false, `"NaN"`},
		{`0.1::float8 + 0.2::float8`, schema.CategoryFloat, false, `0.30000000000000004`},
		{`0.1::real`, schema.CategoryFloat, false, `0.1`},
		{`1e300::float8`, schema.CategoryFloat, false, `1e+300`},
		{`'-Infinity'::float8`, schema.CategoryFloat, false, `"-Infinity"`},
		{`true`, schema.CategoryBoolean, false, `true`},
		{`NULL::boolean`, schema.CategoryBoolean, false, `null`},
		{`date '2026-03-15'`, schema.CategoryDate, false, `"2026-03-15"`},
		{`time '10:30:00.5'`, schema.CategoryTime, false, `"10:30:00.5"`},
		{`timestamp '2026-03-15 10:30:00.123456'`, schema.CategoryTimestamp, false, `"2026-03-15T10:30:00.123456"`},
		{`timestamptz '2026-03-15 10:30:00+05:30'`, schema.CategoryTimestampTZ, false, `"2026-03-15T05:00:00Z"`},
		{`'infinity'::timestamptz`, schema.CategoryTimestampTZ, false, `"infinity"`},
		{`'a "quoted"' || chr(10) || 'ü'`, schema.CategoryText, false, `"a \"quoted\"\nü"`},
		{`'on hold'::$ns.state`, schema.CategoryEnum, false, `"on hold"`},
		{`'00000000-0000-0000-0000-00000000000a'::uuid`, schema.CategoryUUID, false, `"00000000-0000-0000-0000-00000000000a"`},
		{`'{"n": 12345678901234567890}'::jsonb`, schema.CategoryJSON, false, `"{\"n\": 12345678901234567890}"`},
		{`'\x00ff'::bytea`, schema.CategoryBinary, false, `"\\x00ff"`},
		{`interval '1 day 2 hours'`, schema.CategoryOther, false, `"P1DT2H"`},
		{`ARRAY[1, NULL, 9007199254740993]::bigint[]`, schema.CategoryInteger, true, `[1,null,"9007199254740993"]`},
		{`ARRAY['a', 'b,c', 'NULL', '', '{x}', 'q"\', NULL]`, schema.CategoryText, true, `["a","b,c","NULL","","{x}","q\"\\",null]`},
		{`ARRAY['paid', 'on hold']::$ns.state[]`, schema.CategoryEnum, true, `["paid","on hold"]`},
		{`ARRAY[[1, 2], [3, 4]]`, schema.CategoryInteger, true, `[[1,2],[3,4]]`},
		{`'{}'::text[]`, schema.CategoryText, true, `[]`},
		{`ARRAY[timestamptz '2026-03-15 10:30:00+00']`, schema.CategoryTimestampTZ, true, `["2026-03-15T10:30:00Z"]`},
	} {
		q := e.alphaQuery(`SELECT `+tc.sql, tc.c)
		q.Columns[0].Type.Array = tc.array
		if res, err := x.Execute(ctx(t), q); err != nil || rows(res) != "["+tc.want+"]" || !json.Valid(res.Rows[0]) {
			t.Errorf("%s: got %s %v, want %s", tc.sql, rows(res), err, tc.want)
		}
	}
	// Parameters arrive with their exact values.
	q := e.alphaQuery(`SELECT $1::text, $2::bigint, $3::double precision, $4::boolean, $5::numeric`,
		schema.CategoryText, schema.CategoryInteger, schema.CategoryFloat, schema.CategoryBoolean, schema.CategoryDecimal)
	for i, v := range []any{"x'; --", int64(9007199254740993), 0.1, false, "10.50"} {
		q.Params = append(q.Params, adapter.Param{Position: i + 1, Value: v})
	}
	if res, err := x.Execute(ctx(t), q); err != nil || rows(res) != `["x'; --","9007199254740993",0.1,false,"10.50"]` {
		t.Errorf("parameters: %s %v", rows(res), err)
	}
}

func TestAuditIsAppendOnly(t *testing.T) {
	s := openMeta(t)
	if _, err := s.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	log := audit.NewPGLog(s.Pool())
	id, err := audit.NewExecutionID()
	if err != nil {
		t.Fatal(err)
	}
	ev := audit.Event{ExecutionID: id, Kind: audit.Started, RequestID: "r", Tenant: "alpha_outfitters", ApplicationID: "app", KeyID: "k", Subject: "ann"}
	if err := log.Append(ctx(t), ev); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(ctx(t), ev); err == nil {
		t.Error("the same event was recorded twice")
	}
	ev.Kind, ev.Outcome, ev.Rows, ev.Duration = audit.Finished, audit.OutcomeOK, 3, time.Second
	if err := log.Append(ctx(t), ev); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`UPDATE qb_meta.execution_audit SET subject = 'bob'`, `DELETE FROM qb_meta.execution_audit`, `TRUNCATE qb_meta.execution_audit`} {
		_, err := s.Pool().Exec(ctx(t), sql)
		assertPgCode(t, err, "23000")
	}
}

// execGateway is an embedded gateway on the scratch schema.
type execGateway struct {
	*execEnv
	keys     auth.GeneratedKey
	settings map[string]string
	url      string
}

func newExecGateway(t *testing.T, settings map[string]string) *execGateway {
	t.Helper()
	g := &execGateway{execEnv: newExecEnv(t)}
	key, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	g.keys = key
	kf, _ := json.Marshal(auth.KeyFile{Version: 1, Keys: []auth.KeyRecord{{ID: key.KeyID, ApplicationID: "it_app",
		SecretSHA256: key.SecretSHA256, Tenants: []string{"alpha_outfitters", "beta_books"}, Scopes: auth.AllScopes()}}})
	path := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(path, kf, 0o600); err != nil {
		t.Fatal(err)
	}
	g.settings = map[string]string{"QB_API_KEYS_FILE": path, "QB_METADATA_DATABASE_URL": mustEnv(t, envMetaDSN)}
	maps.Copy(g.settings, settings)
	g.url = g.start(g.settings)
	return g
}

// start runs another gateway on the same metadata store.
func (g *execGateway) start(settings map[string]string) string {
	g.t.Helper()
	o := querybridge.Options{Logger: slog.New(slog.DiscardHandler), Settings: func(name string) (string, bool) {
		if v, ok := settings[name]; ok {
			return v, true
		}
		return g.lookup(name)
	}}
	if _, err := querybridge.Migrate(ctx(g.t), o); err != nil {
		g.t.Fatal(err)
	}
	gw, err := querybridge.New(ctx(g.t), o)
	if err != nil {
		g.t.Fatal(err)
	}
	srv := httptest.NewServer(gw.Handler())
	g.t.Cleanup(func() { srv.Close(); gw.Close() })
	return srv.URL
}

func (g *execGateway) call(c context.Context, base, method, path, body string) (int, map[string]any, error) {
	req, err := http.NewRequestWithContext(c, method, base+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+g.keys.Token)
	req.Header.Set("QB-Tenant", "alpha_outfitters")
	req.Header.Set("QB-Subject", "ann")
	req.Header.Set("QB-Roles", "analyst")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, nil
}

func (g *execGateway) must(want int, method, path, body string) map[string]any {
	g.t.Helper()
	code, m, err := g.call(ctx(g.t), g.url, method, path, body)
	if err != nil || code != want {
		g.t.Fatalf("%s %s: %d %v %v", method, path, code, m, err)
	}
	return m
}

// datasource registers an execution datasource with a policy for analysts.
func (g *execGateway) datasource() string {
	g.t.Helper()
	id := g.must(201, "POST", "/v1/datasources", `{"name":"`+uniqueName("exec")+`","kind":"postgresql","mode":"execution",
	  "credential_ref":"`+alphaRef+`","introspection_credential_ref":"`+alphaRef+`","tenant_column":"tenant_id"}`)["id"].(string)
	g.must(201, "POST", "/v1/datasources/"+id+"/schema/discover", `{"schemas":["`+g.ns+`"]}`)
	g.must(200, "PUT", "/v1/datasources/"+id+"/policy", strings.ReplaceAll(`{"revision":0,"policy":{"format":"qb.policy/v1","rules":[
	  {"id":"analysts","roles":["analyst"],"resources":{"$ns.items":{"columns":["id","label"]},"$ns.slow":{"columns":["id"]}}}]}}`, "$ns", g.ns))
	return id
}

func (g *execGateway) query(ds, table string, limit int) string {
	return fmt.Sprintf(`{"datasource_id":"%s","ir":{"version":"qb.ir/v1","resource":"%s.%s","limit":%d,"select":[{"field":{"column":"id"}}]%s}}`,
		ds, g.ns, table, limit, map[bool]string{true: `,"order_by":[{"field":{"column":"id"}}]`}[table == "items"])
}

// trail returns the audit of ds as "event outcome rows".
func (g *execGateway) trail(ds string) []string {
	g.t.Helper()
	rs, err := openMeta(g.t).Pool().Query(ctx(g.t), `SELECT event || coalesce(' ' || outcome, '') || coalesce(' ' || row_count, '')
	  FROM qb_meta.execution_audit WHERE datasource_id = $1 AND tenant_id = 'alpha_outfitters' AND subject = 'ann' ORDER BY id`, ds)
	if err != nil {
		g.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rs, pgx.RowTo[string])
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

func TestExecuteEndToEnd(t *testing.T) {
	g := newExecGateway(t, map[string]string{"QB_EXECUTION": "enabled", "QB_EXECUTION_REQUIRE_RLS": "true", "QB_EXECUTION_MAX_ROWS": "3"})
	ds := g.datasource()
	m := g.must(200, "POST", "/v1/queries/execute", g.query(ds, "items", 5))
	if got, _ := json.Marshal(m["rows"]); string(got) != `[[1],[2],[3]]` || m["row_count"] != 3.0 || m["truncated"] != true {
		t.Fatalf("%v", m)
	}
	g.must(422, "POST", "/v1/queries/execute", strings.ReplaceAll(g.query(ds, "items", 5), `"id"`, `"secret"`))

	// The client disconnects: the statement stops, and that is recorded.
	c, cancel := context.WithCancel(ctx(t))
	done := make(chan error, 1)
	go func() {
		_, _, err := g.call(c, g.url, "POST", "/v1/queries/execute", g.query(ds, "slow", 5))
		done <- err
	}()
	waitFor(t, "query to start", func() bool { return g.active() == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	waitFor(t, "statement still running after the client disconnected", func() bool { return g.active() == 0 })
	want := []string{"started", "finished ok 3", "refused invalid_query", "started", "finished canceled 0"}
	waitFor(t, "audit entries", func() bool { return slices.Equal(g.trail(ds), want) })

	// The credential is gone: nothing about it but the reason is told.
	g.set(alphaRef[4:], "")
	if m := g.must(502, "POST", "/v1/queries/execute", g.query(ds, "items", 5)); m["error"].(map[string]any)["code"] != "execution_failed" {
		t.Errorf("%v", m)
	}

	var actor, app string
	var roles []string
	var revision pgtype.Int4
	if err := openMeta(t).Pool().QueryRow(ctx(t), `SELECT subject, application_id, roles, policy_revision FROM qb_meta.execution_audit
	  WHERE datasource_id = $1 AND event = 'finished' ORDER BY id LIMIT 1`, ds).Scan(&actor, &app, &roles, &revision); err != nil ||
		actor != "ann" || app != "it_app" || !slices.Equal(roles, []string{"analyst"}) || revision.Int32 != 1 {
		t.Errorf("%s %s %v %v %v", actor, app, roles, revision, err)
	}
}

// TestExecuteFailsClosedWithoutAudit makes the table refuse inserts.
func TestExecuteFailsClosedWithoutAudit(t *testing.T) {
	g := newExecGateway(t, map[string]string{"QB_EXECUTION": "enabled"})
	ds := g.datasource()
	// NOT VALID leaves existing rows alone. Only this datasource is refused.
	meta := openMeta(t).Pool()
	name := "audit_down_" + randSuffix(t)
	if _, err := meta.Exec(ctx(t), `ALTER TABLE qb_meta.execution_audit ADD CONSTRAINT `+name+` CHECK (datasource_id <> '`+ds+`') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = meta.Exec(context.WithoutCancel(ctx(t)), `ALTER TABLE qb_meta.execution_audit DROP CONSTRAINT `+name)
	})
	seen := `SELECT coalesce(sum(seq_scan + idx_scan), 0) FROM pg_stat_user_tables WHERE schemaname = '$ns' AND relname = 'items'`
	before := g.count(seen)
	if m := g.must(503, "POST", "/v1/queries/execute", g.query(ds, "items", 5)); m["error"].(map[string]any)["code"] != "service_unavailable" {
		t.Errorf("%v", m)
	}
	if n := g.count(`SELECT count(*) FROM pg_stat_activity WHERE usename = '` + g.role + `' AND application_name = 'querybridge-execute'`); n != 0 {
		t.Errorf("%d execution connections", n)
	}
	if after := g.count(seen); after != before {
		t.Errorf("the table was read: %d scans, then %d", before, after)
	}
}

// TestGenerationOnlyNeedsNoCredentials: a gateway with execution disabled
// answers the same requests but never looks at a credential.
func TestGenerationOnlyNeedsNoCredentials(t *testing.T) {
	g := newExecGateway(t, map[string]string{"QB_EXECUTION": "enabled"})
	ds := g.datasource()
	off := maps.Clone(g.settings)
	delete(off, "QB_EXECUTION")
	g.set(alphaRef[4:], "")
	url := g.start(off)
	g.mu.Lock()
	g.read = nil
	g.mu.Unlock()
	code, m, err := g.call(ctx(t), url, "POST", "/v1/queries/validate", g.query(ds, "items", 5))
	if err != nil || code != 200 || m["valid"] != true || m["query"] == nil {
		t.Errorf("validate: %d %v %v", code, m, err)
	}
	code, m, err = g.call(ctx(t), url, "POST", "/v1/queries/execute", g.query(ds, "items", 5))
	if err != nil || code != 403 || m["error"].(map[string]any)["code"] != "execution_disabled" {
		t.Errorf("execute: %d %v %v", code, m, err)
	}
	code, m, err = g.call(ctx(t), url, "POST", "/v1/datasources", `{"name":"`+uniqueName("off")+`","kind":"postgresql","mode":"execution","credential_ref":"`+alphaRef+`"}`)
	if err != nil || code != 403 || m["error"].(map[string]any)["code"] != "execution_disabled" {
		t.Errorf("register: %d %v %v", code, m, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.read) != 0 {
		t.Errorf("looked up %v", g.read)
	}
	if got := g.trail(ds); len(got) != 0 {
		t.Errorf("audited without execution: %v", got)
	}
}
