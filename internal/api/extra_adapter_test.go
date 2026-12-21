package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/filterurl"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// TestExtraAdapterEndToEnd: an adapter passed to builtin.New is a datasource
// kind like any other, from registration to the compiled query.
func TestExtraAdapterEndToEnd(t *testing.T) {
	token, rec := newKey(t, []string{alpha}, auth.AllScopes()...)
	store := datasource.NewMemoryStore()
	exists := func(ctx context.Context, tenant, id string) bool {
		_, err := store.Get(ctx, tenant, id)
		return err == nil
	}
	deps := api.Deps{Auth: auth.NewAuthenticator(auth.KeyFile{Version: auth.KeyFileVersion, Keys: []auth.KeyRecord{rec}}, nil),
		Engine: query.FakeEngine{}, Datasources: store,
		Schemas: schema.NewMemoryRegistry(exists), Policies: policy.NewMemoryStore(exists)}
	var err error
	if deps.Adapters, err = builtin.New(nil, nil, filterurl.Adapter{}); err != nil {
		t.Fatal(err)
	}
	h := api.NewHandler(deps)
	do := func(path string, body []byte, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("QB-Tenant", alpha)
		req.Header.Set("QB-Subject", "user-1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var m map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Code != want {
			t.Fatalf("POST %s: %d %s", path, w.Code, w.Body)
		}
		return m
	}
	ds := do("/v1/datasources", []byte(`{"name":"orders-api","kind":"filterurl","tenant_column":"tenant_id"}`), 201)
	id := ds["id"].(string)
	snap, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	do("/v1/datasources/"+id+"/schema/snapshots", snap, 201)
	validate := func(ir string) map[string]any {
		return do("/v1/queries/validate", []byte(`{"datasource_id":"`+id+`","ir":`+ir+`}`), 200)
	}

	m := validate(`{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}]}`)
	q, _ := m["query"].(map[string]any)
	if m["valid"] != true || q["dialect"] != "filterurl" || q["text"] != "/shop/orders?fields=id&tenant_id=eq.{1}&limit=5" {
		t.Errorf("got %v", m)
	}
	m = validate(`{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}],"order_by":[{"field":{"column":"id"}}]}`)
	if issues, _ := m["issues"].([]any); m["valid"] != false || m["query"] != nil || len(issues) != 1 {
		t.Errorf("unsupported query: %v", m)
	}
}
