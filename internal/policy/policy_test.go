package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

const alpha = "alpha_outfitters"

var tenantColumn = "tenant_id"

func user(roles ...string) auth.Principal {
	return auth.Principal{ApplicationID: "host_app", Tenant: alpha, Subject: "1001", Roles: roles}
}

func shop(t testing.TB) schema.Snapshot {
	t.Helper()
	raw, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var s schema.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func rulesDoc(rules string) string {
	return `{"format":"qb.policy/v1","rules":[` + rules + `]}`
}

func mustDecode(t testing.TB, doc string) Document {
	t.Helper()
	d, err := Decode([]byte(doc))
	if err != nil {
		t.Fatalf("%v\n%s", err, doc)
	}
	return d
}

// env is a principal's access to the shop schema.
type env struct {
	t   testing.TB
	a   *Access
	eff schema.Effective
	cat *ir.Catalog
}

func access(t testing.TB, doc string, p auth.Principal, o schema.Overrides) env {
	t.Helper()
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	s := shop(t)
	raw, eff := schema.Merge(s, schema.Overrides{}, 1, 0), schema.Merge(s, o, 1, 1)
	a := Resolve(mustDecode(t, doc), &raw, &eff, &tenantColumn, p)
	e := env{t: t, a: a, eff: a.Schema()}
	e.cat = ir.NewCatalog(&e.eff)
	return e
}

// columns lists what is visible, as "table.column", without tenant columns.
func (e env) columns() []string {
	out := []string{}
	for _, r := range e.eff.Resources {
		for _, c := range r.Columns {
			if c.Name != tenantColumn {
				out = append(out, r.Name+"."+c.Name)
			}
		}
	}
	return out
}

// ask validates and authorizes a query. It returns "resource=condition" for
// each row filter, or the issues as "code@path".
func (e env) ask(query string) (filters, issues []string) {
	e.t.Helper()
	q, res := ir.Check([]byte(query), e.cat)
	if !res.Valid {
		for _, is := range res.Issues {
			issues = append(issues, is.Code+"@"+is.Path)
		}
		return nil, issues
	}
	d, found := e.a.Authorize(q)
	for _, is := range found {
		issues = append(issues, is.Code+"@"+is.Path)
	}
	for _, id := range slices.Sorted(maps.Keys(d.RowFilters)) {
		b, err := json.Marshal(d.RowFilters[id])
		if err != nil {
			e.t.Fatal(err)
		}
		filters = append(filters, id+"="+string(b))
	}
	return filters, issues
}

func query(resource, rest string) string {
	return `{"version":"qb.ir/v1","resource":"` + resource + `","limit":10,` + rest + `}`
}

func sel(cols ...string) string {
	items := make([]string, len(cols))
	for i, c := range cols {
		items[i] = `{"field":{"column":"` + c + `"}}`
	}
	return `"select":[` + strings.Join(items, ",") + `]`
}

func expect(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\ngot  %q\nwant %q", what, got, want)
	}
}

