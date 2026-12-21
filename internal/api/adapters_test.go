package api_test

import (
	"os"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
)

func TestListAdapters(t *testing.T) {
	h := newHarness(t, harnessOpts{noStore: true}) // static: needs no store
	c := call{method: "GET", path: "/v1/adapters", key: h.keys.full, tenant: alpha}
	h.validRequest(c)
	res := h.do(c)
	if res.status != 200 {
		t.Fatalf("%d %s", res.status, res.body)
	}
	got := map[string]map[string]any{}
	for _, it := range res.json(t)["items"].([]any) {
		m := it.(map[string]any)
		got[m["kind"].(string)] = m
	}
	if got["postgresql"]["schema_discovery"] != true || got["mongodb"]["schema_discovery"] != false ||
		got["efl"]["capabilities"].(map[string]any)["aggregates"] != false || got["mongodb"]["placeholder"] != "$$p{n}" {
		t.Fatalf("%s", res.body)
	}
}

// TestDatasourcesOfOtherKinds runs the whole flow for a kind the gateway
// cannot introspect: register, upload a schema, validate.
func TestDatasourcesOfOtherKinds(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	do := func(method, path string, body any) result {
		return h.do(call{method: method, path: path, key: h.keys.full, tenant: alpha, body: body})
	}
	create := func(body map[string]any) result { return do("POST", "/v1/datasources", body) }

	res := create(map[string]any{"name": "shop-x", "kind": "oracle"})
	if res.status != 400 || !strings.Contains(string(res.body), "must be one of: ") {
		t.Errorf("unknown kind: %d %s", res.status, res.body)
	}
	const ref = "env:QB_DSN_ALPHA_OUTFITTERS__SHOP"
	res = create(map[string]any{"name": "shop-x", "kind": "mongodb", "introspection_credential_ref": ref})
	if res.status != 400 || !strings.Contains(string(res.body), "upload a schema snapshot") {
		t.Errorf("introspection reference for mongodb: %d %s", res.status, res.body)
	}

	snap, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]string{"mongodb": `{"$eq":["$tenant_id","$$p1"]}`, "efl": "WHERE tenant_id = :1"} {
		res := create(map[string]any{"name": "shop-" + kind, "kind": kind, "tenant_column": "tenant_id"})
		if res.status != 201 || res.json(t)["kind"] != kind {
			t.Fatalf("%s: %d %s", kind, res.status, res.body)
		}
		id := res.json(t)["id"].(string)
		path := "/v1/datasources/" + id

		if res := do("PATCH", path, map[string]any{"introspection_credential_ref": ref}); res.status != 400 {
			t.Errorf("%s: set reference: %d %s", kind, res.status, res.body)
		}
		if res := do("PATCH", path, map[string]any{"introspection_credential_ref": nil}); res.status != 200 {
			t.Errorf("%s: clear reference: %d %s", kind, res.status, res.body)
		}
		res = do("POST", path+"/schema/discover", map[string]any{"schemas": []string{"shop"}})
		if res.status != 409 || res.errorCode(t) != string(apierror.CodeIntrospectionNotConfigured) || len(h.disc.calls) != 0 {
			t.Errorf("%s: discover: %d %s, calls %v", kind, res.status, res.body, h.disc.calls)
		}
		if res := do("POST", path+"/schema/snapshots", string(snap)); res.status != 201 {
			t.Fatalf("%s: upload: %d %s", kind, res.status, res.body)
		}

		validate := func(doc map[string]any) map[string]any {
			res := do("POST", "/v1/queries/validate", map[string]any{"datasource_id": id, "ir": doc})
			if res.status != 200 {
				t.Fatalf("%s: validate: %d %s", kind, res.status, res.body)
			}
			return res.json(t)
		}
		m := validate(map[string]any{"version": "qb.ir/v1", "resource": "shop.orders", "limit": 5,
			"select": []any{map[string]any{"field": map[string]any{"column": "id"}}}})
		q, _ := m["query"].(map[string]any)
		if m["valid"] != true || !strings.Contains(q["text"].(string), want) || q["parameters"].([]any)[0].(map[string]any)["value"] != alpha {
			t.Errorf("%s: %v", kind, m)
		}
		if kind == "efl" {
			m := validate(map[string]any{"version": "qb.ir/v1", "resource": "shop.orders", "limit": 5,
				"aggregates": []any{map[string]any{"fn": "count", "as": "n"}}})
			is, _ := m["issues"].([]any)
			if m["valid"] != false || m["query"] != nil || len(is) != 1 || is[0].(map[string]any)["code"] != "unsupported_by_adapter" {
				t.Errorf("aggregate on efl: %v", m)
			}
		}
	}
	// PATCH on another tenant's datasource still looks like it does not exist.
	res = create(map[string]any{"name": "shop-y", "kind": "efl"})
	id := res.json(t)["id"].(string)
	res = h.do(call{method: "PATCH", path: "/v1/datasources/" + id, key: h.keys.full, tenant: beta, body: map[string]any{"tenant_column": "x"}})
	if res.status != 404 {
		t.Errorf("cross-tenant patch: %d %s", res.status, res.body)
	}
}
