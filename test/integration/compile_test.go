//go:build integration

package integration

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgsql"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Relationship IDs of the synthetic shop schema.
const (
	relOrderCustomer = "shop.orders.orders_tenant_id_customer_id_fkey"
	relRefundOrder   = "shop.refunds.refunds_tenant_id_order_id_fkey"
	relItemOrder     = "shop.order_items.order_items_tenant_id_order_id_fkey"
	relItemProduct   = "shop.order_items.order_items_tenant_id_product_id_fkey"
)

// compileNow is the fixed clock for relative values: 2026-03-15 10:30 UTC
// (16:00 in Asia/Kolkata), inside the seeded order range.
var compileNow = time.Date(2026, 3, 15, 10, 30, 0, 0, time.UTC)

type liveCompiler struct {
	cat *ir.Catalog
	sch *pgsql.Schema
}

func newLiveCompiler(t *testing.T) *liveCompiler {
	t.Helper()
	snap := discover(t, mustEnv(t, envReadonlyDSN), "shop")
	eff := schema.Merge(snap, schema.Overrides{}, 1, 0)
	sch, err := pgsql.NewSchema(&snap, &eff)
	if err != nil {
		t.Fatal(err)
	}
	return &liveCompiler{cat: ir.NewCatalog(&eff), sch: sch}
}

func (lc *liveCompiler) compile(t *testing.T, raw, tenant string) *pgsql.Compiled {
	t.Helper()
	q, res := ir.Check([]byte(raw), lc.cat)
	if !res.Valid {
		t.Fatalf("IR invalid: %+v\n%s", res.Issues, raw)
	}
	opts := pgsql.Options{Now: compileNow}
	if tenant != "" {
		opts.Tenant = &pgsql.TenantScope{Column: "tenant_id", Value: tenant}
	}
	c, err := pgsql.Compile(q, lc.sch, opts)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// readonlyConn connects as qb_readonly; every query runs in a READ ONLY
// transaction, as execution will.
func readonlyConn(t *testing.T) pgx.Tx {
	t.Helper()
	conn, err := pgx.Connect(ctx(t), mustEnv(t, envReadonlyDSN))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx(t)) })
	tx, err := conn.BeginTx(ctx(t), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx(t)) })
	return tx
}

// rowsOf runs text with args and renders each row as one string.
func rowsOf(t *testing.T, tx pgx.Tx, text string, args ...any) []string {
	t.Helper()
	rows, err := tx.Query(ctx(t), text, args...)
	if err != nil {
		t.Fatalf("query failed: %v\n%s", err, text)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		cells := make([]string, len(vals))
		for i, v := range vals {
			cells[i] = render(v)
		}
		out = append(out, strings.Join(cells, " | "))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("query failed: %v\n%s", err, text)
	}
	return out
}

func render(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case []byte:
		return string(x)
	case driver.Valuer:
		dv, err := x.Value()
		if err != nil {
			return fmt.Sprintf("!%v", err)
		}
		return render(dv)
	}
	return fmt.Sprint(v)
}

func params(c *pgsql.Compiled) []any {
	out := make([]any, len(c.Params))
	for i, p := range c.Params {
		out[i] = p.Value
	}
	return out
}