func TestDecodeRejects(t *testing.T) {
	rule := func(resources string) string {
		return rulesDoc(`{"id":"a","roles":["r"],"resources":` + resources + `}`)
	}
	rows := func(p string) string { return rule(`{"shop.orders":{"columns":["id"],"rows":` + p + `}}`) }
	many := strings.Repeat(`{"op":"eq","field":{"column":"id"},"value":1},`, 49)
	for name, tc := range map[string]struct{ doc, path string }{
		"not an object":          {`[]`, "policy"},
		"not JSON":               {`{"format":`, "policy"},
		"trailing data":          {rulesDoc("") + `{}`, "policy"},
		"invalid UTF-8":          {"{\"format\":\"\xff\"}", "policy"},
		"wrong format":           {`{"format":"qb.policy/v2","rules":[]}`, "format"},
		"unknown field":          {`{"format":"qb.policy/v1","rules":[],"deny":[]}`, "policy"},
		"repeated key":           {`{"format":"qb.policy/v1","rules":[],"rules":[]}`, "policy"},
		"repeated in other case": {`{"format":"qb.policy/v1","rules":[],"Rules":[]}`, "policy"},
		"repeated resource":      {rule(`{"shop.orders":{"columns":["id"]},"shop.orders":{"columns":["*"]}}`), "policy"},
		"no rule ID":             {rulesDoc(`{"roles":["r"],"resources":{"shop.orders":{"columns":["id"]}}}`), "rules[0].id"},
		"no roles":               {rulesDoc(`{"id":"a","resources":{"shop.orders":{"columns":["id"]}}}`), "rules[0].roles"},
		"star among roles":       {rulesDoc(`{"id":"a","roles":["r","*"],"resources":{"shop.orders":{"columns":["id"]}}}`), "rules[0].roles"},
		"no applications":        {rulesDoc(`{"id":"a","roles":["*"],"applications":[],"resources":{"shop.orders":{"columns":["id"]}}}`), "rules[0].applications"},
		"duplicate rule": {rulesDoc(`{"id":"a","roles":["*"],"resources":{"shop.orders":{"columns":["id"]}}},
			{"id":"a","roles":["*"],"resources":{"shop.orders":{"columns":["id"]}}}`), "rules[1].id"},
		"no resources":         {rule(`{}`), "rules[0].resources"},
		"bad resource":         {rule(`{"orders":{"columns":["id"]}}`), "rules[0].resources.orders"},
		"no columns":           {rule(`{"shop.orders":{}}`), "rules[0].resources.shop.orders.columns"},
		"star among columns":   {rule(`{"shop.orders":{"columns":["*","id"],"except":["id"]}}`), "rules[0].resources.shop.orders.except"},
		"except without star":  {rule(`{"shop.orders":{"columns":["id"],"except":["id"]}}`), "rules[0].resources.shop.orders.except"},
		"empty except":         {rule(`{"shop.orders":{"columns":["*"],"except":[]}}`), "rules[0].resources.shop.orders.except"},
		"rows on everything":   {rule(`{"*":{"columns":["*"],"rows":{"op":"eq","field":{"column":"id"},"value":1}}}`), "rules[0].resources.*.rows"},
		"rows: SQL":            {rows(`{"sql":"1=1"}`), "rules[0].resources.shop.orders.rows/sql"},
		"rows: string":         {rows(`"id = 1"`), "rules[0].resources.shop.orders.rows"},
		"rows: exists":         {rows(`{"op":"exists","path":[{"relationship":"x"}]}`), "rules[0].resources.shop.orders.rows"},
		"rows: related column": {rows(`{"op":"eq","field":{"via":[{"relationship":"x"}],"column":"id"},"value":1}`), "rules[0].resources.shop.orders.rows"},
		"rows: relative time":  {rows(`{"op":"gt","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":-1}}}`), "rules[0].resources.shop.orders.rows"},
		"rows: nested in not":  {rows(`{"op":"not","arg":{"op":"exists","path":[{"relationship":"x"}]}}`), "rules[0].resources.shop.orders.rows"},
		"rows: roles":          {rows(`{"op":"eq","field":{"column":"id"},"value":{"principal":"roles"}}`), "rules[0].resources.shop.orders.rows"},
		"rows: extra key":      {rows(`{"op":"eq","field":{"column":"id"},"value":{"principal":"subject","or":1}}`), "rules[0].resources.shop.orders.rows"},
		"rows: too many":       {rows(`{"op":"and","args":[` + many + `{"op":"or","args":[` + many + `{"op":"is_null","field":{"column":"id"}}]}]}`), "rules[0].resources.shop.orders.rows"},
		"limit too high":       {`{"format":"qb.policy/v1","rules":[],"limits":{"max_rows":1001}}`, "limits.max_rows"},
		"negative limit":       {`{"format":"qb.policy/v1","rules":[],"limits":{"max_conditions":-1}}`, "limits.max_conditions"},
		"empty require_filter": {`{"format":"qb.policy/v1","rules":[],"limits":{"require_filter":{"shop.orders":[]}}}`, "limits.require_filter.shop.orders"},
		"multi-line text":      {`{"format":"qb.policy/v1","rules":[],"description":"a\nb"}`, "description"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Decode([]byte(tc.doc))
			var ve *schema.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("got %v", err)
			}
			if !slices.ContainsFunc(ve.Problems, func(p schema.Problem) bool { return p.Path == tc.path }) {
				t.Fatalf("no problem at %q: %+v", tc.path, ve.Problems)
			}
		})
	}
}

