// Package pgguard makes PostgreSQL itself refuse what the gateway must not
// do, in case the gateway is wrong: queries run in a read-only transaction,
// as a role that cannot write, on tables whose row-level security only
// shows the current tenant's rows.
//
// The compiler already restricts every query to the tenant and the policy.
// This package is the second barrier. It opens the transactions (ReadTx),
// tells whether a role is as limited as it should be (CheckRole) and writes
// the row-level security policies for a schema (RLS).
package pgguard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/querybridge/internal/pgsql"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Settings that hold the principal during a transaction. Row-level security
// policies read them with current_setting(name, true).
const (
	TenantSetting  = "qb.tenant"
	SubjectSetting = "qb.subject"
)

// Scope is whose transaction it is and how long it may take.
type Scope struct {
	Tenant, Subject string
	// StatementTimeout bounds each statement, and waiting for the next one.
	StatementTimeout time.Duration
	// LockTimeout bounds waiting for a lock, e.g. behind a schema change.
	LockTimeout time.Duration
}

// Beginner is a connection or pool.
type Beginner interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// ReadTx runs fn in a read-only transaction that is always rolled back.
// The settings are local to it, so a pooled connection does not carry one
// tenant's identity into the next request.
func ReadTx(ctx context.Context, db Beginner, s Scope, fn func(tx pgx.Tx) error) error {
	if s.Tenant == "" || s.StatementTimeout < time.Millisecond || s.LockTimeout < time.Millisecond {
		return errors.New("pgguard: a tenant and timeouts are required")
	}
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("pgguard: begin: %w", err)
	}
	defer func() {
		// Also when ctx is done, so that the connection can be used again.
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(c)
	}()
	ms := func(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }
	if _, err := tx.Exec(ctx, `SELECT set_config('`+TenantSetting+`', $1, true), set_config('`+SubjectSetting+`', $2, true),
	  set_config('statement_timeout', $3, true), set_config('idle_in_transaction_session_timeout', $3, true),
	  set_config('lock_timeout', $4, true)`,
		s.Tenant, s.Subject, ms(s.StatementTimeout), ms(s.LockTimeout)); err != nil {
		return fmt.Errorf("pgguard: settings: %w", err)
	}
	return fn(tx)
}

// Finding is a reason not to use a role. Unsafe ones let the role write, or
// read past row-level security. The others mean that only the gateway keeps
// tenants apart.
type Finding struct {
	Unsafe  bool   `json:"unsafe"`
	Code    string `json:"code"`
	Object  string `json:"object,omitempty"`
	Message string `json:"message"`
}

// Finding codes.
const (
	CodeRoleAttribute  = "role_attribute"
	CodeRoleMembership = "role_membership"
	CodeCanCreate      = "can_create"
	CodeOwner          = "owner"
	CodeCanWrite       = "can_write"
	CodeNoRLS          = "no_row_level_security"
	CodeRLSNoPolicy    = "row_level_security_without_policy"
	CodeRLSOpen        = "row_level_security_not_tenant_scoped"
	CodeView           = "view_bypasses_row_level_security"
)

// Report is the result of CheckRole.
type Report struct {
	Role     string    `json:"role"`
	Findings []Finding `json:"findings"`
}

// Safe reports whether r has no unsafe finding.
func (r Report) Safe() bool {
	return !slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Unsafe })
}

// CheckRole inspects the role that tx is connected as. Privileges are
// checked in every schema of the database; row-level security only for the
// tables and views of schemas that the role can read.
//
// It cannot see everything: functions that run with their owner's rights
// (SECURITY DEFINER) can write whatever the role may do itself. QueryBridge
// never calls functions that a query's author names.
func CheckRole(ctx context.Context, tx pgx.Tx, schemas []string) (Report, error) {
	r := Report{Findings: []Finding{}}
	if err := tx.QueryRow(ctx, `SELECT current_user::text`).Scan(&r.Role); err != nil {
		return Report{}, fmt.Errorf("pgguard: role: %w", err)
	}
	for _, c := range roleChecks {
		args := []any{}
		if strings.Contains(c.sql, "$1") {
			args = append(args, schemas)
		}
		rows, err := tx.Query(ctx, c.sql, args...)
		if err != nil {
			return Report{}, fmt.Errorf("pgguard: %s: %w", c.code, err)
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Finding, error) {
			f := Finding{Unsafe: c.unsafe, Code: c.code}
			var detail string
			err := row.Scan(&f.Object, &detail)
			f.Message = fmt.Sprintf(c.message, detail)
			return f, err
		})
		if err != nil {
			return Report{}, fmt.Errorf("pgguard: %s: %w", c.code, err)
		}
		r.Findings = append(r.Findings, found...)
	}
	return r, nil
}

