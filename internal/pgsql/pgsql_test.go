package pgsql

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

var update = flag.Bool("update", false, "rewrite testdata/golden files")

// fixedNow is the evaluation instant for relative values in golden tests.
var fixedNow = time.Date(2026, 3, 15, 10, 30, 0, 0, time.UTC)

var alpha = &TenantScope{Column: "tenant_id", Value: "alpha_outfitters"}

type fixture struct {
	snap schema.Snapshot
	eff  schema.Effective
	cat  *ir.Catalog
	sch  *Schema
}

func load(t testing.TB, snap schema.Snapshot, o schema.Overrides) *fixture {
	t.Helper()
	if err := schema.Normalize(&snap); err != nil {
		t.Fatal(err)
	}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	f := &fixture{snap: snap}
	f.eff = schema.Merge(f.snap, o, 1, 1)
	if len(f.eff.Issues) > 0 {
		t.Fatalf("merge issues: %+v", f.eff.Issues)
	}
	f.cat = ir.NewCatalog(&f.eff)
	var err error
	if f.sch, err = NewSchema(&f.snap, &f.eff); err != nil {
		t.Fatal(err)
	}
	return f
}

func shop(t testing.TB) *fixture {
	t.Helper()
	raw, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var s schema.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return load(t, s, schema.Overrides{})
}

func (f *fixture) compile(t testing.TB, raw string, tenant *TenantScope) (*Compiled, error) {
	t.Helper()
	q, res := ir.Check([]byte(raw), f.cat)
	if !res.Valid {
		t.Fatalf("IR invalid: %+v", res.Issues)
	}
	return Compile(q, f.sch, Options{Now: fixedNow, Tenant: tenant})
}

func (f *fixture) mustCompile(t testing.TB, raw string, tenant *TenantScope) *Compiled {
	t.Helper()
	c, err := f.compile(t, raw, tenant)
	if err != nil {
		t.Fatal(err)
	}
	checkWellFormed(t, c)
	return c
}

var (
	placeholder   = regexp.MustCompile(`\$([0-9]+)::`)
	quotedIdent   = regexp.MustCompile(`"(?:[^"]|"")*"`)
	stringLiteral = regexp.MustCompile(`'[^']*'`)
)

// checkWellFormed asserts structural invariants every compiled query must
// satisfy: one SELECT statement, no SELECT *, every parameter referenced
// and every reference bound, positions dense.
func checkWellFormed(t testing.TB, c *Compiled) {
	t.Helper()
	// Outside quoted identifiers, the text is one statement with no comments.
	bare := quotedIdent.ReplaceAllString(c.Text, `""`)
	for _, lit := range stringLiteral.FindAllString(bare, -1) {
		// The only string literals are date_trunc units and the LIKE escape.
		if !slices.Contains([]string{"'!'", "'hour'", "'day'", "'week'", "'month'", "'quarter'", "'year'"}, lit) {
			t.Fatalf("unexpected string literal %s in %s", lit, c.Text)
		}
	}
	if !strings.HasPrefix(c.Text, "SELECT ") || strings.ContainsAny(bare, ";") || strings.Contains(bare, "--") ||
		strings.Contains(bare, "/*") || strings.Contains(bare, "*") && !strings.Contains(bare, "count(*)") {
		t.Fatalf("not a single explicit SELECT: %s", c.Text)
	}
	used := map[int]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(c.Text, -1) {
		n, _ := strconv.Atoi(m[1])
		if n < 1 || n > len(c.Params) {
			t.Fatalf("placeholder $%d out of range (%d params): %s", n, len(c.Params), c.Text)
		}
		used[n] = true
	}
	for i, p := range c.Params {
		if p.Position != i+1 || !used[p.Position] {
			t.Fatalf("parameter %d unused or misnumbered: %+v", i+1, p)
		}
	}
}

