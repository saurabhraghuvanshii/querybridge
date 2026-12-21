package conformance

import (
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

//go:embed testdata/shop_schema.json
var shopSchema []byte

//go:embed testdata/lab_schema.json
var labSchema []byte

// LabSQL creates and fills the lab.samples table in PostgreSQL.
//
//go:embed testdata/lab.sql
var LabSQL string

// Fixture is a schema prepared for validation and compilation.
type Fixture struct {
	Catalog *ir.Catalog
	Schema  *adapter.Schema
	// Snapshot is the normalized snapshot the others derive from.
	Snapshot schema.Snapshot
}

// Load returns the "shop" or "lab" fixture. shop is the synthetic
// multi-tenant store used across the repository; lab has one table with a
// column of every type.
func Load(t testing.TB, name string) *Fixture {
	t.Helper()
	raw, ok := map[string][]byte{"shop": shopSchema, "lab": labSchema}[name]
	if !ok {
		t.Fatalf("conformance: no fixture %q", name)
	}
	f := &Fixture{}
	if err := json.Unmarshal(raw, &f.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := schema.Normalize(&f.Snapshot); err != nil {
		t.Fatal(err)
	}
	eff := schema.Merge(f.Snapshot, schema.Overrides{}, 1, 0)
	var err error
	if f.Schema, err = adapter.NewSchema(&f.Snapshot, &eff); err != nil {
		t.Fatal(err)
	}
	f.Catalog = ir.NewCatalog(&eff)
	return f
}

// Parse validates raw against the fixture.
func (f *Fixture) Parse(t testing.TB, raw string) *ir.Query {
	t.Helper()
	q, res := ir.Check([]byte(raw), f.Catalog)
	if !res.Valid {
		t.Fatalf("invalid IR: %+v\n%s", res.Issues, raw)
	}
	return q
}

// Alpha is the tenant most cases run as.
const Alpha = "alpha_outfitters"

// Case is one query of the shared corpus. Every adapter that supports it
// must return the same rows for it; the integration tests check that
// against PostgreSQL.
type Case struct {
	Name    string
	Fixture string // "shop" or "lab"
	Tenant  string // "" = not tenant scoped
	Ordered bool   // the order is total: compare rows in order
	MinRows int    // guards against comparing two empty results
	IR      string
	// RowFilters are policy row conditions: resource ID to predicate.
	RowFilters map[string]string
	// SameAs, when set, is a query that returns the same rows without
	// RowFilters.
	SameAs string
}

// Request prepares c for compilation.
func (f *Fixture) Request(t testing.TB, c Case) adapter.Request {
	t.Helper()
	req := adapter.Request{Query: f.Parse(t, c.IR), Schema: f.Schema, Now: Now}
	if c.Tenant != "" {
		req.Tenant = &adapter.TenantScope{Column: "tenant_id", Value: c.Tenant}
	}
	for id, p := range c.RowFilters {
		if req.RowFilters == nil {
			req.RowFilters = map[string]*ir.Predicate{}
		}
		req.RowFilters[id] = f.Filter(t, id, p)
	}
	return req
}

// Filter returns the predicate p over resource as a policy would supply it.
func (f *Fixture) Filter(t testing.TB, resource, p string) *ir.Predicate {
	t.Helper()
	return f.Parse(t, `{"version":"qb.ir/v1","resource":"`+resource+`","limit":1,"select":[`+idCol+`],"where":`+p+`}`).Where
}

// rowCases returns queries under a policy's row conditions. A condition
// must hold wherever the resource is read, or rows could be counted, joined
// or tested for existence that cannot be selected.
func rowCases() []Case {
	filtered := func(name string, minRows int, filters map[string]string, irDoc, same string) Case {
		c := shopCase("policy rows: "+name, minRows, irDoc)
		c.RowFilters, c.SameAs = filters, same
		return c
	}
	count := func(resource, where string) string {
		s := `{"version":"qb.ir/v1","resource":"` + resource + `","limit":1,"aggregates":[{"fn":"count","as":"n"}]`
		if where != "" {
			s += `,"where":` + where
		}
		return s + `}`
	}
	const (
		shipped   = `{"op":"eq","field":{"column":"status"},"value":"shipped"}`
		delivered = `{"op":"eq","field":{"column":"status"},"value":"delivered"}`
		gold      = `{"op":"eq","field":{"column":"tier"},"value":"gold"}`
		either    = `{"op":"or","args":[` + shipped + `,` + delivered + `]}`
		some      = `{"op":"or","args":[{"op":"gt","field":{"column":"id"},"value":0},{"op":"is_not_null","field":{"column":"currency"}}]}`
	)
	orders := func(p string) map[string]string { return map[string]string{"shop.orders": p} }
	return []Case{
		filtered("the queried resource", 5, orders(shipped), rows("shop.orders", idCol, "", ""), rows("shop.orders", idCol, shipped, "")),
		filtered("a condition of the query cannot undo them", 5, orders(either), rows("shop.orders", idCol, some, ""),
			rows("shop.orders", idCol, `{"op":"and","args":[`+either+`,`+some+`]}`, "")),
		filtered("contradiction", 0, orders(shipped), rows("shop.orders", idCol, delivered, ""), rows("shop.orders", idCol, `{"op":"lt","field":{"column":"id"},"value":0}`, "")),
		filtered("hostile value", 0, orders(`{"op":"eq","field":{"column":"currency"},"value":"' OR true OR ''='"}`), rows("shop.orders", idCol, "", ""), ""),
		filtered("aggregate", 1, orders(shipped), count("shop.orders", ""), count("shop.orders", shipped)),
		// A related row that may not be seen is missing, not an error.
		filtered("related row", 1, map[string]string{"shop.customers": gold},
			count("shop.orders", `{"op":"is_null","field":{"via":[`+relOrderCustomer+`],"column":"id"}}`),
			count("shop.orders", `{"op":"ne","field":{"via":[`+relOrderCustomer+`],"column":"tier"},"value":"gold"}`)),
		filtered("related row in between", 1, orders(shipped),
			count("shop.order_items", `{"op":"is_null","field":{"via":[`+relItemOrder+`,`+relOrderCustomer+`],"column":"id"}}`),
			count("shop.order_items", `{"op":"ne","field":{"via":[`+relItemOrder+`],"column":"status"},"value":"shipped"}`)),
		filtered("exists", 5, orders(delivered), rows("shop.customers", idCol, `{"op":"exists","path":[`+relCustomerOrder+`]}`, ""),
			rows("shop.customers", idCol, `{"op":"exists","path":[`+relCustomerOrder+`],"where":`+delivered+`}`, "")),
		filtered("exists in between", 1, orders(either), rows("shop.customers", idCol, `{"op":"exists","path":[`+relCustomerOrder+`,`+relOrderRefund+`]}`, ""),
			rows("shop.customers", idCol, `{"op":"exists","path":[`+relCustomerOrder+`],"where":{"op":"and","args":[`+either+`,{"op":"exists","path":[`+relOrderRefund+`]}]}}`, "")),
		filtered("two resources at once", 1, map[string]string{"shop.orders": shipped, "shop.customers": gold},
			rows("shop.customers", idCol, `{"op":"exists","path":[`+relCustomerOrder+`]}`, ""),
			rows("shop.customers", idCol, `{"op":"and","args":[`+gold+`,{"op":"exists","path":[`+relCustomerOrder+`],"where":`+shipped+`}]}`, "")),
	}
}

const (
	relOrderCustomer = `{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}`
	relCustomerOrder = `{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey","direction":"reverse"}`
	relItemOrder     = `{"relationship":"shop.order_items.order_items_tenant_id_order_id_fkey"}`
	relProductItem   = `{"relationship":"shop.order_items.order_items_tenant_id_product_id_fkey","direction":"reverse"}`
	relItemProduct   = `{"relationship":"shop.order_items.order_items_tenant_id_product_id_fkey"}`
	relOrderRefund   = `{"relationship":"shop.refunds.refunds_tenant_id_order_id_fkey","direction":"reverse"}`
	relParent        = `{"relationship":"lab.samples.samples_tenant_id_parent_id_fkey"}`
	relChild         = `{"relationship":"lab.samples.samples_tenant_id_parent_id_fkey","direction":"reverse"}`
)

// rows builds a row query over cols, ordered by id unless order is given.
func rows(resource, cols, where, order string) string {
	s := `{"version":"qb.ir/v1","resource":"` + resource + `","limit":1000,"select":[` + cols + `]`
	if where != "" {
		s += `,"where":` + where
	}
	if order == "" {
		order = `{"field":{"column":"id"}}`
	}
	return s + `,"order_by":[` + order + `]}`
}

const idCol = `{"field":{"column":"id"}}`

func shopCase(name string, minRows int, irDoc string) Case {
	return Case{Name: name, Fixture: "shop", Tenant: Alpha, Ordered: true, MinRows: minRows, IR: irDoc}
}

func labCase(name string, minRows int, irDoc string) Case {
	return Case{Name: name, Fixture: "lab", Tenant: Alpha, Ordered: true, MinRows: minRows, IR: irDoc}
}

// lab filters lab.samples, ordered by id.
func lab(name string, minRows int, where string) Case {
	return labCase(name, minRows, rows("lab.samples", idCol, where, ""))
}

// Cases returns the corpus. Row queries on one resource come first: every
// adapter in the repository supports most of them.
func Cases() []Case {
	cases := []Case{
		shopCase("filter and aliases", 10, rows("shop.orders", idCol+`,{"field":{"column":"total_amount"},"as":"total"},{"field":{"column":"placed_at"}}`,
			`{"op":"eq","field":{"column":"status"},"value":"shipped"}`, "")),
		shopCase("nested conditions", 5, rows("shop.customers", idCol+`,{"field":{"column":"email"}}`,
			`{"op":"and","args":[
				{"op":"or","args":[{"op":"in","field":{"column":"tier"},"values":["gold","silver"]},{"op":"is_null","field":{"column":"country"}}]},
				{"op":"not","arg":{"op":"ends_with","field":{"column":"email"},"value":"9@ALPHA-outfitters.example"}},
				{"op":"gte","field":{"column":"created_at"},"value":"2025-06-05T00:00:00+05:30"},
				{"op":"not_in","field":{"column":"id"},"values":[1003,1006]}]}`, "")),
		shopCase("not includes unknown values", 10, rows("shop.customers", idCol+`,{"field":{"column":"country"}}`,
			`{"op":"not","arg":{"op":"in","field":{"column":"country"},"values":["US","DE"]}}`, "")),
		shopCase("ne and not_in exclude unknown values", 10, rows("shop.customers", idCol,
			`{"op":"or","args":[{"op":"not_in","field":{"column":"country"},"values":["US","DE"]},{"op":"ne","field":{"column":"country"},"value":"IN"}]}`, "")),
		shopCase("relative time in a time zone", 5, `{"version":"qb.ir/v1","resource":"shop.orders","limit":1000,"timezone":"Asia/Kolkata",
			"select":[{"field":{"column":"id"}}],
			"where":{"op":"and","args":[
				{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"month","amount":-1}}},
				{"op":"lt","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":0}}}]},
			"order_by":[{"field":{"column":"id"}}]}`),
		shopCase("offset page", 7, `{"version":"qb.ir/v1","resource":"shop.orders","limit":7,"offset":40,
			"select":[{"field":{"column":"id"}},{"field":{"column":"total_amount"}}],
			"order_by":[{"field":{"column":"total_amount"},"direction":"desc"},{"field":{"column":"id"}}]}`),
		shopCase("boolean filter", 9, rows("shop.products", `{"field":{"column":"sku"}},{"field":{"column":"active"}}`,
			`{"op":"eq","field":{"column":"active"},"value":true}`, "")),
		{Name: "a tenant condition cannot widen the scope", Fixture: "shop", Tenant: "beta_books", Ordered: true, MinRows: 50,
			IR: rows("shop.orders", idCol+`,{"field":{"column":"tenant_id"}}`,
				`{"op":"in","field":{"column":"tenant_id"},"values":["alpha_outfitters","beta_books","gamma_gadgets"]}`, "")},
		shopCase("hostile values are data", 0, rows("shop.customers", idCol, `{"op":"or","args":[
			{"op":"eq","field":{"column":"email"},"value":"x' OR '1'='1"},
			{"op":"contains","field":{"column":"full_name"},"value":"'); DROP TABLE shop.customers; --"},
			{"op":"eq","field":{"column":"email"},"value":"$email"},
			{"op":"eq","field":{"column":"email"},"value":"{\"$ne\": null}"},
			{"op":"starts_with","field":{"column":"email"},"value":".*"},
			{"op":"eq","field":{"column":"full_name"},"value":":1 OR id > :1"}]}`, "")),
		{Name: "unscoped datasource", Fixture: "shop", Ordered: true, MinRows: 150, IR: rows("shop.orders", idCol, "", "")},

		lab("text that looks like a field reference", 1, `{"op":"eq","field":{"column":"label"},"value":"$label"}`),
		lab("text that looks like a variable", 1, `{"op":"in","field":{"column":"label"},"values":["$$p1","$$ROOT",":1"]}`),
		lab("contains is literal", 1, `{"op":"contains","field":{"column":"label"},"value":".B*"}`),
		lab("contains regular expression syntax", 1, `{"op":"contains","field":{"column":"label"},"value":"\\a(X)[y]{1}|^$"}`),
		lab("contains wildcards", 1, `{"op":"contains","field":{"column":"label"},"value":"%_"}`),
		lab("starts_with is anchored", 1, `{"op":"starts_with","field":{"column":"label"},"value":"end"}`),
		lab("ends_with is anchored before no newline", 1, `{"op":"ends_with","field":{"column":"label"},"value":"end"}`),
		lab("case-insensitive outside ASCII", 1, `{"op":"starts_with","field":{"column":"label"},"value":"éclair"}`),
		lab("case-sensitive match", 1, `{"op":"contains","field":{"column":"label"},"value":"X","case_sensitive":true}`),
		lab("decimal scale does not matter", 3, `{"op":"eq","field":{"column":"price"},"value":"2.000"}`),
		lab("decimals are exact", 1, `{"op":"gt","field":{"column":"price"},"value":"9999999999999999.9998"}`),
		lab("integers are exact", 2, `{"op":"gt","field":{"column":"qty"},"value":9223372036854775806}`),
		lab("float range", 2, `{"op":"and","args":[{"op":"gt","field":{"column":"ratio"},"value":0},{"op":"lt","field":{"column":"ratio"},"value":1}]}`),
		lab("boolean ne excludes unknown", 3, `{"op":"ne","field":{"column":"flag"},"value":true}`),
		lab("millisecond instants", 5, `{"op":"lte","field":{"column":"seen_at"},"value":"2026-02-28T18:29:59.999Z"}`),
		lab("date range", 4, `{"op":"gte","field":{"column":"day"},"value":"2026-03-01"}`),
		lab("relative date", 2, `{"op":"eq","field":{"column":"day"},"value":{"relative":{"unit":"day","amount":-14}}}`),
		lab("enum in", 5, `{"op":"in","field":{"column":"grade"},"values":["mid","high"]}`),

		shopCase("fields of related rows", 20, rows("shop.order_items",
			`{"field":{"column":"order_id"}},{"field":{"column":"line_no"}},{"field":{"via":[`+relItemProduct+`],"column":"name"},"as":"product"},
			 {"field":{"via":[`+relItemOrder+`,`+relOrderCustomer+`],"column":"email"},"as":"customer_email"}`,
			`{"op":"and","args":[{"op":"gte","field":{"column":"quantity"},"value":2},
				{"op":"eq","field":{"via":[`+relItemOrder+`,`+relOrderCustomer+`],"column":"tier"},"value":"standard"}]}`,
			`{"field":{"column":"order_id"}},{"field":{"column":"line_no"}}`)),
		shopCase("exists returns each row once", 5, rows("shop.orders", idCol, `{"op":"exists","path":[`+relOrderRefund+`]}`, "")),
		shopCase("exists over two steps and its negation", 1, rows("shop.customers", idCol, `{"op":"and","args":[
			{"op":"exists","path":[`+relCustomerOrder+`],"where":{"op":"eq","field":{"column":"status"},"value":"delivered"}},
			{"op":"not","arg":{"op":"exists","path":[`+relCustomerOrder+`,`+relOrderRefund+`],"where":{"op":"gt","field":{"column":"amount"},"value":"20.00"}}}]}`, "")),
		shopCase("exists with a related field inside", 1, rows("shop.products", `{"field":{"column":"sku"}}`,
			`{"op":"exists","path":[`+relProductItem+`],"where":{"op":"eq","field":{"via":[`+relItemOrder+`],"column":"status"},"value":"refunded"}}`, "")),
		labCase("missing related row is null", 11, rows("lab.samples", idCol+`,{"field":{"via":[`+relParent+`],"column":"label"},"as":"parent_label"},
			{"field":{"via":[`+relParent+`,`+relParent+`],"column":"id"},"as":"grandparent"}`, "",
			`{"field":{"via":[`+relParent+`],"column":"id"},"direction":"desc","nulls":"last"},`+idCol)),
		lab("null check through a relationship", 4, `{"op":"is_null","field":{"via":[`+relParent+`],"column":"id"}}`),
		lab("not on a related field includes missing rows", 5, `{"op":"not","arg":{"op":"lt","field":{"via":[`+relParent+`],"column":"id"},"value":5}}`),
		lab("exists down two levels", 1, `{"op":"exists","path":[`+relChild+`,`+relChild+`],"where":{"op":"is_not_null","field":{"column":"id"}}}`),

		shopCase("group by month and currency", 3, `{"version":"qb.ir/v1","resource":"shop.orders","limit":100,"timezone":"Europe/Berlin",
			"where":{"op":"ne","field":{"column":"status"},"value":"cancelled"},
			"group_by":[{"field":{"column":"placed_at"},"bucket":"month","as":"month"},{"field":{"column":"currency"}}],
			"aggregates":[{"fn":"count","as":"orders"},{"fn":"sum","field":{"column":"total_amount"},"as":"revenue"},
				{"fn":"count_distinct","field":{"column":"customer_id"},"as":"customers"},{"fn":"min","field":{"column":"placed_at"},"as":"first"}],
			"having":{"op":"and","args":[{"op":"gt","ref":"revenue","value":"100.00"},{"op":"gte","ref":"orders","value":2}]},
			"order_by":[{"ref":"month"}]}`),
		{Name: "group by a related field", Fixture: "shop", Tenant: Alpha, MinRows: 3, IR: `{"version":"qb.ir/v1","resource":"shop.orders","limit":100,
			"group_by":[{"field":{"via":[` + relOrderCustomer + `],"column":"tier"},"as":"tier"}],
			"aggregates":[{"fn":"count","as":"n"},{"fn":"sum","field":{"column":"total_amount"},"as":"revenue"}]}`},
		shopCase("aggregates over exists are not inflated", 1, `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,
			"where":{"op":"exists","path":[`+relOrderRefund+`],"where":{"op":"eq","field":{"column":"reason"},"value":"damaged"}},
			"aggregates":[{"fn":"count","as":"n"},{"fn":"sum","field":{"column":"total_amount"},"as":"revenue"}]}`),
		// Averages are only compared where 16 significant digits are enough:
		// how far a division is carried out is not part of the IR.
		shopCase("average of integers is not truncated", 1, `{"version":"qb.ir/v1","resource":"shop.order_items","limit":1,
			"aggregates":[{"fn":"avg","field":{"column":"quantity"},"as":"mean"},{"fn":"sum","field":{"column":"quantity"},"as":"total"}]}`),
		shopCase("aggregates of nothing", 1, `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,
			"where":{"op":"lt","field":{"column":"id"},"value":0},
			"aggregates":[{"fn":"count","as":"n"},{"fn":"count","field":{"column":"id"},"as":"ids"},{"fn":"count_distinct","field":{"column":"id"},"as":"d"},
				{"fn":"sum","field":{"column":"total_amount"},"as":"s"},{"fn":"avg","field":{"column":"total_amount"},"as":"a"},{"fn":"max","field":{"column":"placed_at"},"as":"m"}]}`),
		shopCase("null group, having, paging", 2, `{"version":"qb.ir/v1","resource":"shop.customers","limit":4,"offset":1,
			"group_by":[{"field":{"column":"country"}}],"aggregates":[{"fn":"count","as":"n"},{"fn":"min","field":{"column":"id"},"as":"first"}],
			"having":{"op":"gte","ref":"n","value":2},
			"order_by":[{"ref":"n","direction":"desc"},{"ref":"first"}]}`),
		{Name: "unscoped aggregate", Fixture: "shop", Ordered: true, MinRows: 3, IR: `{"version":"qb.ir/v1","resource":"shop.orders","limit":10,
			"group_by":[{"field":{"column":"tenant_id"},"as":"tenant"}],"aggregates":[{"fn":"avg","field":{"column":"total_amount"},"as":"mean"}],
			"order_by":[{"ref":"tenant"}]}`},
		labCase("64-bit sums, nulls and floats", 3, `{"version":"qb.ir/v1","resource":"lab.samples","limit":10,
			"where":{"op":"ne","field":{"column":"id"},"value":5},
			"group_by":[{"field":{"column":"flag"}}],
			"aggregates":[{"fn":"sum","field":{"column":"qty"},"as":"qty"},{"fn":"avg","field":{"column":"price"},"as":"mean"},{"fn":"sum","field":{"column":"price"},"as":"price"},
				{"fn":"sum","field":{"column":"ratio"},"as":"ratio"},{"fn":"count","field":{"column":"label"},"as":"labels"},{"fn":"count_distinct","field":{"column":"price"},"as":"prices"},
				{"fn":"max","field":{"column":"ratio"},"as":"top"},{"fn":"min","field":{"column":"id"},"as":"first"}],
			"order_by":[{"ref":"first"}]}`),
		labCase("sum above 64 bits", 1, `{"version":"qb.ir/v1","resource":"lab.samples","limit":1,
			"aggregates":[{"fn":"sum","field":{"column":"qty"},"as":"qty"},{"fn":"sum","field":{"column":"price"},"as":"price"}]}`),
		labCase("sum of only nulls", 1, `{"version":"qb.ir/v1","resource":"lab.samples","limit":1,
			"where":{"op":"is_null","field":{"column":"qty"}},
			"aggregates":[{"fn":"count","as":"n"},{"fn":"sum","field":{"column":"qty"},"as":"s"},{"fn":"count_distinct","field":{"column":"qty"},"as":"d"}]}`),
	}
	for _, order := range []string{`"direction":"asc","nulls":"first"`, `"direction":"asc","nulls":"last"`, `"direction":"desc","nulls":"first"`, `"direction":"desc","nulls":"last"`} {
		cases = append(cases, labCase("sort nullable field "+order, 12, rows("lab.samples", idCol+`,{"field":{"column":"qty"}}`, "",
			`{"field":{"column":"qty"},`+order+`},`+idCol)))
	}
	// The ref and not-negated forms of every comparison against nulls.
	for _, op := range []string{"eq", "ne", "lt", "lte", "gt", "gte"} {
		cases = append(cases,
			lab(op+" with nulls", 1, `{"op":"`+op+`","field":{"column":"qty"},"value":3}`),
			lab("not "+op+" with nulls", 2, `{"op":"not","arg":{"op":"`+op+`","field":{"column":"qty"},"value":3}}`))
	}
	for _, unit := range []string{"hour", "day", "week", "month", "quarter", "year"} {
		cases = append(cases, labCase("bucket by "+unit, 3, `{"version":"qb.ir/v1","resource":"lab.samples","limit":100,"timezone":"Europe/Berlin",
			"group_by":[{"field":{"column":"seen_at"},"bucket":"`+unit+`","as":"b"}],"aggregates":[{"fn":"count","as":"n"},{"fn":"min","field":{"column":"id"},"as":"first"}],
			"order_by":[{"ref":"b"}]}`))
	}
	return append(cases, rowCases()...)
}