// readable is the FROM and WHERE of relations in schemas $1 that the role
// can read.
const readable = `FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
	WHERE n.nspname = ANY($1::text[]) AND pg_catalog.has_schema_privilege(n.oid, 'USAGE')
	  AND (pg_catalog.has_table_privilege(c.oid, 'SELECT') OR pg_catalog.has_any_column_privilege(c.oid, 'SELECT'))`

// applicable are the SELECT policies of table c that apply to the role.
const applicable = `FROM pg_catalog.pg_policy p WHERE p.polrelid = c.oid AND p.polcmd IN ('r', '*')
	  AND (0 = ANY(p.polroles) OR EXISTS (SELECT 1 FROM unnest(p.polroles) o WHERE o <> 0 AND pg_catalog.pg_has_role(o, 'USAGE')))`

// roleChecks each return (object, detail) per problem.
var roleChecks = []struct {
	code, message string
	unsafe        bool
	sql           string
}{
	{CodeRoleAttribute, "the role has %s", true, `SELECT '', a.name FROM pg_catalog.pg_roles r,
		LATERAL (VALUES (r.rolsuper, 'SUPERUSER'), (r.rolbypassrls, 'BYPASSRLS'), (r.rolcreaterole, 'CREATEROLE'),
		  (r.rolcreatedb, 'CREATEDB'), (r.rolreplication, 'REPLICATION')) a(has, name)
		WHERE r.rolname = current_user AND a.has ORDER BY 2`},
	// MEMBER, not USAGE: SET ROLE is enough.
	{CodeRoleMembership, "the role is a member of %s, which can write or bypass row-level security", true, `SELECT rolname::text, rolname::text FROM pg_catalog.pg_roles
		WHERE rolname <> current_user AND pg_catalog.pg_has_role(oid, 'MEMBER')
		  AND NOT (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user)
		  AND (rolsuper OR rolbypassrls OR rolcreaterole OR rolreplication
		    OR rolname IN ('pg_write_all_data', 'pg_execute_server_program', 'pg_read_server_files', 'pg_write_server_files',
		      'pg_maintain', 'pg_signal_backend', 'pg_create_subscription'))
		ORDER BY 1`},
	{CodeCanCreate, "the role can create objects in this %s", true, `SELECT nspname::text, 'schema' FROM pg_catalog.pg_namespace
		WHERE nspname !~ '^pg_' AND nspname <> 'information_schema' AND pg_catalog.has_schema_privilege(oid, 'CREATE')
		UNION ALL SELECT current_database()::text, 'database' WHERE pg_catalog.has_database_privilege(current_database(), 'CREATE') ORDER BY 1`},
	{CodeOwner, "the role owns this relation (as %s), so it can write to it and row-level security does not apply", true, `SELECT n.nspname || '.' || c.relname, pg_catalog.pg_get_userbyid(c.relowner)::text
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		  AND pg_catalog.pg_has_role(c.relowner, 'MEMBER') ORDER BY 1`},
	{CodeCanWrite, "the role has %s on this relation", true, `SELECT n.nspname || '.' || c.relname, string_agg(p.name, ', ' ORDER BY p.name)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace,
		LATERAL (VALUES ('INSERT'), ('UPDATE'), ('DELETE'), ('TRUNCATE')) p(name)
		WHERE c.relkind IN ('r', 'p', 'v', 'f') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		  AND NOT pg_catalog.pg_has_role(c.relowner, 'MEMBER')
		  AND (pg_catalog.has_table_privilege(c.oid, p.name)
		    OR p.name IN ('INSERT', 'UPDATE') AND pg_catalog.has_any_column_privilege(c.oid, p.name))
		GROUP BY 1 ORDER BY 1`},
	{CodeNoRLS, "row-level security is off on this %s", false, `SELECT n.nspname || '.' || c.relname, CASE c.relkind WHEN 'f' THEN 'foreign table, which cannot have it' ELSE 'table' END
		` + readable + ` AND c.relkind IN ('r', 'p', 'f') AND NOT c.relrowsecurity ORDER BY 1`},
	{CodeRLSNoPolicy, "row-level security is on but no policy applies to the role, so this %s looks empty", false, `SELECT n.nspname || '.' || c.relname, 'table'
		` + readable + ` AND c.relkind IN ('r', 'p') AND c.relrowsecurity AND NOT EXISTS (SELECT 1 ` + applicable + ` AND p.polpermissive) ORDER BY 1`},
	// Permissive policies add up, so one that ignores the tenant is enough;
	// a restrictive one that checks it closes the gap again.
	{CodeRLSOpen, "policy %s lets the role read rows without checking " + TenantSetting, false, `SELECT n.nspname || '.' || c.relname, q.names
		FROM (SELECT c.oid, c.relnamespace, c.relname, (SELECT string_agg(p.polname, ', ' ORDER BY p.polname) ` + applicable + ` AND p.polpermissive
		    AND strpos(pg_catalog.pg_get_expr(p.polqual, p.polrelid), '` + TenantSetting + `') = 0) AS names
		  ` + readable + ` AND c.relkind IN ('r', 'p') AND c.relrowsecurity
		    AND NOT EXISTS (SELECT 1 ` + applicable + ` AND NOT p.polpermissive
		      AND strpos(pg_catalog.pg_get_expr(p.polqual, p.polrelid), '` + TenantSetting + `') > 0)) q
		JOIN pg_catalog.pg_class c ON c.oid = q.oid JOIN pg_catalog.pg_namespace n ON n.oid = q.relnamespace
		WHERE q.names IS NOT NULL ORDER BY 1`},
	{CodeView, "this %s reads its tables with its owner's rights, not the role's", false, `SELECT n.nspname || '.' || c.relname, CASE c.relkind WHEN 'm' THEN 'materialized view' ELSE 'view without security_invoker' END
		` + readable + ` AND (c.relkind = 'm' OR c.relkind = 'v'
		  AND NOT coalesce((SELECT bool_or(o.option_value::boolean) FROM pg_catalog.pg_options_to_table(c.reloptions) o WHERE o.option_name = 'security_invoker'), false))
		ORDER BY 1`},
}