func render(c *Compiled) []byte {
	var b bytes.Buffer
	b.WriteString(c.Text)
	b.WriteString("\n\n-- parameters\n")
	for _, p := range c.Params {
		v, _ := json.Marshal(p.Value)
		b.WriteString("-- $" + strconv.Itoa(p.Position) + " " + p.Type + " = " + string(v) + "\n")
	}
	b.WriteString("-- columns\n")
	for _, col := range c.Columns {
		null := ""
		if col.Type.Nullable {
			null = " null"
		}
		b.WriteString("-- " + col.Name + " " + string(col.Type.Category) + null + "\n")
	}
	return b.Bytes()
}

// TestGoldenSQL compiles every IR corpus plan (phase 04) with tenant
// scoping and compares SQL text, parameters and output columns with
// reviewed golden files.
// tableAlias matches each table reference's alias in compiled SQL.
var tableAlias = regexp.MustCompile(`" AS (t[0-9]+)\b`)

func TestGoldenSQL(t *testing.T) {
	f := shop(t)
	files, _ := filepath.Glob("../ir/testdata/valid/*.json")
	extra, _ := filepath.Glob("testdata/cases/*.json")
	files = append(files, extra...)
	if len(files) < 10 {
		t.Fatalf("corpus too small: %d", len(files))
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			c := f.mustCompile(t, string(raw), alpha)
			got := render(c)
			golden := filepath.Join("testdata", "golden", name+".sql")
			if *update {
				_ = os.MkdirAll(filepath.Dir(golden), 0o755)
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("missing golden (run with -update and review): %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("SQL differs from %s:\n%s", golden, got)
			}
			// Deterministic: compiling again yields identical output.
			again := f.mustCompile(t, string(raw), alpha)
			if !bytes.Equal(render(again), got) {
				t.Fatal("compilation is not deterministic")
			}
			// The tenant is always $1, and every table alias (base, joins,
			// EXISTS) carries its own tenant condition.
			if c.Params[0].Value != "alpha_outfitters" {
				t.Fatalf("tenant not bound as $1: %s", c.Text)
			}
			for _, m := range tableAlias.FindAllStringSubmatch(c.Text, -1) {
				if !strings.Contains(c.Text, m[1]+`."tenant_id" = $1::text`) {
					t.Fatalf("alias %s has no tenant condition: %s", m[1], c.Text)
				}
			}
		})
	}
}

func TestValuesNeverAppearInSQL(t *testing.T) {
	f := shop(t)
	plan := func(lit string) string {
		return `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"id"}}],
			"where":{"op":"or","args":[
				{"op":"eq","field":{"column":"email"},"value":` + lit + `},
				{"op":"contains","field":{"column":"full_name"},"value":` + lit + `},
				{"op":"in","field":{"column":"country"},"values":[` + lit + `]}]}}`
	}
	benign := f.mustCompile(t, plan(`"benign"`), alpha)
	hostile := []string{
		`x' OR '1'='1`,
		`'; DROP TABLE shop.orders; --`,
		`$1`,
		`") OR true --`,
		`%_!\`,
		"line\nbreak /* c */",
	}
	for _, h := range hostile {
		lit, _ := json.Marshal(h)
		c := f.mustCompile(t, plan(string(lit)), alpha)
		// The SQL text does not depend on the value at all.
		if c.Text != benign.Text {
			t.Fatalf("SQL text depends on the value %q:\n%s\n%s", h, c.Text, benign.Text)
		}
		if c.Params[1].Value != h || c.Params[3].Value != h {
			t.Fatalf("value %q not bound verbatim: %+v", h, c.Params)
		}
	}
}

func TestLikePatternsAreEscaped(t *testing.T) {
	f := shop(t)
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"id"}}],
		"where":{"op":"and","args":[
			{"op":"contains","field":{"column":"email"},"value":"50%_off!"},
			{"op":"starts_with","field":{"column":"full_name"},"value":"A_","case_sensitive":true},
			{"op":"ends_with","field":{"column":"email"},"value":".example"}]}}`, alpha)
	want := []any{"alpha_outfitters", "%50!%!_off!!%", "A!_%", "%.example", int64(5)}
	var got []any
	for _, p := range c.Params {
		got = append(got, p.Value)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("params %v, want %v", got, want)
	}
	if !strings.Contains(c.Text, `t0."email" ILIKE $2::text ESCAPE '!'`) || !strings.Contains(c.Text, `t0."full_name" LIKE $3::text ESCAPE '!'`) {
		t.Fatalf("like compilation: %s", c.Text)
	}
}

