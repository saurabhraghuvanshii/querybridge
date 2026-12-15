package api_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func col(name, typ, category string, nullable bool) map[string]any {
	return map[string]any{"name": name, "position": 0, "type": typ, "category": category, "array": false,
		"nullable": nullable, "has_default": false, "generated": false, "description": ""}
}

// sampleSnapshot is a small two-table schema document as a client would
// upload it (derived fields omitted). withRefund adds a third table.
func sampleSnapshot(withRefund bool) map[string]any {
	customers := map[string]any{
		"schema": "shop", "name": "customers", "kind": "table", "description": "People who buy.",
		"columns": []any{col("id", "bigint", "integer", false), col("email", "text", "text", false),
			col("country", "character(2)", "text", true)},
		"primary_key": map[string]any{"name": "customers_pkey", "columns": []string{"id"}},
		"unique_keys": []any{map[string]any{"name": "customers_email_key", "columns": []string{"email"}}},
		"checks":      []any{},
		"indexes": []any{map[string]any{"name": "customers_email_key", "columns": []string{"email"},
			"unique": true, "partial": false, "has_expressions": false, "method": "btree"}},
	}
	orders := map[string]any{
		"schema": "shop", "name": "orders", "kind": "table", "description": "Purchases.",
		"columns": []any{col("id", "bigint", "integer", false), col("customer_id", "bigint", "integer", false),
			col("total_amount", "numeric(12,2)", "decimal", false)},
		"primary_key": map[string]any{"name": "orders_pkey", "columns": []string{"id"}},
		"unique_keys": []any{},
		"checks": []any{map[string]any{"name": "orders_total_amount_check", "columns": []string{"total_amount"},
			"expression": "CHECK (total_amount >= 0::numeric)"}},
		"indexes": []any{},
	}
	resources := []any{orders, customers}
	if withRefund {
		resources = append(resources, map[string]any{
			"schema": "shop", "name": "refunds", "kind": "table", "description": "",
			"columns":     []any{col("id", "bigint", "integer", false), col("order_id", "bigint", "integer", false)},
			"primary_key": nil, "unique_keys": []any{}, "checks": []any{}, "indexes": []any{},
		})
	}
	return map[string]any{
		"format":    schema.FormatV1,
		"enums":     []any{},
		"resources": resources,
		"relationships": []any{map[string]any{
			"name": "orders_customer_id_fkey", "source": "foreign_key", "description": "",
			"from": map[string]any{"resource": "shop.orders", "columns": []string{"customer_id"}},
			"to":   map[string]any{"resource": "shop.customers", "columns": []string{"id"}},
		}},
		"warnings": []any{},
	}
}

