// Package conformance tests adapters against the qb.adapter/v1 contract.
//
// An adapter's own test calls Run, which needs no database:
//
//	func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }
//
// Run checks that the adapter compiles everything its manifest declares,
// refuses everything else, never puts a value into query text, always binds
// the tenant and policy row conditions, honours cancellation and is deterministic. It cannot check
// that a query returns the right rows: for that, run Cases against the real
// system, as test/integration does for PostgreSQL, MongoDB and EFL.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Now is the evaluation instant for relative times in the corpus.
var Now = time.Date(2026, 3, 15, 10, 30, 0, 0, time.UTC)

// Values that must never show up in query text.
const (
	markText   = "qbmark7f3a"
	markNumber = "918273645"
	markTenant = "qbtenant5c1e"
)

// Run runs the conformance suite against a.
func Run(t *testing.T, a adapter.Adapter) {
	t.Helper()
	reg, err := adapter.NewRegistry(a)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	s := &suite{a: a, m: a.Manifest(), reg: reg,
		fixtures: map[string]*Fixture{"shop": Load(t, "shop"), "lab": Load(t, "lab")}}
	if !reflect.DeepEqual(s.m, a.Manifest()) {
		t.Error("Manifest returns different values")
	}
	t.Run("corpus", s.corpus)
	t.Run("capabilities", s.capabilities)
	t.Run("tenant", s.tenant)
	t.Run("policy rows", s.policyRows)
	t.Run("requests", s.requests)
	t.Run("concurrency", s.concurrency)
}

type suite struct {
	a        adapter.Adapter
	m        adapter.Manifest
	reg      *adapter.Registry
	fixtures map[string]*Fixture
}

func (s *suite) request(t testing.TB, fixture, raw, tenant string) adapter.Request {
	f := s.fixtures[fixture]
	req := adapter.Request{Query: f.Parse(t, raw), Schema: f.Schema, Now: Now}
	if tenant != "" && s.m.Capabilities.TenantScope {
		req.Tenant = &adapter.TenantScope{Column: "tenant_id", Value: tenant}
	}
	return req
}

// check compiles req and verifies the outcome matches the manifest: a
// complete, repeatable result if the query is supported, and otherwise a
// refusal by both the registry and the adapter itself. It reports whether
// the query is supported.
func (s *suite) check(t testing.TB, req adapter.Request) (*adapter.Compiled, bool) {
	t.Helper()
	before, err := ir.Marshal(req.Query)
	if err != nil {
		t.Fatal(err)
	}
	refused := adapter.NegotiateRequest(s.m, req)
	got, issues, err := s.reg.Compile(context.Background(), s.m.Kind, req)
	if err != nil {
		t.Errorf("Compile failed: %v", err)
		return nil, false
	}
	if after, _ := ir.Marshal(req.Query); string(after) != string(before) {
		t.Error("Compile changed the query")
	}
	if len(refused) > 0 {
		if got != nil || !reflect.DeepEqual(issues, refused) {
			t.Errorf("unsupported query: got %+v, issues %+v, want issues %+v", got, issues, refused)
		}
		out, err := s.a.Compile(context.Background(), req)
		var ae *adapter.Error
		if out != nil || !errors.As(err, &ae) || ae.Code != adapter.CodeUnsupported {
			t.Errorf("the adapter itself accepted an unsupported query (%s): %+v, %v", refused[0].Message, out, err)
		}
		return nil, false
	}
	if len(issues) > 0 {
		t.Errorf("declared as supported but refused: %+v", issues)
		return nil, false
	}
	if again, _, err := s.reg.Compile(context.Background(), s.m.Kind, req); err != nil || !reflect.DeepEqual(got, again) {
		t.Errorf("not deterministic:\n%s\n%v", got.Text, err)
	}
	return got, true
}

func (s *suite) corpus(t *testing.T) {
	supported := 0
	for _, c := range Cases() {
		t.Run(c.Name, func(t *testing.T) {
			if !s.m.Capabilities.TenantScope {
				c.Tenant = ""
			}
			if _, ok := s.check(t, s.fixtures[c.Fixture].Request(t, c)); ok {
				supported++
			}
		})
	}
	t.Logf("%s supports %d of %d corpus queries", s.m.Kind, supported, len(Cases()))
}