// weird is a synthetic schema whose identifiers need quoting.
func weird(t *testing.T) *fixture {
	col := func(name string, c schema.Category, nullable bool) schema.Column {
		return schema.Column{Name: name, Type: string(c), Category: c, Nullable: nullable}
	}
	return load(t, schema.Snapshot{
		Format: schema.FormatV1,
		Resources: []schema.Resource{
			{Schema: `Odd "Schema"`, Name: `select`, Kind: schema.KindTable,
				Columns:    []schema.Column{col("id", schema.CategoryInteger, false), col(`we"ird; --`, schema.CategoryText, true), col("Org", schema.CategoryText, false)},
				PrimaryKey: &schema.Key{Name: "pk", Columns: []string{"id"}}},
		},
	}, schema.Overrides{})
}

func TestIdentifiersAreQuotedFromTheRegistry(t *testing.T) {
	f := weird(t)
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"Odd \"Schema\".select","limit":1,
		"select":[{"field":{"column":"we\"ird; --"}}],"order_by":[{"field":{"column":"id"}}]}`, &TenantScope{Column: "Org", Value: "o1"})
	want := `SELECT t0."we""ird; --" AS "we""ird; --" FROM "Odd ""Schema"""."select" AS t0 WHERE t0."Org" = $1::text ORDER BY t0."id" ASC NULLS LAST LIMIT $2::bigint`
	if c.Text != want {
		t.Fatalf("got  %s\nwant %s", c.Text, want)
	}
}

func TestTenantScopeFailsClosed(t *testing.T) {
	f := weird(t)
	_, err := f.compile(t, `{"version":"qb.ir/v1","resource":"Odd \"Schema\".select","limit":1,"select":[{"field":{"column":"id"}}]}`,
		&TenantScope{Column: "tenant_id", Value: "x"})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeTenantScope || ce.Path != "/resource" {
		t.Fatalf("got %v", err)
	}
	// Unscoped compilation has no tenant parameter at all.
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"Odd \"Schema\".select","limit":1,"select":[{"field":{"column":"id"}}]}`, nil)
	if len(c.Params) != 1 || strings.Contains(c.Text, "WHERE") {
		t.Fatalf("unscoped: %s %+v", c.Text, c.Params)
	}
}