func TestDecodeIsStable(t *testing.T) {
	d := mustDecode(t, rulesDoc(`{"id":"a","roles":["b","a","b"],"resources":{"shop.orders":{"columns":["status","id"],
		"rows":{"op":"in","field":{"column":"total_amount"},"values":[1.50,1e2,"<&>"]}}}}`))
	if !slices.Equal(d.Rules[0].Roles, []string{"a", "b"}) || !slices.Equal(d.Rules[0].Resources["shop.orders"].Columns, []string{"id", "status"}) {
		t.Fatalf("not normalized: %+v", d.Rules[0])
	}
	b, _ := json.Marshal(d)
	again, err := Decode(b)
	if err != nil || again.Hash() != d.Hash() {
		t.Fatalf("changed by storing: %v", err)
	}
	if _, err := decodeStored(b, d.Hash()); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeStored([]byte(strings.Replace(string(b), `"status"`, `"tier"`, 1)), d.Hash()); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("altered policy: %v", err)
	}
	if _, err := decodeStored([]byte(`{}`), d.Hash()); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("damaged policy: %v", err)
	}
}

func TestDefaultDeny(t *testing.T) {
	analyst := `{"id":"analyst","roles":["analyst"],"resources":{"shop.orders":{"columns":["id","status"]}}}`
	for name, tc := range map[string]struct {
		doc string
		p   auth.Principal
	}{
		"no rules":          {rulesDoc(""), user("analyst")},
		"no role":           {rulesDoc(analyst), user()},
		"other role":        {rulesDoc(analyst), user("analysts", "admin", "*")},
		"other application": {rulesDoc(strings.Replace(analyst, `"resources"`, `"applications":["billing_app"],"resources"`, 1)), user("analyst")},
		"unknown resource":  {rulesDoc(strings.Replace(analyst, "shop.orders", "shop.order", 1)), user("analyst")},
		"unknown columns":   {rulesDoc(strings.Replace(analyst, `"id","status"`, `"nope"`, 1)), user("analyst")},
	} {
		t.Run(name, func(t *testing.T) {
			e := access(t, tc.doc, tc.p, schema.Overrides{})
			expect(t, "columns", e.columns())
			_, issues := e.ask(query("shop.orders", sel("id")))
			expect(t, "issues", issues, "unknown_resource@/resource")
		})
	}
	e := access(t, rulesDoc(analyst), user("viewer", "analyst"), schema.Overrides{})
	expect(t, "columns", e.columns(), "orders.id", "orders.status")
	filters, issues := e.ask(query("shop.orders", sel("id", "status")))
	expect(t, "filters", filters)
	expect(t, "issues", issues)
	_, issues = e.ask(query("shop.orders", sel("total_amount")))
	_, invented := e.ask(query("shop.orders", sel("invented")))
	expect(t, "forbidden column", issues, "unknown_column@/select/0/field/column")
	expect(t, "is reported like an invented one", issues, invented...)
}

func TestWildcardsAndExcept(t *testing.T) {
	e := access(t, rulesDoc(`{"id":"all","roles":["*"],"resources":{"*":{"columns":["*"],"except":["email","full_name"]}}},
		{"id":"o","roles":["support"],"applications":["host_app"],"resources":{"shop.customers":{"columns":["email"]}}}`), user("support"), schema.Overrides{})
	cols := e.columns()
	if !slices.Contains(cols, "customers.email") || slices.Contains(cols, "customers.full_name") || !slices.Contains(cols, "tenants.region") {
		t.Fatalf("columns %q", cols)
	}
	// Overrides still hide things from everyone.
	e = access(t, rulesDoc(`{"id":"all","roles":["*"],"resources":{"*":{"columns":["*"]}}}`), user(),
		schema.Overrides{Resources: map[string]schema.ResourceOverride{"shop.refunds": {Hidden: true}}})
	if slices.ContainsFunc(e.columns(), func(c string) bool { return strings.HasPrefix(c, "refunds.") }) {
		t.Fatal("a policy made a hidden table visible")
	}
	// "Everything except X" must not become "everything" when X is renamed.
	e = access(t, rulesDoc(`{"id":"all","roles":["*"],"resources":{"shop.customers":{"columns":["*"],"except":["e_mail"]}}}`), user(), schema.Overrides{})
	expect(t, "columns", e.columns())
}