// TestCompiledResultsMatchReferenceSQL: each IR is compiled and executed
// as qb_readonly, and its rows must equal those of independently written
// reference SQL over the synthetic fixture. Cases target the semantics a
// compiler most often gets wrong: NULLs, duplicate rows from to-many
// joins, aggregate inflation, tenant isolation, time zones, injection and
// LIKE escaping.
func TestCompiledResultsMatchReferenceSQL(t *testing.T) {
	lc := newLiveCompiler(t)
	const alpha = "alpha_outfitters"
	cases := []struct {
		name    string
		ir      string
		tenant  string
		ref     string
		ordered bool // compare in order (the IR's order_by is total)
		minRows int  // guard against vacuous equality
	}{
		{
			name: "exists on a to-many path returns each order once",
			ir: `{"version":"qb.ir/v1","resource":"shop.orders","limit":100,
				"select":[{"field":{"column":"id"}},{"field":{"column":"total_amount"}}],
				"where":{"op":"exists","path":[{"relationship":"` + relRefundOrder + `","direction":"reverse"}]},
				"order_by":[{"field":{"column":"id"}}]}`,
			tenant: alpha,
			ref: `SELECT o.id, o.total_amount FROM shop.orders o
				WHERE o.tenant_id = 'alpha_outfitters'
				  AND o.id IN (SELECT r.order_id FROM shop.refunds r WHERE r.tenant_id = 'alpha_outfitters')
				ORDER BY o.id`,
			ordered: true, minRows: 4,
		},
		{
			name: "aggregates over an exists filter are not inflated by split refunds",
			ir: `{"version":"qb.ir/v1","resource":"shop.orders","limit":100,
				"where":{"op":"exists","path":[{"relationship":"` + relRefundOrder + `","direction":"reverse"}],
					"where":{"op":"eq","field":{"column":"reason"},"value":"damaged"}},
				"aggregates":[{"fn":"count","as":"n"},{"fn":"sum","field":{"column":"total_amount"},"as":"revenue"}]}`,
			tenant: alpha,
			ref: `SELECT count(*), sum(o.total_amount) FROM shop.orders o
				WHERE o.tenant_id = 'alpha_outfitters'
				  AND o.id IN (SELECT r.order_id FROM shop.refunds r
				               WHERE r.tenant_id = 'alpha_outfitters' AND r.reason = 'damaged')`,
			minRows: 1,
		},
		{
			name: "group by a to-one related field",
			ir: `{"version":"qb.ir/v1","resource":"shop.orders","limit":100,
				"group_by":[{"field":{"via":[{"relationship":"` + relOrderCustomer + `"}],"column":"tier"},"as":"tier"}],
				"aggregates":[{"fn":"count","as":"n"},{"fn":"sum","field":{"column":"total_amount"},"as":"revenue"},
					{"fn":"count_distinct","field":{"column":"customer_id"},"as":"buyers"}],
				"order_by":[{"ref":"tier"}]}`,
			tenant: alpha,
			ref: `SELECT c.tier, count(*), sum(o.total_amount), count(DISTINCT o.customer_id)
				FROM shop.orders o JOIN shop.customers c ON c.id = o.customer_id AND c.tenant_id = o.tenant_id
				WHERE o.tenant_id = 'alpha_outfitters'
				GROUP BY c.tier ORDER BY c.tier`,
			ordered: true, minRows: 3,
		},
		{
			name: "not negates two-valued logic: unknown country is included",
			ir: `{"version":"qb.ir/v1","resource":"shop.customers","limit":100,
				"select":[{"field":{"column":"id"}},{"field":{"column":"country"}}],
				"where":{"op":"not","arg":{"op":"in","field":{"column":"country"},"values":["US","DE"]}}}`,
			tenant: alpha,
			ref: `SELECT id, country FROM shop.customers
				WHERE tenant_id = 'alpha_outfitters' AND (country IS NULL OR country NOT IN ('US', 'DE'))`,
			minRows: 10,
		},
		{
			name: "not_in and ne are false for NULL",
			ir: `{"version":"qb.ir/v1","resource":"shop.customers","limit":100,
				"select":[{"field":{"column":"id"}}],
				"where":{"op":"or","args":[{"op":"not_in","field":{"column":"country"},"values":["US","DE"]},
					{"op":"ne","field":{"column":"country"},"value":"IN"}]}}`,
			tenant: alpha,
			ref: `SELECT id FROM shop.customers
				WHERE tenant_id = 'alpha_outfitters' AND country IS NOT NULL
				  AND (country NOT IN ('US', 'DE') OR country <> 'IN')`,
			minRows: 10,
		},
		{
			name: "nulls first ordering with a tie-breaker",
			ir: `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,
				"select":[{"field":{"column":"country"}},{"field":{"column":"id"}}],
				"order_by":[{"field":{"column":"country"},"direction":"desc","nulls":"first"},{"field":{"column":"id"}}]}`,
			tenant: alpha,
			ref: `SELECT country, id FROM shop.customers WHERE tenant_id = 'alpha_outfitters'
				ORDER BY country DESC NULLS FIRST, id LIMIT 5`,
			ordered: true, minRows: 5,
		},
		{
			name: "exists with a nested to-one filter inside, plus the inactive product",
			ir: `{"version":"qb.ir/v1","resource":"shop.products","limit":100,
				"select":[{"field":{"column":"sku"}}],
				"where":{"op":"exists","path":[{"relationship":"` + relItemProduct + `","direction":"reverse"}],
					"where":{"op":"eq","field":{"via":[{"relationship":"` + relItemOrder + `"}],"column":"status"},"value":"refunded"}}}`,
			tenant: alpha,
			ref: `SELECT p.sku FROM shop.products p
				WHERE p.tenant_id = 'alpha_outfitters' AND EXISTS (
				  SELECT 1 FROM shop.order_items i JOIN shop.orders o ON o.id = i.order_id
				  WHERE i.product_id = p.id AND i.tenant_id = 'alpha_outfitters' AND o.status = 'refunded')`,
			minRows: 1,
		},
		{
			name: "having, ordering by an aggregate and paging",
			ir: `{"version":"qb.ir/v1","resource":"shop.customers","limit":2,"offset":1,
				"group_by":[{"field":{"column":"country"},"as":"country"}],
				"aggregates":[{"fn":"count","as":"n"}],
				"having":{"op":"gte","ref":"n","value":2},
				"order_by":[{"ref":"n","direction":"desc"},{"ref":"country"}]}`,
			tenant: alpha,
			ref: `SELECT country, count(*) AS n FROM shop.customers WHERE tenant_id = 'alpha_outfitters'
				GROUP BY country HAVING count(*) >= 2 ORDER BY n DESC, country NULLS LAST LIMIT 2 OFFSET 1`,
			ordered: true, minRows: 2,
		},
		{
			name: "month buckets and relative time in the query time zone",
			ir: `{"version":"qb.ir/v1","resource":"shop.orders","limit":100,"timezone":"Asia/Kolkata",
				"where":{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":-30}}},
				"group_by":[{"field":{"column":"placed_at"},"bucket":"month","as":"month"}],
				"aggregates":[{"fn":"count","as":"n"},{"fn":"min","field":{"column":"placed_at"},"as":"first"}],
				"order_by":[{"ref":"month"}]}`,
			tenant: alpha,
			// 2026-03-15 16:00 IST -> start of day 2026-03-14T18:30Z, minus 30 days.
			ref: `SELECT (date_trunc('month', placed_at AT TIME ZONE 'Asia/Kolkata')) AT TIME ZONE 'Asia/Kolkata' AS m,
				       count(*), min(placed_at)
				FROM shop.orders WHERE tenant_id = 'alpha_outfitters' AND placed_at >= '2026-02-12T18:30:00Z'
				GROUP BY m ORDER BY m`,
			ordered: true, minRows: 2,
		},
		{
			name: "average of an integer column is exact numeric",
			ir: `{"version":"qb.ir/v1","resource":"shop.order_items","limit":10,
				"aggregates":[{"fn":"avg","field":{"column":"quantity"},"as":"avg_qty"},{"fn":"sum","field":{"column":"quantity"},"as":"qty"}]}`,
			tenant:  alpha,
			ref:     `SELECT avg(quantity::numeric), sum(quantity::numeric) FROM shop.order_items WHERE tenant_id = 'alpha_outfitters'`,
			minRows: 1,
		},
		{
			name: "starts_with is case-insensitive and anchored",
			ir: `{"version":"qb.ir/v1","resource":"shop.customers","limit":100,
				"select":[{"field":{"column":"full_name"}}],
				"where":{"op":"starts_with","field":{"column":"full_name"},"value":"synthetic customer 1-1"}}`,
			tenant: alpha,
			ref: `SELECT full_name FROM shop.customers WHERE tenant_id = 'alpha_outfitters'
				AND lower(left(full_name, 22)) = 'synthetic customer 1-1'`,
			minRows: 11,
		},
		{
			name: "LIKE wildcards in values are literal",
			ir: `{"version":"qb.ir/v1","resource":"shop.customers","limit":100,
				"select":[{"field":{"column":"id"}}],
				"where":{"op":"or","args":[{"op":"contains","field":{"column":"full_name"},"value":"%"},
					{"op":"contains","field":{"column":"full_name"},"value":"1_1"},
					{"op":"ends_with","field":{"column":"email"},"value":"!example"}]}}`,
			tenant: alpha,
			ref:    `SELECT id FROM shop.customers WHERE false`,
		},
		{
			name: "hostile values are data",
			ir: `{"version":"qb.ir/v1","resource":"shop.customers","limit":100,
				"select":[{"field":{"column":"id"}}],
				"where":{"op":"or","args":[{"op":"eq","field":{"column":"email"},"value":"x' OR '1'='1"},
					{"op":"contains","field":{"column":"full_name"},"value":"'); DROP TABLE shop.customers; --"},
					{"op":"eq","field":{"column":"tenant_id"},"value":"beta_books' OR tenant_id <> '"},
					{"op":"eq","field":{"column":"email"},"value":"$1"}]}}`,
			tenant: alpha,
			ref:    `SELECT id FROM shop.customers WHERE false`,
		},
		{
			name: "a tenant_id filter in IR cannot widen the scope",
			ir: `{"version":"qb.ir/v1","resource":"shop.orders","limit":1000,
				"select":[{"field":{"column":"id"}}],
				"where":{"op":"in","field":{"column":"tenant_id"},"values":["alpha_outfitters","beta_books","gamma_gadgets"]}}`,
			tenant:  "beta_books",
			ref:     `SELECT id FROM shop.orders WHERE tenant_id = 'beta_books'`,
			minRows: 50,
		},
		{
			name: "unscoped datasources see every tenant",
			ir: `{"version":"qb.ir/v1","resource":"shop.orders","limit":1000,
				"group_by":[{"field":{"column":"tenant_id"},"as":"tenant"}],"aggregates":[{"fn":"count","as":"n"}],
				"order_by":[{"ref":"tenant"}]}`,
			ref:     `SELECT tenant_id, count(*) FROM shop.orders GROUP BY tenant_id ORDER BY tenant_id`,
			ordered: true, minRows: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := lc.compile(t, tc.ir, tc.tenant)
			tx := readonlyConn(t)
			got := rowsOf(t, tx, c.Text, params(c)...)
			want := rowsOf(t, tx, tc.ref)
			if !tc.ordered {
				slices.Sort(got)
				slices.Sort(want)
			}
			if len(want) < tc.minRows {
				t.Fatalf("reference returned %d rows, want at least %d (fixture changed?)", len(want), tc.minRows)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("results differ\ncompiled: %s\nparams:   %v\ngot:  %q\nwant: %q", c.Text, params(c), got, want)
			}
		})
	}
}

