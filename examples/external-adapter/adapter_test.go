package searchapi

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter/conformance"
)

func TestCompileText(t *testing.T) {
	f := conformance.Load(t, "shop")
	out, err := Adapter{}.Compile(context.Background(), adapter.Request{
		Query: f.Parse(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":20,
			"select":[{"field":{"column":"id"}},{"field":{"column":"total_amount"},"as":"total"}],
			"where":{"op":"in","field":{"column":"status"},"values":["paid","shipped"]},
			"order_by":[{"field":{"column":"placed_at"},"direction":"desc"}]}`),
		Schema: f.Schema, Now: conformance.Now,
		Tenant: &adapter.TenantScope{Column: "tenant_id", Value: "alpha"},
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"collection":"shop.orders","fields":[{"name":"id","as":"id"},{"name":"total_amount","as":"total"}],` +
		`"filter":{"all":[{"field":"tenant_id","op":"eq","value":{"param":1}},{"field":"status","op":"in","values":[{"param":2},{"param":3}]}]},` +
		`"sort":[{"field":"placed_at","order":"desc","missing":"last"}],"limit":20}`
	if out.Text != want {
		t.Errorf("got  %s\nwant %s", out.Text, want)
	}
	if p := []adapter.Param{{Position: 1, Type: "string", Value: "alpha"}, {Position: 2, Type: "string", Value: "paid"},
		{Position: 3, Type: "string", Value: "shipped"}}; !reflect.DeepEqual(out.Params, p) {
		t.Errorf("params %+v", out.Params)
	}
}

// TestRows runs compiled queries against the stand-in service. The expected
// ids were worked out by hand from docs/ir/README.md, not from the output.
func TestRows(t *testing.T) {
	url := newService(t)
	f := conformance.Load(t, "lab")
	for _, tc := range []struct {
		name, where, tail string
		rowFilter         string
		tenant            string
		want              []float64
	}{
		{name: "only the tenant's rows", want: []float64{1, 2, 3, 4}},
		{name: "other tenant", tenant: "beta", want: []float64{5}},
		{name: "tenant that looks like a filter", tenant: `beta"},{"not":{`, want: []float64{}},
		{name: "or does not escape the tenant", want: []float64{1, 2, 3, 4},
			where: `{"op":"or","args":[{"op":"eq","field":{"column":"tenant_id"},"value":"beta"},{"op":"gte","field":{"column":"id"},"value":1}]}`},
		{name: "ne skips nulls", where: `{"op":"ne","field":{"column":"qty"},"value":5}`, want: []float64{2, 4}},
		{name: "not eq keeps nulls", where: `{"op":"not","arg":{"op":"eq","field":{"column":"qty"},"value":5}}`, want: []float64{2, 3, 4}},
		{name: "is null", where: `{"op":"is_null","field":{"column":"flag"}}`, want: []float64{3}},
		{name: "not in", where: `{"op":"not_in","field":{"column":"grade"},"values":["low","mid"]}`, want: []float64{4}},
		{name: "decimals compare as numbers", where: `{"op":"gt","field":{"column":"price"},"value":"9.8"}`, want: []float64{1, 3}},
		{name: "contains ignores case", where: `{"op":"contains","field":{"column":"label"},"value":"SHOE"}`, want: []float64{1, 2}},
		{name: "value that looks like a placeholder", where: `{"op":"eq","field":{"column":"label"},"value":"{\"param\":1}"}`, want: []float64{3}},
		{name: "date", where: `{"op":"lt","field":{"column":"day"},"value":"2026-03-10"}`, want: []float64{1, 4}},
		{name: "relative time", where: `{"op":"gte","field":{"column":"seen_at"},"value":{"relative":{"unit":"day","amount":-1}}}`, want: []float64{1, 2}},
		{name: "boolean and", want: []float64{1},
			where: `{"op":"and","args":[{"op":"eq","field":{"column":"flag"},"value":true},{"op":"lt","field":{"column":"qty"},"value":10}]}`},
		{name: "policy rows", rowFilter: `{"op":"eq","field":{"column":"flag"},"value":true}`, want: []float64{1, 4}},
		{name: "or does not escape the policy", rowFilter: `{"op":"eq","field":{"column":"flag"},"value":true}`, want: []float64{1, 4},
			where: `{"op":"or","args":[{"op":"eq","field":{"column":"id"},"value":2},{"op":"gte","field":{"column":"id"},"value":1}]}`},
		{name: "sort with nulls first and paging", want: []float64{4, 1},
			tail: `,"order_by":[{"field":{"column":"qty"},"direction":"desc","nulls":"first"}],"offset":1,"limit":2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir := `{"version":"qb.ir/v1","resource":"lab.samples","select":[{"field":{"column":"id"},"as":"n"}]`
			if tc.where != "" {
				ir += `,"where":` + tc.where
			}
			if tc.tail == "" {
				tc.tail = `,"order_by":[{"field":{"column":"id"}}],"limit":10`
			}
			if tc.tenant == "" {
				tc.tenant = "alpha"
			}
			req := adapter.Request{Query: f.Parse(t, ir+tc.tail+`}`), Schema: f.Schema, Now: conformance.Now,
				Tenant: &adapter.TenantScope{Column: "tenant_id", Value: tc.tenant}}
			if tc.rowFilter != "" {
				req.RowFilters = map[string]*adapter.Predicate{"lab.samples": f.Filter(t, "lab.samples", tc.rowFilter)}
			}
			out, err := Adapter{}.Compile(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			got := []float64{}
			for _, row := range send(t, url, out) {
				got = append(got, row["n"].(float64))
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v\n%s", got, tc.want, out.Text)
			}
		})
	}
}

// TestRefusals: what the service lacks is an error with a location.
func TestRefusals(t *testing.T) {
	f := conformance.Load(t, "shop")
	for ir, want := range map[string]string{
		`"select":[{"field":{"column":"id"}}],"where":{"op":"starts_with","field":{"column":"currency"},"value":"E"}`: "/where/op",
		`"aggregates":[{"fn":"count","as":"n"}]`: "",
		`"select":[{"field":{"via":[{"relationship":"shop.orders.orders_tenant_id_customer_id_fkey"}],"column":"full_name"}}]`: "/select/0/field/via",
	} {
		_, err := Adapter{}.Compile(context.Background(), adapter.Request{Schema: f.Schema, Now: conformance.Now,
			Query: f.Parse(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,`+ir+`}`)})
		var ae *adapter.Error
		if !errors.As(err, &ae) || ae.Code != adapter.CodeUnsupported || ae.Path != want || !strings.Contains(ae.Message, "searchapi") {
			t.Errorf("%s: got %v", ir, err)
		}
	}
}
