package adapter_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// stub is an adapter with a configurable result.
type stub struct {
	m   adapter.Manifest
	out *adapter.Output
	err error
}

func (s stub) Manifest() adapter.Manifest { return s.m }
func (s stub) Compile(context.Context, adapter.Request) (*adapter.Output, error) {
	return s.out, s.err
}

func manifest() adapter.Manifest {
	return adapter.Manifest{Kind: "stub", Version: "0.1.0", Interface: adapter.InterfaceVersion, IRVersion: ir.Version,
		Dialect: "stub", Placeholder: "${n}", Capabilities: adapter.Capabilities{TenantScope: true, Rows: true,
			Types: []adapter.TypeSupport{{Category: schema.CategoryInteger}}}}
}

func TestManifestValidation(t *testing.T) {
	if _, err := adapter.NewRegistry(stub{m: manifest()}); err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range map[string]func(*adapter.Manifest){
		"kind must match":      func(m *adapter.Manifest) { m.Kind = "Stub SQL" },
		"MAJOR.MINOR.PATCH":    func(m *adapter.Manifest) { m.Version = "1" },
		"this gateway needs":   func(m *adapter.Manifest) { m.Interface = "qb.adapter/v2" },
		"this gateway uses":    func(m *adapter.Manifest) { m.IRVersion = "qb.ir/v2" },
		"dialect is required":  func(m *adapter.Manifest) { m.Dialect = "" },
		"placeholder must":     func(m *adapter.Manifest) { m.Placeholder = "?" },
		"neither rows nor":     func(m *adapter.Manifest) { m.Capabilities.Rows = false },
		"relationship steps":   func(m *adapter.Manifest) { m.Capabilities.FieldHops = 4 },
		"exists and":           func(m *adapter.Manifest) { m.Capabilities.ExistsHops = 1 },
		"not a logic operator": func(m *adapter.Manifest) { m.Capabilities.Logic = []ir.Op{ir.OpEq} },
		"supports no types":    func(m *adapter.Manifest) { m.Capabilities.Types = nil },
		"listed twice": func(m *adapter.Manifest) {
			m.Capabilities.Types = append(m.Capabilities.Types, m.Capabilities.Types[0])
		},
		"claims more":           func(m *adapter.Manifest) { m.Capabilities.Types[0].Operators = []ir.Op{ir.OpContains} },
		"type integer claims":   func(m *adapter.Manifest) { m.Capabilities.Types[0].RelativeTime = true },
		"claims more than qb.i": func(m *adapter.Manifest) { m.Capabilities.Types[0].Buckets = []ir.Unit{ir.UnitDay} },
	} {
		m := manifest()
		breakIt(&m)
		if _, err := adapter.NewRegistry(stub{m: m}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("want error containing %q, got %v", name, err)
		}
	}
	if _, err := adapter.NewRegistry(stub{m: manifest()}, stub{m: manifest()}); err == nil {
		t.Error("the same kind was registered twice")
	}
}

// TestManifestsHaveNoNulls: the API contract promises arrays, whatever an
// adapter leaves out.
func TestManifestsHaveNoNulls(t *testing.T) {
	reg, err := adapter.NewRegistry(stub{m: manifest()})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(reg.Manifests())
	if err != nil || strings.Contains(string(raw), ":null") || !strings.Contains(string(raw), `"operators":[]`) {
		t.Errorf("%v %s", err, raw)
	}
}