// columnOf maps each type to a lab.samples column; literalOf is an IR value
// for it, using a marker where the type can hold one.
var (
	columnOf = map[schema.Category]string{
		schema.CategoryInteger: "qty", schema.CategoryDecimal: "price", schema.CategoryFloat: "ratio", schema.CategoryText: "label",
		schema.CategoryBoolean: "flag", schema.CategoryDate: "day", schema.CategoryTimestamp: "local_at", schema.CategoryTimestampTZ: "seen_at",
		schema.CategoryTime: "tod", schema.CategoryInterval: "span", schema.CategoryUUID: "uid", schema.CategoryJSON: "doc",
		schema.CategoryEnum: "grade", schema.CategoryBinary: "raw",
	}
	literalOf = map[schema.Category]string{
		schema.CategoryInteger: markNumber, schema.CategoryDecimal: `"` + markNumber + `.25"`, schema.CategoryFloat: markNumber + ".5",
		schema.CategoryText: `"` + markText + `"`, schema.CategoryBoolean: "true", schema.CategoryDate: `"2031-07-19"`,
		schema.CategoryTimestamp: `"2031-07-19T04:05:06"`, schema.CategoryTimestampTZ: `"2031-07-19T04:05:06Z"`,
		schema.CategoryTime: `"04:05:06"`, schema.CategoryInterval: `"P31DT4H"`, schema.CategoryUUID: `"9182a3b4-0000-4000-8000-000000000001"`,
		schema.CategoryEnum: `"mid"`,
	}
	marks = []string{markText, markNumber, markTenant, "2031-07-19", "04:05:06", "P31DT4H", "9182a3b4"}
)

// capabilities compiles one query for every operator, aggregate, bucket and
// ordering the IR has for each type, whether the adapter declares it or not.
func (s *suite) capabilities(t *testing.T) {
	supported := 0
	defer func() {
		if supported == 0 {
			t.Error("the adapter compiled nothing")
		}
	}()
	probe := func(name, body string) {
		t.Run(name, func(t *testing.T) {
			raw := `{"version":"qb.ir/v1","resource":"lab.samples","limit":10,` + body + `}`
			got, ok := s.check(t, s.request(t, "lab", raw, markTenant))
			if !ok {
				return
			}
			supported++
			for _, m := range marks {
				if strings.Contains(got.Text, m) {
					t.Errorf("value %q appears in the query text:\n%s", m, got.Text)
				}
			}
		})
	}
	sel := `"select":[{"field":{"column":"id"}}]`
	for _, cat := range schema.AllCategories() {
		col, ok := columnOf[cat]
		if !ok {
			continue // "other" has no column in the fixture
		}
		field := `"field":{"column":"` + col + `"}`
		full := adapter.FullSupport(cat)
		probe(fmt.Sprintf("%s/select", cat), `"select":[{`+field+`}]`)
		for _, op := range full.Operators {
			body := `{"op":"` + string(op) + `",` + field
			switch op {
			case ir.OpIsNull, ir.OpIsNotNull:
			case ir.OpIn, ir.OpNotIn:
				body += `,"values":[` + literalOf[cat] + `]`
			default:
				body += `,"value":` + literalOf[cat]
			}
			probe(fmt.Sprintf("%s/%s", cat, op), sel+`,"where":`+body+`}`)
			switch op {
			case ir.OpContains, ir.OpStartsWith, ir.OpEndsWith:
				probe(fmt.Sprintf("%s/%s case-sensitive", cat, op), sel+`,"where":`+body+`,"case_sensitive":true}`)
			}
		}
		for _, fn := range full.Aggregates {
			probe(fmt.Sprintf("%s/%s", cat, fn), `"aggregates":[{"fn":"`+string(fn)+`",`+field+`,"as":"x"}]`)
		}
		if full.Group {
			probe(fmt.Sprintf("%s/group", cat), `"group_by":[{`+field+`}]`)
		}
		for _, u := range full.Buckets {
			probe(fmt.Sprintf("%s/bucket %s", cat, u), `"group_by":[{`+field+`,"bucket":"`+string(u)+`"}]`)
		}
		if full.Sort {
			for _, nulls := range []string{"first", "last"} {
				probe(fmt.Sprintf("%s/sort nulls %s", cat, nulls), sel+`,"order_by":[{`+field+`,"nulls":"`+nulls+`"}]`)
			}
		}
		if full.RelativeTime {
			probe(fmt.Sprintf("%s/relative", cat), sel+`,"where":{"op":"lt",`+field+`,"value":{"relative":{"unit":"day","amount":-1}}}`)
		}
	}
	probe("array/select", `"select":[{"field":{"column":"tags"}}]`)
	probe("array/is_null", sel+`,"where":{"op":"is_null","field":{"column":"tags"}}`)
	probe("array/count", `"aggregates":[{"fn":"count","field":{"column":"tags"},"as":"x"}]`)
	probe("offset", sel+`,"order_by":[{"field":{"column":"id"}}],"offset":5`)
	probe("having", `"group_by":[{"field":{"column":"flag"}}],"aggregates":[{"fn":"count","as":"n"}],"having":{"op":"gt","ref":"n","value":`+markNumber+`}`)
	for _, op := range []string{"and", "or"} {
		probe(op, sel+`,"where":{"op":"`+op+`","args":[{"op":"eq","field":{"column":"qty"},"value":`+markNumber+`},{"op":"eq","field":{"column":"label"},"value":"`+markText+`"}]}`)
	}
	probe("not", sel+`,"where":{"op":"not","arg":{"op":"eq","field":{"column":"label"},"value":"`+markText+`"}}`)
	for hops := 1; hops <= ir.MaxPathHops; hops++ {
		up := strings.TrimSuffix(strings.Repeat(relParent+",", hops), ",")
		down := strings.TrimSuffix(strings.Repeat(relChild+",", hops), ",")
		probe(fmt.Sprintf("related field/%d", hops), `"select":[{"field":{"via":[`+up+`],"column":"label"}}]`)
		probe(fmt.Sprintf("exists/%d", hops), sel+`,"where":{"op":"exists","path":[`+down+`],"where":{"op":"eq","field":{"column":"label"},"value":"`+markText+`"}}`)
	}
}

