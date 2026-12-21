package querybridge

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/filterurl"
	"github.com/saurabhraghuvanshii/querybridge/internal/mongodb"
	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

func TestHostAdapters(t *testing.T) {
	none := func(string) (string, bool) { return "", false }
	gw, err := New(context.Background(), Options{Settings: none, Adapters: []adapter.Adapter{filterurl.Adapter{}}})
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	kinds := false
	for _, v := range gw.gw.Summary {
		if k, ok := v.([]string); ok {
			kinds = kinds || strings.Contains(strings.Join(k, ","), "filterurl")
		}
	}
	if !kinds {
		t.Errorf("adapter not registered: %v", gw.gw.Summary)
	}
	rec := httptest.NewRecorder()
	gw.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 {
		t.Errorf("healthz %d", rec.Code)
	}
	if _, err := New(context.Background(), Options{Settings: none, Adapters: []adapter.Adapter{mongodb.Adapter{}}}); err == nil {
		t.Error("a built-in kind was replaced")
	}
}
