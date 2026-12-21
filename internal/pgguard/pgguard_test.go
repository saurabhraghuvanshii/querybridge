package pgguard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

type noDB struct{ t *testing.T }

func (n noDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	n.t.Error("started a transaction")
	return nil, errors.New("no")
}

func TestReadTxNeedsScope(t *testing.T) {
	ok := Scope{Tenant: "a", StatementTimeout: time.Second, LockTimeout: time.Second}
	for name, edit := range map[string]func(*Scope){
		"no tenant":            func(s *Scope) { s.Tenant = "" },
		"no statement timeout": func(s *Scope) { s.StatementTimeout = 0 },
		"timeout below 1ms":    func(s *Scope) { s.StatementTimeout = time.Microsecond }, // 0 would mean none
		"no lock timeout":      func(s *Scope) { s.LockTimeout = 0 },
	} {
		s := ok
		edit(&s)
		if err := ReadTx(context.Background(), noDB{t}, s, func(pgx.Tx) error { t.Error("ran"); return nil }); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRLS(t *testing.T) {
	col := func(name string, c schema.Category) schema.Column { return schema.Column{Name: name, Category: c} }
	s := schema.Snapshot{Resources: []schema.Resource{
		{Schema: "shop", Name: "orders", Kind: schema.KindTable, Columns: []schema.Column{col("tenant_id", schema.CategoryText)}},
		{Schema: "shop", Name: `we"ird; DROP TABLE x`, Kind: schema.KindPartitionedTable, Columns: []schema.Column{col("tenant_id", schema.CategoryUUID)}},
		{Schema: "shop", Name: "regions", Kind: schema.KindTable, Columns: []schema.Column{col("id", schema.CategoryText)}},
		{Schema: "shop", Name: "recent", Kind: schema.KindView, Columns: []schema.Column{col("tenant_id", schema.CategoryText)}},
	}}
	got, err := RLS(s, "tenant_id", "qb_readonly")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ALTER TABLE \"shop\".\"orders\" ENABLE ROW LEVEL SECURITY;\nCREATE POLICY qb_tenant ON \"shop\".\"orders\" FOR SELECT TO \"qb_readonly\"\n  USING (\"tenant_id\" = current_setting('qb.tenant', true));",
		`CREATE POLICY qb_tenant ON "shop"."we""ird; DROP TABLE x" FOR SELECT`,
		`USING ("tenant_id"::text = current_setting('qb.tenant', true))`,
		`-- SKIPPED "shop"."regions": it has no column "tenant_id", so every row stays visible.`,
		`-- ALTER VIEW "shop"."recent" SET (security_invoker = true);`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
	bad := schema.Snapshot{Resources: []schema.Resource{{Schema: "shop", Name: "a\nDROP TABLE x; --", Kind: schema.KindView}}}
	for name, f := range map[string]func() (string, error){
		"line break in a comment": func() (string, error) { return RLS(bad, "tenant_id", "r") },
		"no table":                func() (string, error) { return RLS(s, "org_id", "r") },
		"bad role":                func() (string, error) { return RLS(s, "tenant_id", "") },
	} {
		if sql, err := f(); err == nil {
			t.Errorf("%s: %s", name, sql)
		}
	}
}