// TestGrantsAreNotMixed is the central safety property of rules: a query
// only gets rows from grants that each allow everything it uses.
func TestGrantsAreNotMixed(t *testing.T) {
	doc := rulesDoc(`
		{"id":"status-of-all","roles":["*"],"resources":{"shop.orders":{"columns":["id","status","placed_at"]}}},
		{"id":"own-totals","roles":["*"],"resources":{"shop.orders":{"columns":["id","total_amount","customer_id"],"rows":{"op":"eq","field":{"column":"customer_id"},"value":{"principal":"subject"}}}}},
		{"id":"shipped-totals","roles":["finance"],"resources":{"shop.orders":{"columns":["id","total_amount"],"rows":{"op":"eq","field":{"column":"status"},"value":"shipped"}}}}`)
	const own = `{"op":"eq","field":{"column":"customer_id"},"value":1001}`
	const shipped = `{"op":"eq","field":{"column":"status"},"value":"shipped"}`
	e := access(t, doc, user(), schema.Overrides{})
	filters, issues := e.ask(query("shop.orders", sel("id", "status")))
	expect(t, "every row", append(filters, issues...))
	filters, issues = e.ask(query("shop.orders", sel("id", "total_amount")))
	expect(t, "own rows", append(filters, issues...), "shop.orders="+own)
	// The forbidden combination can hide anywhere in the query.
	for _, q := range []string{
		sel("status", "total_amount"),
		sel("id") + `,"where":{"op":"and","args":[{"op":"eq","field":{"column":"status"},"value":"paid"},{"op":"gt","field":{"column":"total_amount"},"value":"5.00"}]}`,
		sel("status") + `,"order_by":[{"field":{"column":"total_amount"}}]`,
		`"group_by":[{"field":{"column":"status"}}],"aggregates":[{"fn":"sum","field":{"column":"total_amount"},"as":"x"}]`,
		`"group_by":[{"field":{"column":"status"}}],"aggregates":[{"fn":"count","as":"n"}],"where":{"op":"not","arg":{"op":"gt","field":{"column":"total_amount"},"value":"5.00"}}`,
	} {
		_, issues := e.ask(query("shop.orders", q))
		if len(issues) != 1 || !strings.HasPrefix(issues[0], CodeDenied+"@") {
			t.Errorf("%s: %q", q, issues)
		}
	}
	// Two grants that both allow the query add their rows up.
	filters, _ = access(t, doc, user("finance"), schema.Overrides{}).ask(query("shop.orders", sel("total_amount")))
	expect(t, "either", filters, `shop.orders={"op":"or","args":[`+own+`,`+shipped+`]}`)
}