func TestSchemaRegistryLifecycle(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createDatasource(alpha, "shop")
	base := "/v1/datasources/" + ds + "/schema"
	get := func(path string) result {
		return h.do(call{method: "GET", path: path, key: h.keys.full, tenant: alpha})
	}

	if res := get(base); res.status != 404 || res.errorCode(t) != "not_found" {
		t.Fatalf("effective before any snapshot: %d %s", res.status, res.body)
	}
	upload := func(doc any) result {
		c := call{method: "POST", path: base + "/snapshots", key: h.keys.full, tenant: alpha, body: doc}
		h.validRequest(c)
		return h.do(c)
	}
	res := upload(sampleSnapshot(false))
	if res.status != 201 || res.json(t)["created"] != true || res.header.Get("Location") != base+"/snapshots/1" {
		t.Fatalf("first upload: %d %s", res.status, res.body)
	}
	meta := res.json(t)["snapshot"].(map[string]any)
	if meta["version"] != float64(1) || meta["method"] != "upload" || meta["resource_count"] != float64(2) {
		t.Fatalf("meta: %v", meta)
	}
	if res := upload(sampleSnapshot(false)); res.status != 200 || res.json(t)["created"] != false ||
		res.json(t)["snapshot"].(map[string]any)["version"] != float64(1) {
		t.Fatalf("unchanged upload must not create a version: %d %s", res.status, res.body)
	}
	if res := upload(sampleSnapshot(true)); res.status != 201 ||
		res.json(t)["snapshot"].(map[string]any)["version"] != float64(2) {
		t.Fatalf("changed upload: %d %s", res.status, res.body)
	}

	// Derived fields come from the server.
	res = get(base + "/snapshots/1")
	doc := res.json(t)["document"].(map[string]any)
	rel := doc["relationships"].([]any)[0].(map[string]any)
	if res.status != 200 || rel["id"] != "shop.orders.orders_customer_id_fkey" || rel["cardinality"] != "many_to_one" {
		t.Fatalf("snapshot 1: %s", res.body)
	}
	firstRes := doc["resources"].([]any)[0].(map[string]any)
	if firstRes["id"] != "shop.customers" { // sorted
		t.Fatalf("resources not sorted: %v", firstRes["id"])
	}
	for _, bad := range []string{"0", "01", "x", "99"} {
		if res := get(base + "/snapshots/" + bad); res.status != 404 {
			t.Fatalf("version %q: %d", bad, res.status)
		}
	}

	// List, newest first, with pagination.
	res = get(base + "/snapshots?limit=1")
	page := res.json(t)
	if page["items"].([]any)[0].(map[string]any)["version"] != float64(2) || page["next_cursor"] != "2" {
		t.Fatalf("page 1: %s", res.body)
	}
	res = get(base + "/snapshots?limit=1&cursor=2")
	page = res.json(t)
	if page["items"].([]any)[0].(map[string]any)["version"] != float64(1) || page["next_cursor"] != nil {
		t.Fatalf("page 2: %s", res.body)
	}
	for _, q := range []string{"?limit=0", "?cursor=abc", "?bogus=1"} {
		if res := get(base + "/snapshots" + q); res.status != 400 {
			t.Fatalf("list %s: %d", q, res.status)
		}
	}

	// Diff.
	res = get(base + "/diff?from=1")
	d := res.json(t)
	if res.status != 200 || d["to"] != float64(2) || fmt.Sprint(d["added_resources"]) != "[shop.refunds]" {
		t.Fatalf("diff: %s", res.body)
	}
	if res := get(base + "/diff?from=2&to=2"); res.status != 200 || len(res.json(t)["added_resources"].([]any)) != 0 {
		t.Fatalf("self diff: %s", res.body)
	}
	for _, q := range []string{"", "?from=0", "?from=1&to=x", "?from=1&x=1"} {
		if res := get(base + "/diff" + q); res.status != 400 {
			t.Fatalf("diff %q: %d", q, res.status)
		}
	}
	if res := get(base + "/diff?from=7"); res.status != 404 {
		t.Fatalf("diff unknown version: %d", res.status)
	}

	// Overrides: hide a column, describe a resource, declare a relationship,
	// and include a stale entry.
	res = get(base + "/overrides")
	if res.status != 200 || res.json(t)["revision"] != float64(0) {
		t.Fatalf("initial overrides: %s", res.body)
	}
	put := call{method: "PUT", path: base + "/overrides", key: h.keys.full, tenant: alpha, body: map[string]any{
		"revision": 0,
		"overrides": map[string]any{
			"resources": map[string]any{
				"shop.customers": map[string]any{
					"description": "Shoppers.", "synonyms": []string{"buyers", "shoppers", "buyers"},
					"columns": map[string]any{"email": map[string]any{"hidden": true}},
				},
				"shop.gone": map[string]any{"description": "stale"},
			},
			"declared_relationships": []any{map[string]any{
				"name": "refund_order", "cardinality": "many_to_one",
				"from": map[string]any{"resource": "shop.refunds", "columns": []string{"order_id"}},
				"to":   map[string]any{"resource": "shop.orders", "columns": []string{"id"}},
			}},
		},
	}}
	h.validRequest(put)
	res = h.do(put)
	if res.status != 200 || res.json(t)["revision"] != float64(1) {
		t.Fatalf("put overrides: %d %s", res.status, res.body)
	}
	if issues := fmt.Sprint(res.json(t)["issues"]); !strings.Contains(issues, "resources.shop.gone") {
		t.Fatalf("stale override not reported: %s", issues)
	}
	if res := h.do(put); res.status != 409 || res.errorCode(t) != "conflict" {
		t.Fatalf("stale revision: %d %s", res.status, res.body)
	}

	res = get(base)
	if res.status != 200 {
		t.Fatalf("effective: %s", res.body)
	}
	body := string(res.body)
	if strings.Contains(body, `"email"`) || strings.Contains(body, "customers_email_key") {
		t.Fatalf("hidden column leaked into effective schema: %s", body)
	}
	eff := res.json(t)
	if eff["snapshot_version"] != float64(2) || eff["overrides_revision"] != float64(1) {
		t.Fatalf("effective versions: %v %v", eff["snapshot_version"], eff["overrides_revision"])
	}
	cust := eff["resources"].([]any)[0].(map[string]any)
	if cust["description"] != "Shoppers." || cust["description_source"] != "override" ||
		fmt.Sprint(cust["synonyms"]) != "[buyers shoppers]" {
		t.Fatalf("customer override: %v", cust)
	}
	if !strings.Contains(body, `"shop.refunds.refund_order"`) || !strings.Contains(body, `"declared"`) {
		t.Fatalf("declared relationship missing: %s", body)
	}

	// Invalid overrides and snapshots are rejected with details.
	bad := call{method: "PUT", path: base + "/overrides", key: h.keys.full, tenant: alpha,
		body: map[string]any{"revision": 1, "overrides": map[string]any{"resources": map[string]any{
			"no-dot": map[string]any{"synonyms": []string{strings.Repeat("x", 65)}}}}}}
	if res := h.do(bad); res.status != 400 || len(res.json(t)["error"].(map[string]any)["details"].([]any)) < 2 {
		t.Fatalf("invalid overrides: %d %s", res.status, res.body)
	}
	if res := h.do(call{method: "PUT", path: base + "/overrides", key: h.keys.full, tenant: alpha,
		body: map[string]any{"overrides": map[string]any{}}}); res.status != 400 {
		t.Fatalf("missing revision: %d", res.status)
	}
	invalid := sampleSnapshot(false)
	invalid["format"] = "qb.schema/v9"
	invalid["relationships"].([]any)[0].(map[string]any)["to"].(map[string]any)["resource"] = "shop.nope"
	res = h.do(call{method: "POST", path: base + "/snapshots", key: h.keys.full, tenant: alpha, body: invalid})
	if res.status != 400 || !strings.Contains(string(res.body), "relationships[0]") {
		t.Fatalf("invalid snapshot: %d %s", res.status, res.body)
	}
	huge := `{"format":"qb.schema/v1","warnings":["` + strings.Repeat("x", 5<<20) + `"]}`
	if res := h.do(call{method: "POST", path: base + "/snapshots", key: h.keys.full, tenant: alpha, body: huge}); res.status != 413 {
		t.Fatalf("oversized snapshot: %d", res.status)
	}
}