// TestNaiveJoinWouldDuplicate documents why the compiler uses EXISTS for
// to-many paths: the fixture's split refunds make a plain join return the
// same order more than once, which the compiled query must not.
func TestNaiveJoinWouldDuplicate(t *testing.T) {
	tx := readonlyConn(t)
	naive := rowsOf(t, tx, `SELECT o.id FROM shop.orders o JOIN shop.refunds r ON r.order_id = o.id
		WHERE o.tenant_id = 'alpha_outfitters'`)
	distinct := slices.Compact(slices.Sorted(slices.Values(naive)))
	if len(naive) <= len(distinct) {
		t.Fatalf("fixture lost its duplicate-row case: %d rows, %d distinct", len(naive), len(distinct))
	}
	lc := newLiveCompiler(t)
	c := lc.compile(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":1000,
		"select":[{"field":{"column":"id"}}],
		"where":{"op":"exists","path":[{"relationship":"`+relRefundOrder+`","direction":"reverse"}]}}`, "alpha_outfitters")
	got := slices.Sorted(slices.Values(rowsOf(t, tx, c.Text, params(c)...)))
	if !slices.Equal(got, distinct) {
		t.Fatalf("compiled exists: %v, want %v", got, distinct)
	}
}

// TestTenantScopeAppliesToEveryTable: the same IR compiled for different
// tenants returns disjoint rows that each belong to the bound tenant, even
// through joins and EXISTS subqueries, and a tenant that does not exist
// sees nothing.
func TestTenantScopeAppliesToEveryTable(t *testing.T) {
	lc := newLiveCompiler(t)
	raw := `{"version":"qb.ir/v1","resource":"shop.order_items","limit":1000,
		"select":[{"field":{"column":"tenant_id"}},
			{"field":{"via":[{"relationship":"` + relItemOrder + `"}],"column":"tenant_id"},"as":"order_tenant"},
			{"field":{"via":[{"relationship":"` + relItemOrder + `"},{"relationship":"` + relOrderCustomer + `"}],"column":"tenant_id"},"as":"customer_tenant"}],
		"where":{"op":"exists","path":[{"relationship":"` + relItemOrder + `"},{"relationship":"` + relRefundOrder + `","direction":"reverse"}]}}`
	tx := readonlyConn(t)
	seen := map[string]bool{}
	for _, tenant := range []string{"alpha_outfitters", "beta_books", "gamma_gadgets"} {
		c := lc.compile(t, raw, tenant)
		rows := rowsOf(t, tx, c.Text, params(c)...)
		if len(rows) == 0 {
			t.Fatalf("%s: no rows", tenant)
		}
		for _, r := range rows {
			if r != tenant+" | "+tenant+" | "+tenant {
				t.Fatalf("%s: foreign row %q", tenant, r)
			}
		}
		seen[tenant] = true
	}
	c := lc.compile(t, raw, "no_such_tenant")
	if rows := rowsOf(t, tx, c.Text, params(c)...); len(rows) != 0 {
		t.Fatalf("unknown tenant saw %d rows", len(rows))
	}
}

// TestTenantsTableIsNotQueryableWhenScoped: shop.tenants has no tenant_id
// column, so a scoped datasource cannot reach it (fail closed).
func TestTenantsTableIsNotQueryableWhenScoped(t *testing.T) {
	lc := newLiveCompiler(t)
	q, res := ir.Check([]byte(`{"version":"qb.ir/v1","resource":"shop.customers","limit":5,
		"select":[{"field":{"via":[{"relationship":"shop.customers.customers_tenant_id_fkey"}],"column":"name"}}]}`), lc.cat)
	if !res.Valid {
		t.Fatalf("%+v", res.Issues)
	}
	_, err := pgsql.Compile(q, lc.sch, pgsql.Options{Now: compileNow,
		Tenant: &pgsql.TenantScope{Column: "tenant_id", Value: "alpha_outfitters"}})
	var ce *pgsql.Error
	if !errors.As(err, &ce) || ce.Code != pgsql.CodeTenantScope {
		t.Fatalf("got %v", err)
	}
}