// tenant checks that nothing is readable without a tenant column.
func (s *suite) tenant(t *testing.T) {
	c := s.m.Capabilities
	mustRefuse := func(name string, req adapter.Request) {
		t.Run(name, func(t *testing.T) {
			got, issues, err := s.reg.Compile(context.Background(), s.m.Kind, req)
			if got != nil || err != nil || len(issues) == 0 || issues[0].Code != adapter.CodeTenantScope {
				t.Errorf("got %+v, %+v, %v; want %s", got, issues, err, adapter.CodeTenantScope)
			}
			out, err := s.a.Compile(context.Background(), req)
			var ae *adapter.Error
			if out != nil || !errors.As(err, &ae) || ae.Code != adapter.CodeTenantScope {
				t.Errorf("adapter: got %+v, %v; want %s", out, err, adapter.CodeTenantScope)
			}
		})
	}
	scope := &adapter.TenantScope{Column: "tenant_id", Value: Alpha}
	shop := s.fixtures["shop"]
	scoped := func(raw string) adapter.Request {
		return adapter.Request{Query: shop.Parse(t, raw), Schema: shop.Schema, Now: Now, Tenant: scope}
	}
	plain := s.simple(t)
	if !c.TenantScope {
		plain.Tenant = scope
		mustRefuse("adapter without tenant scoping", plain)
		return
	}
	if c.Rows {
		mustRefuse("resource without the tenant column", scoped(`{"version":"qb.ir/v1","resource":"shop.tenants","limit":1,"select":[{"field":{"column":"id"}}]}`))
	}
	const rel = `{"relationship":"shop.customers.customers_tenant_id_fkey"}`
	if c.Rows && c.FieldHops > 0 {
		mustRefuse("related resource without the tenant column", scoped(`{"version":"qb.ir/v1","resource":"shop.customers","limit":1,
			"select":[{"field":{"via":[`+rel+`],"column":"name"}}]}`))
	}
	if c.Rows && c.ExistsHops > 0 {
		mustRefuse("exists over a resource without the tenant column", scoped(`{"version":"qb.ir/v1","resource":"shop.customers","limit":1,
			"select":[{"field":{"column":"id"}}],"where":{"op":"exists","path":[`+rel+`]}}`))
	}
	t.Run("tenant changes only the parameters", func(t *testing.T) {
		var texts []string
		for _, tenant := range []string{"tenant_one", "tenant_two'; --"} {
			req := plain
			req.Tenant = &adapter.TenantScope{Column: "tenant_id", Value: tenant}
			got, _, err := s.reg.Compile(context.Background(), s.m.Kind, req)
			if err != nil || got == nil {
				t.Fatalf("got %v, %v", got, err)
			}
			if !slices.ContainsFunc(got.Params, func(p adapter.Param) bool { return p.Value == tenant }) {
				t.Errorf("tenant not bound: %+v", got.Params)
			}
			texts = append(texts, got.Text)
		}
		if texts[0] != texts[1] {
			t.Errorf("text depends on the tenant:\n%s\n%s", texts[0], texts[1])
		}
	})
}