// joinFixture has a declared relationship onto a non-unique column, one
// onto a primary key, and a one_to_one foreign key.
func joinFixture(t *testing.T) *fixture {
	col := func(name string, c schema.Category) schema.Column {
		return schema.Column{Name: name, Type: string(c), Category: c}
	}
	snap := schema.Snapshot{
		Format: schema.FormatV1,
		Resources: []schema.Resource{
			{Schema: "app", Name: "accounts", Kind: schema.KindTable,
				Columns:    []schema.Column{col("id", schema.CategoryInteger), col("org", schema.CategoryText), col("email", schema.CategoryText)},
				PrimaryKey: &schema.Key{Name: "accounts_pkey", Columns: []string{"id"}}},
			{Schema: "app", Name: "profiles", Kind: schema.KindTable,
				Columns:    []schema.Column{col("account_id", schema.CategoryInteger), col("org", schema.CategoryText), col("bio", schema.CategoryText)},
				PrimaryKey: &schema.Key{Name: "profiles_pkey", Columns: []string{"account_id"}}},
			{Schema: "app", Name: "notes", Kind: schema.KindTable,
				Columns:    []schema.Column{col("id", schema.CategoryInteger), col("org", schema.CategoryText), col("author_email", schema.CategoryText), col("account_ref", schema.CategoryInteger)},
				PrimaryKey: &schema.Key{Name: "notes_pkey", Columns: []string{"id"}}},
		},
		Relationships: []schema.Relationship{{Name: "profiles_account_fk", Source: schema.SourceForeignKey,
			From: schema.Endpoint{Resource: "app.profiles", Columns: []string{"account_id"}},
			To:   schema.Endpoint{Resource: "app.accounts", Columns: []string{"id"}}}},
	}
	return load(t, snap, schema.Overrides{DeclaredRelationships: []schema.DeclaredRelationship{
		{Name: "notes_by_email", Cardinality: schema.ManyToOne,
			From: schema.Endpoint{Resource: "app.notes", Columns: []string{"author_email"}},
			To:   schema.Endpoint{Resource: "app.accounts", Columns: []string{"email"}}},
		{Name: "notes_account", Cardinality: schema.ManyToOne,
			From: schema.Endpoint{Resource: "app.notes", Columns: []string{"account_ref"}},
			To:   schema.Endpoint{Resource: "app.accounts", Columns: []string{"id"}}},
	}})
}

func TestJoinsOnlyOnUniqueKeys(t *testing.T) {
	f := joinFixture(t)
	org := &TenantScope{Column: "org", Value: "o1"}
	// Declared relationship onto a non-unique column: following it could
	// duplicate notes, so it is refused even though IR validation accepts it.
	_, err := f.compile(t, `{"version":"qb.ir/v1","resource":"app.notes","limit":5,
		"select":[{"field":{"via":[{"relationship":"app.notes.notes_by_email"}],"column":"id"}}]}`, org)
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeUnsafeJoin || ce.Path != "/select/0/field/via/0" {
		t.Fatalf("got %v", err)
	}
	// The same relationship is fine in EXISTS (a semi-join cannot duplicate).
	f.mustCompile(t, `{"version":"qb.ir/v1","resource":"app.notes","limit":5,"select":[{"field":{"column":"id"}}],
		"where":{"op":"exists","path":[{"relationship":"app.notes.notes_by_email"}]}}`, org)
	// Declared onto a primary key, and reverse one_to_one: unique, allowed.
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"app.notes","limit":5,
		"select":[{"field":{"via":[{"relationship":"app.notes.notes_account"}],"column":"email"}}]}`, org)
	if !strings.Contains(c.Text, `LEFT JOIN "app"."accounts" AS t1 ON t1."id" = t0."account_ref" AND t1."org" = $1::text`) {
		t.Fatalf("declared join: %s", c.Text)
	}
	c = f.mustCompile(t, `{"version":"qb.ir/v1","resource":"app.accounts","limit":5,
		"select":[{"field":{"via":[{"relationship":"app.profiles.profiles_account_fk","direction":"reverse"}],"column":"bio"}}]}`, org)
	if !strings.Contains(c.Text, `LEFT JOIN "app"."profiles" AS t1 ON t1."account_id" = t0."id" AND t1."org" = $1::text`) {
		t.Fatalf("reverse one_to_one join: %s", c.Text)
	}
}

func TestSharedPathsShareOneJoin(t *testing.T) {
	f := shop(t)
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,
		"select":[{"field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"email"}},
		          {"field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"tier"}}],
		"where":{"op":"eq","field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"tier"},"value":"gold"}}`, alpha)
	if strings.Count(c.Text, "LEFT JOIN") != 1 {
		t.Fatalf("expected one join: %s", c.Text)
	}
}