func TestRelatedResources(t *testing.T) {
	const toCustomer = `{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey","direction":"forward"}`
	const toOrders = `{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey","direction":"reverse"}`
	const toRefunds = `{"relationship":"shop.refunds.refunds_tenant_id_order_id_fkey","direction":"reverse"}`
	const us = `{"op":"eq","field":{"column":"country"},"value":"US"}`
	doc := rulesDoc(`{"id":"a","roles":["*"],"resources":{
		"shop.orders":{"columns":["id","status","customer_id"]},
		"shop.customers":{"columns":["id","full_name"],"rows":` + us + `},
		"shop.refunds":{"columns":["id","order_id"],"rows":{"op":"gt","field":{"column":"amount"},"value":"5.00"}}}},
		{"id":"b","roles":["*"],"resources":{"shop.customers":{"columns":["tier"]}}}`)
	e := access(t, doc, user(), schema.Overrides{})
	const refunds = `shop.refunds={"op":"gt","field":{"column":"amount"},"value":"5.00"}`
	name := `{"field":{"via":[` + toCustomer + `],"column":"full_name"}}`
	for _, tc := range []struct {
		name, q string
		want    []string
	}{
		{"field", query("shop.orders", `"select":[`+name+`]`), []string{"shop.customers=" + us}},
		{"condition", query("shop.orders", sel("id")+`,"where":{"op":"is_null","field":{"via":[`+toCustomer+`],"column":"full_name"}}`), []string{"shop.customers=" + us}},
		{"order", query("shop.orders", sel("id")+`,"order_by":[{"field":{"via":[`+toCustomer+`],"column":"full_name"}}]`), []string{"shop.customers=" + us}},
		{"aggregate", query("shop.orders", `"aggregates":[{"fn":"count_distinct","field":{"via":[`+toCustomer+`],"column":"full_name"},"as":"n"}]`), []string{"shop.customers=" + us}},
		{"exists", query("shop.orders", sel("id")+`,"where":{"op":"exists","path":[`+toRefunds+`]}`), []string{refunds}},
		{"not exists", query("shop.orders", sel("id")+`,"where":{"op":"not","arg":{"op":"exists","path":[`+toRefunds+`]}}`), []string{refunds}},
		{"exists over two", query("shop.customers", sel("id")+`,"where":{"op":"exists","path":[`+toOrders+`,`+toRefunds+`]}`), []string{"shop.customers=" + us, refunds}},
		{"exists with a related field", query("shop.customers", sel("id")+`,"where":{"op":"exists","path":[`+toOrders+`],"where":{"op":"eq","field":{"via":[`+toCustomer+`],"column":"full_name"},"value":"x"}}`), []string{"shop.customers=" + us}},
	} {
		filters, issues := e.ask(tc.q)
		expect(t, tc.name, append(filters, issues...), tc.want...)
	}
	// customers.tier is only granted without the key the join needs.
	_, issues := e.ask(query("shop.orders", `"select":[{"field":{"via":[`+toCustomer+`],"column":"tier"}}]`))
	expect(t, "join key and column from different grants", issues, "policy_denied@/select/0/field/via/0")
	// Without the key column there is no relationship at all.
	e = access(t, strings.Replace(doc, `"id","status","customer_id"`, `"id","status"`, 1), user(), schema.Overrides{})
	_, issues = e.ask(query("shop.orders", `"select":[`+name+`]`))
	if len(issues) == 0 || !strings.HasPrefix(issues[0], "unknown_relationship@") {
		t.Errorf("unauthorized join: %q", issues)
	}
}

func TestFieldsBehindRowConditionsAreNullable(t *testing.T) {
	const toCustomer = `{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}`
	q := query("shop.orders", `"select":[{"field":{"column":"id"}},{"field":{"via":[`+toCustomer+`],"column":"id"},"as":"c"}]`)
	for _, restricted := range []bool{false, true} {
		rows := ""
		if restricted {
			rows = `,"rows":{"op":"eq","field":{"column":"country"},"value":"US"}`
		}
		e := access(t, rulesDoc(`{"id":"a","roles":["*"],"resources":{"shop.orders":{"columns":["*"]},"shop.customers":{"columns":["*"]`+rows+`}}}`), user(), schema.Overrides{})
		parsed, res := ir.Check([]byte(q), e.cat)
		if !res.Valid {
			t.Fatal(res.Issues)
		}
		if _, issues := e.a.Authorize(parsed); issues != nil {
			t.Fatal(issues)
		}
		if parsed.Select[0].Field.Resolved().Type.Nullable || parsed.Select[1].Field.Resolved().Type.Nullable != restricted {
			t.Errorf("restricted %v: nullable %v, %v", restricted, parsed.Select[0].Field.Resolved().Type.Nullable, parsed.Select[1].Field.Resolved().Type.Nullable)
		}
	}
}