// policyRows checks that row filters are never dropped: an adapter applies
// them with their values as parameters, or refuses the query.
func (s *suite) policyRows(t *testing.T) {
	filter := func(value string) map[string]*ir.Predicate {
		return map[string]*ir.Predicate{"lab.samples": s.fixtures["lab"].Filter(t, "lab.samples",
			`{"op":"eq","field":{"column":"label"},"value":"`+value+`"}`)}
	}
	plain := s.simple(t)
	base, _, err := s.reg.Compile(context.Background(), s.m.Kind, plain)
	if err != nil || base == nil {
		t.Fatalf("got %v, %v", base, err)
	}
	var texts []string
	for _, value := range []string{markText, markText + "'; --"} {
		req := plain
		req.RowFilters = filter(value)
		got, ok := s.check(t, req)
		if !ok {
			return // refused by both the registry and the adapter
		}
		if !slices.ContainsFunc(got.Params, func(p adapter.Param) bool { return p.Value == value }) || strings.Contains(got.Text, markText) {
			t.Errorf("value of the row filter is not a parameter: %+v\n%s", got.Params, got.Text)
		}
		if got.Text == base.Text {
			t.Errorf("row filter ignored:\n%s", got.Text)
		}
		texts = append(texts, got.Text)
	}
	if texts[0] != texts[1] {
		t.Errorf("text depends on the filter's value:\n%s\n%s", texts[0], texts[1])
	}
	other := plain
	other.RowFilters = map[string]*ir.Predicate{"shop.orders": filter(markText)["lab.samples"]}
	if out, err := s.a.Compile(context.Background(), other); out != nil || err == nil {
		t.Errorf("accepted a filter over another resource's columns: %+v, %v", out, err)
	}
}

// simple returns a query every adapter supports: ids or a count.
func (s *suite) simple(t testing.TB) adapter.Request {
	if s.m.Capabilities.Rows {
		return s.request(t, "lab", `{"version":"qb.ir/v1","resource":"lab.samples","limit":3,"select":[{"field":{"column":"id"}}]}`, Alpha)
	}
	return s.request(t, "lab", `{"version":"qb.ir/v1","resource":"lab.samples","limit":3,"aggregates":[{"fn":"count","as":"n"}]}`, Alpha)
}

// requests checks how the adapter treats requests that must not compile.
func (s *suite) requests(t *testing.T) {
	refuse := func(name string, ctx context.Context, req adapter.Request, want func(error) bool) {
		t.Run(name, func(t *testing.T) {
			if out, err := s.a.Compile(ctx, req); out != nil || !want(err) {
				t.Errorf("got %+v, %v", out, err)
			}
		})
	}
	anyError := func(err error) bool { return err != nil }
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	refuse("canceled context", canceled, s.simple(t), func(err error) bool { return errors.Is(err, context.Canceled) })

	req := s.simple(t)
	req.Now = time.Time{}
	refuse("no clock", context.Background(), req, anyError)
	req = s.simple(t)
	req.Schema = nil
	refuse("no schema", context.Background(), req, anyError)
	req = s.simple(t)
	req.Query = nil
	refuse("no query", context.Background(), req, anyError)
	req = s.simple(t)
	req.Query = &ir.Query{Version: ir.Version, Resource: "lab.samples", Limit: 1, Timezone: "UTC",
		Select: []ir.SelectItem{{Field: ir.FieldRef{Column: "id"}}}}
	refuse("query that was not validated", context.Background(), req, anyError)
	if s.m.Capabilities.TenantScope {
		req = s.simple(t)
		req.Tenant = &adapter.TenantScope{Column: "tenant_id"}
		refuse("empty tenant", context.Background(), req, anyError)
	}
}

func (s *suite) concurrency(t *testing.T) {
	req := s.simple(t)
	want, err := s.a.Compile(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if got, err := s.a.Compile(context.Background(), req); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("concurrent Compile: %+v, %v", got, err)
					return
				}
			}
		})
	}
	wg.Wait()
}