func TestNotUsesTwoValuedLogic(t *testing.T) {
	f := shop(t)
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"id"}}],
		"where":{"op":"not","arg":{"op":"eq","field":{"column":"country"},"value":"US"}}}`, alpha)
	if !strings.Contains(c.Text, `NOT COALESCE(t0."country" = $2::text, false)`) {
		t.Fatalf("not: %s", c.Text)
	}
	// Positive leaves are not wrapped, so they stay index-friendly.
	c = f.mustCompile(t, `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"id"}}],
		"where":{"op":"ne","field":{"column":"country"},"value":"US"}}`, alpha)
	if strings.Contains(c.Text, "COALESCE") {
		t.Fatalf("ne must not be wrapped: %s", c.Text)
	}
}

func TestRelativeValuesResolveAtCompileTime(t *testing.T) {
	f := shop(t)
	raw := `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"timezone":"Asia/Kolkata","select":[{"field":{"column":"id"}}],
		"where":{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":-7}}}}`
	q, res := ir.Check([]byte(raw), f.cat)
	if !res.Valid {
		t.Fatal(res.Issues)
	}
	// 2026-03-15T10:30Z is 16:00 in Kolkata; start of that day minus 7 days
	// is 2026-03-08T00:00+05:30 = 2026-03-07T18:30Z.
	c, err := Compile(q, f.sch, Options{Now: fixedNow, Tenant: alpha})
	if err != nil {
		t.Fatal(err)
	}
	if c.Params[1].Value != "2026-03-07T18:30:00Z" || c.Params[1].Type != "timestamptz" {
		t.Fatalf("relative param: %+v", c.Params[1])
	}
	if _, err := Compile(q, f.sch, Options{Tenant: alpha}); err == nil {
		t.Fatal("compiling without a clock must fail")
	}
}

func TestBucketsUseTheQueryTimezone(t *testing.T) {
	f := shop(t)
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":12,"timezone":"Europe/Berlin",
		"group_by":[{"field":{"column":"placed_at"},"bucket":"week","as":"week"}],"aggregates":[{"fn":"count","as":"n"}],
		"having":{"op":"gt","ref":"n","value":1},"order_by":[{"ref":"week"}]}`, alpha)
	want := `SELECT date_trunc('week', t0."placed_at", $2::text) AS "week", count(*) AS "n" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text GROUP BY date_trunc('week', t0."placed_at", $2::text) HAVING count(*) > $3::bigint ORDER BY "week" ASC NULLS LAST LIMIT $4::bigint`
	if c.Text != want || c.Params[1].Value != "Europe/Berlin" {
		t.Fatalf("got  %s\nwant %s\n%+v", c.Text, want, c.Params)
	}
}

func TestCompileRequiresValidatedQuery(t *testing.T) {
	f := shop(t)
	q, issues := ir.Parse([]byte(`{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}]}`))
	if len(issues) > 0 {
		t.Fatal(issues)
	}
	_, err := Compile(q, f.sch, Options{Now: fixedNow})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeNotValidated {
		t.Fatalf("unvalidated query compiled: %v", err)
	}
	if _, err := Compile(nil, f.sch, Options{Now: fixedNow}); err == nil {
		t.Fatal("nil query compiled")
	}
}

func TestNewSchemaRejectsMismatchedEffective(t *testing.T) {
	f := shop(t)
	other := joinFixture(t)
	if _, err := NewSchema(&f.snap, &other.eff); err == nil {
		t.Fatal("mismatched snapshot accepted")
	}
}

func TestEnumParametersCastToTheEnumType(t *testing.T) {
	f := shop(t)
	c := f.mustCompile(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}],
		"where":{"op":"in","field":{"column":"status"},"values":["paid","shipped"]}}`, alpha)
	if !strings.Contains(c.Text, `t0."status" IN ($2::"shop"."order_status", $3::"shop"."order_status")`) || c.Params[1].Type != "shop.order_status" {
		t.Fatalf("enum: %s %+v", c.Text, c.Params)
	}
}