func TestRowConditionValues(t *testing.T) {
	own := func(resource, column string) string {
		return rulesDoc(`{"id":"a","roles":["*"],"resources":{"` + resource + `":{"columns":["id"],"rows":{"op":"in","field":{"column":"` + column + `"},"values":["0",{"principal":"subject"}]}}}}`)
	}
	number := strings.Replace(own("shop.orders", "customer_id"), `"0"`, `0`, 1)
	p := user()
	for _, tc := range []struct {
		subject, doc, resource, want string
	}{
		{"1001", number, "shop.orders", `"values":[0,1001]`},
		{"x' OR '1'='1", own("shop.customers", "email"), "shop.customers", `"values":["0","x' OR '1'='1"]`},
		// A subject the column cannot hold grants nothing, not everything.
		{"user-7", number, "shop.orders", ""},
		{"01001", number, "shop.orders", ""},
		{"1e3", number, "shop.orders", ""},
		{"9999999999999999999", number, "shop.orders", ""},
		{"1001", own("shop.orders", "gone"), "shop.orders", ""},
	} {
		p.Subject = tc.subject
		e := access(t, tc.doc, p, schema.Overrides{})
		filters, issues := e.ask(query(tc.resource, sel("id")))
		if tc.want == "" {
			expect(t, tc.subject, issues, "unknown_resource@/resource")
			continue
		}
		if len(filters) != 1 || !strings.Contains(filters[0], tc.want) || issues != nil {
			t.Errorf("%s: %q %q", tc.subject, filters, issues)
		}
	}
	// The condition may use columns that are hidden or not granted.
	e := access(t, number, user(), schema.Overrides{Resources: map[string]schema.ResourceOverride{"shop.orders": {Columns: map[string]schema.ColumnOverride{"customer_id": {Hidden: true}}}}})
	filters, _ := e.ask(query("shop.orders", sel("id")))
	expect(t, "columns", e.columns(), "orders.id")
	if len(filters) != 1 {
		t.Errorf("filter lost: %q", filters)
	}
}

