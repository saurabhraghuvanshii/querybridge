package kubernetes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/kubernetes/standin"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	pub "github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter/conformance"
)

func newAdapter(t *testing.T, r map[string]Resource) *Adapter {
	t.Helper()
	a, err := New(r)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestConformance maps the suite's tables: text to labels, the rest to
// fields, and the tenant column to the namespace.
func TestConformance(t *testing.T) {
	resources := map[string]Resource{}
	for _, fixture := range []string{"shop", "lab"} {
		for _, r := range conformance.Load(t, fixture).Snapshot.Resources {
			m := Resource{APIVersion: "example.com/v1", Plural: strings.ReplaceAll(r.Name, "_", ""), Columns: map[string]Column{}}
			for _, c := range r.Columns {
				switch {
				case c.Name == "tenant_id":
					m.Columns[c.Name] = Column{Field: namespaceField}
				case c.Category == pub.CategoryText || c.Category == pub.CategoryEnum:
					m.Columns[c.Name] = Column{Label: c.Name}
				default:
					m.Columns[c.Name] = Column{Field: "spec." + strings.ReplaceAll(c.Name, "_", "")}
				}
			}
			resources[r.ID] = m
		}
	}
	conformance.Run(t, newAdapter(t, resources))
}

func demoSchema(t *testing.T) (*ir.Catalog, *adapter.Schema) {
	t.Helper()
	var s schema.Snapshot
	dec := json.NewDecoder(bytes.NewReader(DemoSnapshot))
	dec.DisallowUnknownFields() // like the gateway
	if err := dec.Decode(&s); err != nil {
		t.Fatal(err)
	}
	if err := schema.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	eff := schema.Merge(s, schema.Overrides{}, 1, 0)
	sch, err := adapter.NewSchema(&s, &eff)
	if err != nil {
		t.Fatal(err)
	}
	for id, r := range DemoResources() { // the snapshot fits the mapping
		res := sch.Resource(id)
		if res == nil || len(res.Columns) != len(r.Columns) {
			t.Fatalf("snapshot and mapping differ for %s", id)
		}
	}
	return ir.NewCatalog(&eff), sch
}

func compile(t *testing.T, a *Adapter, tenant, body string) (*pub.Output, error) {
	t.Helper()
	cat, sch := demoSchema(t)
	q, res := ir.Check([]byte(`{"version":"qb.ir/v1",`+body+`}`), cat)
	if !res.Valid {
		t.Fatalf("%s: %+v", body, res.Issues)
	}
	req := pub.Request{Query: q, Schema: sch, Now: conformance.Now}
	if tenant != "" {
		req.Tenant = &pub.TenantScope{Column: "namespace", Value: tenant}
	}
	return a.Compile(context.Background(), req)
}

func TestText(t *testing.T) {
	out, err := compile(t, newAdapter(t, DemoResources()), "alpha_outfitters", `"resource":"cluster.pods","limit":20,
		"select":[{"field":{"column":"name"}},{"field":{"column":"tier"},"as":"layer"}],
		"where":{"op":"and","args":[{"op":"eq","field":{"column":"phase"},"value":"Failed"},{"op":"not_in","field":{"column":"app"},"values":["web","debug"]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"path":"/api/v1/namespaces/{{1}}/pods","label_selector":"app,app notin ({{3}},{{4}})","field_selector":"status.phase={{2}}",` +
		`"limit":20,"columns":[{"name":"name","field":"metadata.name"},{"name":"layer","label":"tier"}]}`
	if out.Text != want {
		t.Errorf("got  %s\nwant %s", out.Text, want)
	}
	uri, _, err := Bind(out.Text, out.Params)
	if err != nil || uri != "/api/v1/namespaces/alpha-outfitters/pods?fieldSelector=status.phase%3DFailed&labelSelector=app%2Capp+notin+%28web%2Cdebug%29&limit=20" {
		t.Errorf("%s %v", uri, err)
	}
}

// TestRows sends compiled queries to the stand-in. The expected rows were
// worked out by hand from docs/ir/README.md.
func TestRows(t *testing.T) {
	c := standin.New()
	srv := httptest.NewServer(c)
	defer srv.Close()
	a := newAdapter(t, DemoResources())
	eq := func(op, column, value string) string {
		return `{"op":"` + op + `","field":{"column":"` + column + `"},"value":"` + value + `"}`
	}
	for _, tc := range []struct {
		name, tenant, resource, where string
		want                          []string
	}{
		{"the tenant's pods", "alpha_outfitters", "pods", "", []string{"web-1", "web-2", "worker-1", "debug"}},
		{"another tenant", "beta_books", "pods", "", []string{"web-1", "secret-project"}},
		{"no such tenant", "gamma", "pods", "", nil},
		{"asking for another namespace", "alpha_outfitters", "pods", eq("eq", "namespace", "beta-books"), nil},
		{"field", "alpha_outfitters", "pods", eq("eq", "phase", "Running"), []string{"web-1", "debug"}},
		{"field ne", "alpha_outfitters", "pods", eq("ne", "phase", "Running"), []string{"web-2", "worker-1"}},
		{"label ne skips missing labels", "alpha_outfitters", "pods", eq("ne", "tier", "frontend"), []string{"worker-1"}},
		{"empty label is not a missing one", "alpha_outfitters", "pods", eq("eq", "tier", ""), []string{"worker-1"}},
		{"is null", "alpha_outfitters", "pods", `{"op":"is_null","field":{"column":"tier"}}`, []string{"debug"}},
		{"is not null", "alpha_outfitters", "pods", `{"op":"is_not_null","field":{"column":"tier"}}`, []string{"web-1", "web-2", "worker-1"}},
		{"in", "alpha_outfitters", "pods", `{"op":"in","field":{"column":"app"},"values":["worker","debug"]}`, []string{"worker-1", "debug"}},
		{"not in skips missing labels", "alpha_outfitters", "pods", `{"op":"not_in","field":{"column":"tier"},"values":["frontend"]}`, []string{"worker-1"}},
		{"and", "alpha_outfitters", "pods", `{"op":"and","args":[` + eq("eq", "app", "web") + `,` + eq("eq", "node", "node-2") + `]}`, []string{"web-2"}},
		{"a value that looks like a field selector", "alpha_outfitters", "pods", eq("eq", "name", "web-1,metadata.namespace=beta-books"), nil},
		{"a value that looks like a placeholder", "alpha_outfitters", "pods", eq("eq", "name", "{{1}}"), nil},
		{"an API group", "alpha_outfitters", "deployments", "", []string{"web", "worker"}},
		{"without a tenant", "", "pods", eq("eq", "app", "worker"), []string{"worker-1", "secret-project"}},
	} {
		body := `"resource":"cluster.` + tc.resource + `","limit":10,"select":[{"field":{"column":"name"}}]`
		if tc.where != "" {
			body += `,"where":` + tc.where
		}
		out, err := compile(t, a, tc.tenant, body)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		uri, cols, err := Bind(out.Text, out.Params)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		var got []string
		for _, row := range list(t, srv.URL+uri, cols) {
			got = append(got, row[0].(string))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v (%s)", tc.name, got, tc.want, uri)
		}
	}
}

func list(t *testing.T, url string, cols []OutColumn) (rows [][]any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var l struct {
		Message string
		Items   []map[string]any
	}
	if err := json.NewDecoder(resp.Body).Decode(&l); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%s: %d %s %v", url, resp.StatusCode, l.Message, err)
	}
	for _, i := range l.Items {
		rows = append(rows, Row(i, cols))
	}
	return rows
}

func TestRowValues(t *testing.T) {
	srv := httptest.NewServer(standin.New())
	defer srv.Close()
	a := newAdapter(t, DemoResources())
	for body, want := range map[string][]any{
		`"resource":"cluster.pods","limit":1,"select":[{"field":{"column":"name"}},{"field":{"column":"tier"}}],"where":{"op":"eq","field":{"column":"app"},"value":"debug"}`: {"debug", nil},
		`"resource":"cluster.deployments","limit":1,"select":[{"field":{"column":"replicas"}},{"field":{"column":"namespace"}}]`:                                              {2.0, "alpha-outfitters"},
	} {
		out, err := compile(t, a, "alpha_outfitters", body)
		if err != nil {
			t.Fatal(err)
		}
		uri, cols, err := Bind(out.Text, out.Params)
		if err != nil {
			t.Fatal(err)
		}
		if got := list(t, srv.URL+uri, cols); !reflect.DeepEqual(got, [][]any{want}) {
			t.Errorf("%v, want %v", got, want)
		}
	}
}

func TestRefusals(t *testing.T) {
	r := DemoResources()
	delete(r, "cluster.deployments")
	delete(r["cluster.pods"].Columns, "tier")
	r["cluster.pods"].Columns["created_at"] = Column{Field: "metadata.creationTimestamp"}
	r["cluster.pods"].Columns["app"] = Column{Field: "spec.app"}
	a := newAdapter(t, r)
	pods := func(rest string) string {
		return `"resource":"cluster.pods","limit":1,"select":[{"field":{"column":"name"}}]` + rest
	}
	for body, path := range map[string]string{
		`"resource":"cluster.deployments","limit":1,"select":[{"field":{"column":"name"}}]`:   "/resource",
		`"resource":"cluster.pods","limit":1,"select":[{"field":{"column":"tier"}}]`:          "/select/0/field/column",
		pods(`,"where":{"op":"eq","field":{"column":"app"},"value":"x"}`):                     "/where/field/column",
		pods(`,"where":{"op":"in","field":{"column":"phase"},"values":["Failed","Pending"]}`): "/where/op",
		pods(`,"where":{"op":"ne","field":{"column":"node"},"value":"node-1"}`):               "/where/op",
		pods(`,"where":{"op":"eq","field":{"column":"node"},"value":""}`):                     "/where/op",
	} {
		_, err := compile(t, a, "alpha_outfitters", body)
		var ae *pub.Error
		if !errors.As(err, &ae) || ae.Code != pub.CodeUnsupported || ae.Path != path {
			t.Errorf("%s: %v, want %s", body, err, path)
		}
	}
	// A tenant column that is not the namespace scopes nothing.
	r = DemoResources()
	r["cluster.pods"].Columns["namespace"] = Column{Label: "team"}
	_, err := compile(t, newAdapter(t, r), "alpha_outfitters", pods(""))
	var ae *pub.Error
	if !errors.As(err, &ae) || ae.Code != pub.CodeTenantScope {
		t.Errorf("%v", err)
	}
}

func TestNew(t *testing.T) {
	for name, r := range map[string]Resource{
		"secrets":       {APIVersion: "v1", Plural: "secrets"},
		"subresource":   {APIVersion: "v1", Plural: "pods/exec"},
		"version":       {APIVersion: "v1/../..", Plural: "pods"},
		"both":          {APIVersion: "v1", Plural: "pods", Columns: map[string]Column{"x": {Label: "a", Field: "b"}}},
		"neither":       {APIVersion: "v1", Plural: "pods", Columns: map[string]Column{"x": {}}},
		"label":         {APIVersion: "v1", Plural: "pods", Columns: map[string]Column{"x": {Label: "a,b"}}},
		"field":         {APIVersion: "v1", Plural: "pods", Columns: map[string]Column{"x": {Field: "a={{1}}"}}},
		"label in list": {APIVersion: "v1", Plural: "pods", Columns: map[string]Column{"x": {Label: "a", Selectable: true}}},
	} {
		if _, err := New(map[string]Resource{"cluster.x": r}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := New(nil); err == nil {
		t.Error("no resources accepted")
	}
}

func TestBindRefuses(t *testing.T) {
	const list = `{"path":"/api/v1/namespaces/{{1}}/pods","label_selector":"app={{2}}","limit":1}`
	ns := pub.Param{Position: 1, Type: typeNamespace, Value: "alpha"}
	label := func(v any) pub.Param { return pub.Param{Position: 2, Type: typeLabel, Value: v} }
	for name, tc := range map[string]struct {
		text   string
		params []pub.Param
	}{
		"a label value with a separator": {list, []pub.Param{ns, label("web,tier!=x")}},
		"a label value with a bracket":   {list, []pub.Param{ns, label("web)")}},
		"a long label value":             {list, []pub.Param{ns, label(strings.Repeat("x", 64))}},
		"a path in the tenant":           {list, []pub.Param{{Position: 1, Type: typeNamespace, Value: "alpha/../beta"}, label("web")}},
		"a tenant with a dash":           {list, []pub.Param{{Position: 1, Type: typeNamespace, Value: "alpha-b"}, label("web")}},
		"an empty tenant":                {list, []pub.Param{{Position: 1, Type: typeNamespace, Value: ""}, label("web")}},
		"a missing parameter":            {list, []pub.Param{ns}},
		"an unused parameter":            {list, []pub.Param{ns, label("web"), {Position: 3, Type: typeLabel, Value: "x"}}},
		"swapped parameters":             {list, []pub.Param{{Position: 1, Type: typeLabel, Value: "a"}, {Position: 2, Type: typeNamespace, Value: "b"}}},
		"a number":                       {list, []pub.Param{ns, label(1)}},
		"no limit":                       {`{"path":"/api/v1/pods"}`, nil},
		"another path":                   {`{"path":"/metrics","limit":1}`, nil},
		"not JSON":                       {"SELECT 1", nil},
	} {
		if uri, _, err := Bind(tc.text, tc.params); err == nil {
			t.Errorf("%s: %s", name, uri)
		}
	}
}