// TestRegistryChecksOutput: an adapter that breaks its contract produces an
// error and no query, whatever it returned.
func TestRegistryChecksOutput(t *testing.T) {
	f := conformance.Load(t, "shop")
	req := adapter.Request{Query: f.Parse(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}]}`),
		Schema: f.Schema, Now: conformance.Now, Tenant: &adapter.TenantScope{Column: "tenant_id", Value: "alpha"}}
	tenant := adapter.Param{Position: 1, Type: "text", Value: "alpha"}
	for _, tc := range []struct {
		name string
		out  *adapter.Output
		err  error
		want string // "" = accepted
	}{
		{"correct", &adapter.Output{Text: "x $1", Params: []adapter.Param{tenant}}, nil, ""},
		{"nil output", nil, nil, "no query"},
		{"empty text", &adapter.Output{Text: " "}, nil, "no query"},
		{"tenant ignored", &adapter.Output{Text: "x"}, nil, "does not bind the tenant"},
		{"other value bound", &adapter.Output{Text: "x $1", Params: []adapter.Param{{Position: 1, Value: "beta"}}}, nil, "does not bind the tenant"},
		{"tenant bound but unused", &adapter.Output{Text: "x", Params: []adapter.Param{tenant}}, nil, "not used"},
		{"only $10 used", &adapter.Output{Text: "x $10", Params: []adapter.Param{tenant}}, nil, "not used"},
		{"wrong position", &adapter.Output{Text: "x $2", Params: []adapter.Param{{Position: 2, Value: "alpha"}}}, nil, "position"},
		{"internal error", nil, &adapter.Error{Code: adapter.CodeSchemaMismatch, Message: "m"}, "schema_mismatch"},
	} {
		reg, err := adapter.NewRegistry(stub{m: manifest(), out: tc.out, err: tc.err})
		if err != nil {
			t.Fatal(err)
		}
		got, issues, err := reg.Compile(context.Background(), "stub", req)
		if tc.want == "" {
			if err != nil || got == nil || got.Dialect != "stub" || len(got.Columns) != 1 || got.Columns[0].Name != "id" {
				t.Errorf("%s: %+v, %v", tc.name, got, err)
			}
			continue
		}
		if got != nil || issues != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %+v, %+v, %v", tc.name, got, issues, err)
		}
	}

	// Problems the caller can act on become issues.
	for _, code := range []string{adapter.CodeTenantScope, adapter.CodeUnsafeJoin, adapter.CodeUnsupported} {
		reg, _ := adapter.NewRegistry(stub{m: manifest(), err: &adapter.Error{Path: "/p", Code: code, Message: "m"}})
		got, issues, err := reg.Compile(context.Background(), "stub", req)
		if got != nil || err != nil || len(issues) != 1 || issues[0] != (ir.Issue{Path: "/p", Code: code, Message: "m"}) {
			t.Errorf("%s: %+v, %+v, %v", code, got, issues, err)
		}
	}

	// Refused by the registry itself, whatever the adapter would return.
	m := manifest()
	m.Capabilities.TenantScope = false
	reg, err := adapter.NewRegistry(stub{m: m, out: &adapter.Output{Text: "x $1", Params: []adapter.Param{tenant}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, issues, err := reg.Compile(context.Background(), "stub", req); got != nil || err != nil || len(issues) != 1 || issues[0].Code != adapter.CodeTenantScope {
		t.Errorf("no tenant scope: %+v, %+v, %v", got, issues, err)
	}

	var none *adapter.Registry
	if _, _, err := none.Compile(context.Background(), "stub", req); !errors.Is(err, adapter.ErrUnknownKind) {
		t.Errorf("nil registry: %v", err)
	}
}

// TestNegotiateReportsEveryProblem: all unsupported constructs are listed at
// once, each with the pointer to it.
func TestNegotiateReportsEveryProblem(t *testing.T) {
	reg, err := builtin.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := conformance.Load(t, "lab")
	const parent = `{"relationship":"lab.samples.samples_tenant_id_parent_id_fkey"}`
	paths := func(kind, raw string) string {
		var out []string
		for _, is := range adapter.Negotiate(reg.Get(kind).Manifest(), f.Parse(t, raw)) {
			if is.Code != adapter.CodeUnsupported || !strings.HasPrefix(is.Message, kind+" datasources do not support ") {
				t.Errorf("%+v", is)
			}
			if is.Path == "" {
				is.Path = "<whole query>"
			}
			out = append(out, is.Path)
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct{ kind, ir, want string }{
		{"efl", `{"version":"qb.ir/v1","resource":"lab.samples","limit":1,
			"select":[{"field":{"column":"id"}},{"field":{"via":[` + parent + `],"column":"label"}},{"field":{"column":"doc"}}],
			"where":{"op":"or","args":[{"op":"contains","field":{"column":"label"},"value":"x","case_sensitive":true},
				{"op":"exists","path":[` + parent + `]},{"op":"is_null","field":{"column":"tags"}}]},
			"order_by":[{"field":{"column":"grade"}}]}`,
			"/select/1/field/via /select/2/field /where/args/0/case_sensitive /where/args/1/op /where/args/2/field /order_by/0"},
		{"efl", `{"version":"qb.ir/v1","resource":"lab.samples","limit":1,"aggregates":[{"fn":"count","as":"n"}]}`, "<whole query>"},
		{"mongodb", `{"version":"qb.ir/v1","resource":"lab.samples","limit":5,
			"where":{"op":"not","arg":{"op":"gt","field":{"column":"day"},"value":{"relative":{"unit":"day","amount":0}}}},
			"group_by":[{"field":{"column":"day"},"bucket":"month"},{"field":{"column":"uid"}}],
			"aggregates":[{"fn":"max","field":{"column":"grade"},"as":"g"},{"fn":"sum","field":{"column":"span"},"as":"s"}],
			"having":{"op":"eq","ref":"g","value":"low"},"order_by":[{"ref":"g"}]}`,
			"/where/arg/field /group_by/0/field /group_by/1/field /aggregates/0/fn /aggregates/1/field /order_by/0"},
		{"postgresql", `{"version":"qb.ir/v1","resource":"lab.samples","limit":1,"select":[{"field":{"column":"tags"}},{"field":{"column":"raw"}}]}`, ""},
	} {
		if got := paths(tc.kind, tc.ir); got != tc.want {
			t.Errorf("%s\ngot:  %s\nwant: %s", tc.kind, got, tc.want)
		}
	}
}

func TestFollow(t *testing.T) {
	s := conformance.Load(t, "shop").Schema
	const rel = "shop.orders.orders_tenant_id_customer_id_fkey"
	h, err := s.Follow("shop.orders", ir.Step{Relationship: rel, Direction: ir.Forward}, "/p")
	if err != nil || h.Target != "shop.customers" || !h.ForeignKey || !h.Unique {
		t.Errorf("forward: %+v, %v", h, err)
	}
	h, err = s.Follow("shop.customers", ir.Step{Relationship: rel, Direction: ir.Reverse}, "/p")
	if err != nil || h.Target != "shop.orders" || h.ForeignKey || h.Unique || h.Here[1] != "id" || h.There[1] != "customer_id" {
		t.Errorf("reverse: %+v, %v", h, err)
	}
	for _, st := range []ir.Step{{Relationship: rel, Direction: ir.Reverse}, {Relationship: "nope", Direction: ir.Forward}} {
		var ae *adapter.Error
		if _, err := s.Follow("shop.orders", st, "/p"); !errors.As(err, &ae) || ae.Code != adapter.CodeSchemaMismatch || ae.Path != "/p" {
			t.Errorf("%+v: %v", st, err)
		}
	}
}