func TestLimits(t *testing.T) {
	const toCustomer = `{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}`
	const toRefunds = `{"relationship":"shop.refunds.refunds_tenant_id_order_id_fkey","direction":"reverse"}`
	limits := func(l string) env {
		return access(t, `{"format":"qb.policy/v1","limits":{`+l+`},"rules":[{"id":"a","roles":["*"],"resources":{"*":{"columns":["*"],"except":["currency"]}}}]}`, user(), schema.Overrides{})
	}
	cond := func(s string) string { return query("shop.orders", sel("id")+`,"where":`+s) }
	const recent = `{"op":"gte","field":{"column":"placed_at"},"value":"2026-01-01T00:00:00Z"}`
	const paid = `{"op":"eq","field":{"column":"status"},"value":"paid"}`
	const byID = `,"order_by":[{"field":{"column":"id"}}]`
	twoSteps := `{"version":"qb.ir/v1","resource":"shop.orders","limit":10,"select":[{"field":{"via":[` + toCustomer + `],"column":"id"},"as":"a"},{"field":{"via":[` + toCustomer + `],"column":"tier"},"as":"b"}],"where":{"op":"exists","path":[` + toRefunds + `]}}`
	for _, tc := range []struct{ name, limits, q, want string }{
		{"rows at the limit", `"max_rows":10`, query("shop.orders", sel("id")), ""},
		{"rows", `"max_rows":9`, query("shop.orders", sel("id")), CodeLimit + "@/limit"},
		{"offset at the limit", `"max_offset":5`, query("shop.orders", sel("id")+byID+`,"offset":5`), ""},
		{"offset", `"max_offset":5`, query("shop.orders", sel("id")+byID+`,"offset":6`), CodeLimit + "@/offset"},
		{"shared joins count once", `"max_resources":3`, twoSteps, ""},
		{"resources", `"max_resources":2`, twoSteps, CodeLimit + "@"},
		{"conditions at the limit", `"max_conditions":2`, cond(`{"op":"or","args":[` + paid + `,` + recent + `]}`), ""},
		{"conditions", `"max_conditions":1`, cond(`{"op":"not","arg":{"op":"or","args":[` + paid + `,` + recent + `]}}`), CodeLimit + "@/where"},
		{"conditions on groups", `"max_conditions":1`, query("shop.orders", `"group_by":[{"field":{"column":"status"}}],"aggregates":[{"fn":"count","as":"n"}],"where":`+paid+
			`,"having":{"op":"gt","ref":"n","value":1}`), CodeLimit + "@/where"},
		{"filter present", `"require_filter":{"shop.orders":["placed_at","id"]}`, cond(`{"op":"and","args":[` + paid + `,` + recent + `]}`), ""},
		{"filter in every branch", `"require_filter":{"shop.orders":["placed_at","id"]}`, cond(`{"op":"or","args":[{"op":"eq","field":{"column":"id"},"value":1},` + recent + `]}`), ""},
		{"filter missing", `"require_filter":{"shop.orders":["placed_at"]}`, query("shop.orders", sel("id")), CodeFilterRequired + "@/where"},
		{"filter in one branch only", `"require_filter":{"shop.orders":["placed_at"]}`, cond(`{"op":"or","args":[` + paid + `,` + recent + `]}`), CodeFilterRequired + "@/where"},
		{"filter negated", `"require_filter":{"shop.orders":["placed_at"]}`, cond(`{"op":"not","arg":` + recent + `}`), CodeFilterRequired + "@/where"},
		{"filter that excludes nothing", `"require_filter":{"shop.orders":["placed_at"]}`, cond(`{"op":"is_not_null","field":{"column":"placed_at"}}`), CodeFilterRequired + "@/where"},
		{"filter of another resource", `"require_filter":{"shop.orders":["id"]}`, cond(`{"op":"eq","field":{"via":[` + toCustomer + `],"column":"id"},"value":1}`), CodeFilterRequired + "@/where"},
		{"other resources need no filter", `"require_filter":{"shop.orders":["placed_at"]}`, query("shop.customers", sel("id")), ""},
	} {
		_, issues := limits(tc.limits).ask(tc.q)
		if got := strings.Join(issues, ","); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	// The message must not name a column the caller cannot see.
	e := limits(`"require_filter":{"shop.orders":["currency","placed_at"]}`)
	q, _ := ir.Check([]byte(query("shop.orders", sel("id"))), e.cat)
	_, issues := e.a.Authorize(q)
	if len(issues) != 1 || strings.Contains(issues[0].Message, "currency") || !strings.Contains(issues[0].Message, "placed_at") {
		t.Errorf("message %+v", issues)
	}
}

// TestAuthorizeDoesNotTrustValidation: a query validated against the
// unrestricted schema by mistake is still refused.
func TestAuthorizeDoesNotTrustValidation(t *testing.T) {
	e := access(t, rulesDoc(`{"id":"a","roles":["*"],"resources":{"shop.orders":{"columns":["id"]}}}`), user(), schema.Overrides{})
	full := schema.Merge(shop(t), schema.Overrides{}, 1, 0)
	e.cat = ir.NewCatalog(&full)
	for _, q := range []string{
		query("shop.orders", sel("total_amount")),
		query("shop.customers", sel("id")),
		query("shop.customers", `"aggregates":[{"fn":"count","as":"n"}]`),
		query("shop.orders", sel("id")+`,"where":{"op":"exists","path":[{"relationship":"shop.refunds.refunds_tenant_id_order_id_fkey","direction":"reverse"}]}`),
	} {
		filters, issues := e.ask(q)
		if len(issues) == 0 || filters != nil || !strings.HasPrefix(issues[0], CodeDenied) {
			t.Errorf("%s: %q %q", q, filters, issues)
		}
	}
	unvalidated, _ := ir.Parse([]byte(query("shop.orders", sel("id"))))
	if _, issues := e.a.Authorize(unvalidated); len(issues) == 0 {
		t.Error("accepted a query that was never validated")
	}
}

func TestCheckReportsWhatDoesNotFit(t *testing.T) {
	raw := schema.Merge(shop(t), schema.Overrides{}, 1, 0)
	d := mustDecode(t, `{"format":"qb.policy/v1","limits":{"require_filter":{"shop.gone":["id"],"shop.orders":["when"]}},"rules":[{"id":"a","roles":["*"],"resources":{
		"shop.nope":{"columns":["id"]},
		"shop.orders":{"columns":["id","totl"],"rows":{"op":"eq","field":{"column":"status"},"value":"shiped"}},
		"shop.customers":{"columns":["*"],"except":["phone"]},
		"shop.refunds":{"columns":["id"],"rows":{"op":"eq","field":{"column":"order_id"},"value":{"principal":"subject"}}},
		"shop.products":{"columns":["id"],"rows":{"op":"eq","field":{"column":"active"},"value":{"principal":"subject"}}}}}]}`)
	var got []string
	for _, p := range Check(d, &raw, nil) {
		got = append(got, p.Path)
	}
	expect(t, "problems", got, "allow_unscoped", "rules[0].resources.shop.customers.except", "rules[0].resources.shop.nope",
		"rules[0].resources.shop.orders.columns", "rules[0].resources.shop.orders.rows/value", "rules[0].resources.shop.products.rows/value",
		"limits.require_filter.shop.gone", "limits.require_filter.shop.orders")
	good := mustDecode(t, rulesDoc(`{"id":"a","roles":["*"],"resources":{"*":{"columns":["*"]}}}`))
	if p := Check(good, &raw, &tenantColumn); p == nil || len(p) != 0 {
		t.Errorf("problems %+v", p)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte(rulesDoc(`{"id":"a","roles":["*"],"resources":{"shop.orders":{"columns":["id"],"rows":{"op":"eq","field":{"column":"customer_id"},"value":{"principal":"subject"}}}}}`)))
	f.Add([]byte(`{"format":"qb.policy/v1","rules":[],"limits":{"require_filter":{"a.b":["c"]}}}`))
	s := shop(f)
	raw := schema.Merge(s, schema.Overrides{}, 1, 0)
	f.Fuzz(func(t *testing.T, doc []byte) {
		d, err := Decode(doc)
		if err != nil {
			return
		}
		b, _ := json.Marshal(d)
		if again, err := Decode(b); err != nil || again.Hash() != d.Hash() {
			t.Fatalf("not stable: %v\n%s", err, b)
		}
		Check(d, &raw, nil)
		Resolve(d, &raw, &raw, &tenantColumn, user("r")).Schema()
	})
}

func BenchmarkResolve(b *testing.B) {
	s := shop(b)
	raw := schema.Merge(s, schema.Overrides{}, 1, 0)
	var rules []string
	for i := range 50 {
		rules = append(rules, fmt.Sprintf(`{"id":"r%d","roles":["*"],"resources":{"shop.orders":{"columns":["id"],"rows":{"op":"eq","field":{"column":"customer_id"},"value":%d}}}}`, i, i))
	}
	d := mustDecode(b, rulesDoc(strings.Join(rules, ",")))
	for b.Loop() {
		Resolve(d, &raw, &raw, &tenantColumn, user())
	}
}

// TestDocumentedExample keeps docs/policy/README.md true.
func TestDocumentedExample(t *testing.T) {
	doc, err := os.ReadFile("../../docs/policy/README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(doc), "```json\n")
	example, _, _ := strings.Cut(rest, "```")
	snap := shop(t)
	raw := schema.Merge(snap, schema.Overrides{}, 1, 0)
	if issues := Check(mustDecode(t, example), &raw, &tenantColumn); len(issues) != 0 {
		t.Fatalf("%+v", issues)
	}
	const since = `,"where":{"op":"gte","field":{"column":"placed_at"},"value":"2026-01-05T00:00:00Z"}`
	for _, tc := range []struct{ role, field, issue, rows string }{
		{"analyst", `{"column":"id"}`, "", ""},
		{"analyst", `{"column":"total_amount"}`, "unknown_column", ""},
		{"analyst", `{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"email"}`, "unknown_column", ""},
		{"support", `{"column":"id"}`, "", "pending"},
		{"other", `{"column":"id"}`, "unknown_resource", ""},
	} {
		rows, issues := access(t, example, user(tc.role), schema.Overrides{}).ask(query("shop.orders", `"select":[{"field":`+tc.field+`}]`+since))
		if !strings.HasPrefix(strings.Join(issues, ","), tc.issue) || (tc.issue == "") != (len(issues) == 0) ||
			!strings.Contains(strings.Join(rows, ","), tc.rows) || (tc.rows == "") != (len(rows) == 0) {
			t.Errorf("%+v: %q %q", tc, rows, issues)
		}
	}
}