func TestSchemaCrossTenantIsolationAndScopes(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	alphaDS := h.createDatasource(alpha, "shop")
	base := "/v1/datasources/" + alphaDS + "/schema"
	if res := h.do(call{method: "POST", path: base + "/snapshots", key: h.keys.full, tenant: alpha,
		body: sampleSnapshot(false)}); res.status != 201 {
		t.Fatalf("upload: %s", res.body)
	}
	// The full key may act for beta; beta must not reach alpha's registry.
	for _, c := range []call{
		{method: "GET", path: base},
		{method: "GET", path: base + "/snapshots"},
		{method: "GET", path: base + "/snapshots/1"},
		{method: "GET", path: base + "/diff?from=1"},
		{method: "GET", path: base + "/overrides"},
		{method: "PUT", path: base + "/overrides", body: map[string]any{"revision": 0, "overrides": map[string]any{}}},
		{method: "POST", path: base + "/snapshots", body: sampleSnapshot(true)},
		{method: "POST", path: base + "/discover", body: map[string]any{"schemas": []string{"shop"}}},
		{method: "PATCH", path: "/v1/datasources/" + alphaDS, body: map[string]any{"description": "x"}},
	} {
		c.key, c.tenant = h.keys.full, beta
		if res := h.do(c); res.status != 404 || res.errorCode(t) != "not_found" {
			t.Fatalf("%s %s as beta: %d %s", c.method, c.path, res.status, res.body)
		}
	}
	// Alpha's data is unchanged by beta's attempts.
	res := h.do(call{method: "GET", path: base + "/snapshots", key: h.keys.full, tenant: alpha})
	if n := len(res.json(t)["items"].([]any)); n != 1 {
		t.Fatalf("alpha versions: %d", n)
	}
	if len(h.disc.calls) != 0 {
		t.Fatalf("discoverer called for another tenant: %v", h.disc.calls)
	}
	// Scopes: datasources:read alone cannot read schemas; read+generate cannot write.
	if res := h.do(call{method: "GET", path: base, key: h.keys.readOnly, tenant: alpha}); res.status != 403 ||
		res.errorCode(t) != "insufficient_scope" {
		t.Fatalf("read-only key: %d %s", res.status, res.body)
	}
	betaDS := h.createDatasource(beta, "shop")
	if res := h.do(call{method: "POST", path: "/v1/datasources/" + betaDS + "/schema/snapshots",
		key: h.keys.betaOnly, tenant: beta, body: sampleSnapshot(false)}); res.status != 403 ||
		res.errorCode(t) != "insufficient_scope" {
		t.Fatalf("beta key without schema:write: %d %s", res.status, res.body)
	}
}