// RLS returns the SQL that restricts role to the rows of the tenant in
// TenantSetting, for every table of s that has tenantColumn. It is meant to
// be read and run by the database's administrator.
func RLS(s schema.Snapshot, tenantColumn, role string) (string, error) {
	if !schema.ValidIdentifier(tenantColumn) || !schema.ValidIdentifier(role) {
		return "", errors.New("pgguard: invalid column or role name")
	}
	var b strings.Builder
	b.WriteString(`-- Row-level security for QueryBridge: ` + role + ` only sees rows of the tenant
-- that the gateway sets for each transaction, and none when it sets none.
--
-- READ THIS FIRST. ENABLE ROW LEVEL SECURITY affects every role except the
-- table's owner, superusers and BYPASSRLS roles: any other role that uses these
-- tables sees no rows until it has a policy of its own. Try it on a copy.
BEGIN;
`)
	tables := 0
	for _, r := range s.Resources {
		// The names end up in comments, where a line break would end them;
		// ValidIdentifier excludes control characters.
		if !schema.ValidIdentifier(r.Schema) || !schema.ValidIdentifier(r.Name) {
			return "", errors.New("pgguard: invalid table name")
		}
		name := pgsql.QuoteIdent(r.Schema) + "." + pgsql.QuoteIdent(r.Name)
		if r.Kind != schema.KindTable && r.Kind != schema.KindPartitionedTable {
			fmt.Fprintf(&b, "\n-- SKIPPED %s: a %s cannot have policies.\n", name, strings.ReplaceAll(string(r.Kind), "_", " "))
			if r.Kind == schema.KindView {
				fmt.Fprintf(&b, "-- It follows those of its tables after:\n-- ALTER VIEW %s SET (security_invoker = true);\n", name)
			}
			continue
		}
		i := slices.IndexFunc(r.Columns, func(c schema.Column) bool { return c.Name == tenantColumn })
		if i < 0 {
			fmt.Fprintf(&b, "\n-- SKIPPED %s: it has no column %s, so every row stays visible.\n", name, pgsql.QuoteIdent(tenantColumn))
			continue
		}
		col := pgsql.QuoteIdent(tenantColumn)
		if r.Columns[i].Category != schema.CategoryText || r.Columns[i].Array {
			col += "::text" // an index on the column itself is then not used
		}
		tables++
		fmt.Fprintf(&b, "\nALTER TABLE %s ENABLE ROW LEVEL SECURITY;\nCREATE POLICY qb_tenant ON %s FOR SELECT TO %s\n  USING (%s = current_setting('%s', true));\n",
			name, name, pgsql.QuoteIdent(role), col, TenantSetting)
	}
	if tables == 0 {
		return "", fmt.Errorf("pgguard: no table has a column %q", tenantColumn)
	}
	b.WriteString("\nCOMMIT;\n")
	return b.String(), nil
}