func TestSchemaDiscovery(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ds := h.createDatasource(alpha, "shop")
	discover := func(schemas ...string) result {
		c := call{method: "POST", path: "/v1/datasources/" + ds + "/schema/discover", key: h.keys.full,
			tenant: alpha, body: map[string]any{"schemas": schemas}}
		return h.do(c)
	}
	if res := discover("shop"); res.status != 409 || res.errorCode(t) != string(apierror.CodeIntrospectionNotConfigured) {
		t.Fatalf("no ref: %d %s", res.status, res.body)
	}
	patch := func(tenant string, ref any) result {
		c := call{method: "PATCH", path: "/v1/datasources/" + ds, key: h.keys.full, tenant: tenant,
			body: map[string]any{"introspection_credential_ref": ref}}
		return h.do(c)
	}
	// References outside the tenant namespace are refused.
	for _, ref := range []string{
		"env:QB_METADATA_DATABASE_URL", "env:QB_DSN_BETA_BOOKS__SHOP", "env:QB_DSN_ALPHA_OUTFITTERS___SHOP",
		"file:/etc/passwd", "file:beta_books/shop", "file:alpha_outfitters/../beta_books/shop",
		"vault:secret/shop", "postgres://u:p@h/db",
	} {
		if res := patch(alpha, ref); res.status != 400 || !strings.Contains(string(res.body), "introspection_credential_ref") {
			t.Fatalf("ref %q: %d %s", ref, res.status, res.body)
		}
	}
	ref := "env:" + credentials.EnvPrefix(alpha) + "SHOP"
	pc := call{method: "PATCH", path: "/v1/datasources/" + ds, key: h.keys.full, tenant: alpha,
		body: map[string]any{"introspection_credential_ref": ref}}
	h.validRequest(pc)
	if res := h.do(pc); res.status != 200 || res.json(t)["introspection_credential_ref"] != ref {
		t.Fatalf("patch: %d %s", res.status, res.body)
	}
	if res := h.do(call{method: "PATCH", path: "/v1/datasources/" + ds, key: h.keys.full, tenant: alpha,
		body: map[string]any{}}); res.status != 400 {
		t.Fatalf("empty patch: %d", res.status)
	}

	dc := call{method: "POST", path: "/v1/datasources/" + ds + "/schema/discover", key: h.keys.full,
		tenant: alpha, body: map[string]any{"schemas": []string{"shop"}}}
	h.validRequest(dc)
	res := h.do(dc)
	if res.status != 201 || res.json(t)["snapshot"].(map[string]any)["method"] != "introspection" {
		t.Fatalf("discover: %d %s", res.status, res.body)
	}
	if got := h.disc.calls; len(got) != 1 || got[0] != alpha+"|"+ref+"|shop" {
		t.Fatalf("discoverer calls: %v", got)
	}
	if res := discover("shop"); res.status != 200 || res.json(t)["created"] != false {
		t.Fatalf("unchanged discover: %d %s", res.status, res.body)
	}
	for _, bad := range [][]string{{}, {"pg_catalog"}, {"information_schema"}, {"a.b"}} {
		if res := discover(bad...); res.status != 400 {
			t.Fatalf("schemas %v: %d", bad, res.status)
		}
	}

	// Failures map to typed errors and never echo internals.
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{credentials.ErrUnavailable, 502, "introspection_failed"},
		{introspect.ErrNothingVisible, 400, "invalid_request"},
		{introspect.ErrBusy, 503, "service_unavailable"},
		{errors.New("dial tcp 10.0.0.5:5432: password=hunter2 rejected"), 502, "introspection_failed"},
	} {
		h.disc.fn = func(string, string, []string) (schema.Snapshot, error) { return schema.Snapshot{}, tc.err }
		res := discover("shop")
		if res.status != tc.status || res.errorCode(t) != tc.code {
			t.Fatalf("%v: %d %s", tc.err, res.status, res.body)
		}
		if strings.Contains(string(res.body), "hunter2") || strings.Contains(string(res.body), "10.0.0.5") {
			t.Fatalf("internal detail leaked: %s", res.body)
		}
	}

	// Clearing the reference disables discovery again.
	if res := patch(alpha, nil); res.status != 200 || res.json(t)["introspection_credential_ref"] != nil {
		t.Fatalf("clear ref: %d %s", res.status, res.body)
	}
	if res := discover("shop"); res.status != 409 {
		t.Fatalf("after clear: %d", res.status)
	}

	// The reference can also be set at registration, namespace-checked.
	c := call{method: "POST", path: "/v1/datasources", key: h.keys.full, tenant: beta,
		body: map[string]any{"name": "books", "kind": "postgresql", "introspection_credential_ref": "file:beta_books/books"}}
	h.validRequest(c)
	if res := h.do(c); res.status != 201 {
		t.Fatalf("create with ref: %d %s", res.status, res.body)
	}
	c.body = map[string]any{"name": "books2", "kind": "postgresql", "introspection_credential_ref": "file:alpha_outfitters/shop"}
	if res := h.do(c); res.status != 400 {
		t.Fatalf("create with foreign ref: %d %s", res.status, res.body)
	}
}

func TestSchemaEndpointsFailClosedWithoutStore(t *testing.T) {
	h := newHarness(t, harnessOpts{noStore: true})
	id := "ds_ffffffffffffffffffffffffffffffff"
	for _, c := range []call{
		{method: "GET", path: "/v1/datasources/" + id + "/schema"},
		{method: "GET", path: "/v1/datasources/" + id + "/schema/overrides"},
		{method: "POST", path: "/v1/datasources/" + id + "/schema/discover", body: map[string]any{"schemas": []string{"shop"}}},
		{method: "POST", path: "/v1/datasources/" + id + "/schema/snapshots", body: sampleSnapshot(false)},
		{method: "PATCH", path: "/v1/datasources/" + id, body: map[string]any{"description": "x"}},
	} {
		c.key, c.tenant = h.keys.full, alpha
		if res := h.do(c); res.status != 503 || res.errorCode(t) != "service_unavailable" {
			t.Fatalf("%s %s: %d %s", c.method, c.path, res.status, res.body)
		}
	}
}
