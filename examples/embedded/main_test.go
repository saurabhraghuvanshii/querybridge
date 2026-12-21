package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/pkg/querybridge"
)

// TestEmbeddedGateway runs the real gateway inside the example host. Without
// a metadata store it still answers whoami, which shows the principal.
func TestEmbeddedGateway(t *testing.T) {
	k, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := auth.WriteKeyFile(keys, auth.KeyFile{Version: auth.KeyFileVersion, Keys: []auth.KeyRecord{{ID: k.KeyID,
		ApplicationID: "host", SecretSHA256: k.SecretSHA256, Tenants: []string{"alpha_outfitters", "beta_books"}, Scopes: auth.AllScopes()}}}); err != nil {
		t.Fatal(err)
	}
	gw, err := querybridge.New(t.Context(), querybridge.Options{Logger: slog.New(slog.DiscardHandler),
		Settings: func(name string) (string, bool) { return keys, name == "QB_API_KEYS_FILE" }})
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	host := newHandler(k.Token, gw.Handler())

	get := func(token string, headers map[string]string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/querybridge/v1/whoami", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		for h, v := range headers {
			r.Header.Set(h, v)
		}
		w := httptest.NewRecorder()
		host.ServeHTTP(w, r)
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}
	if code, m := get("demo-alice", nil); code != 200 || m["tenant"] != "alpha_outfitters" || m["subject"] != "alice" || m["execution_enabled"] != false {
		t.Fatalf("%d %v", code, m)
	}
	// The client cannot choose who it is.
	code, m := get("demo-bob", map[string]string{"QB-Tenant": "alpha_outfitters", "QB-Subject": "alice", "QB-Roles": "admin"})
	if roles, _ := m["roles"].([]any); code != 200 || m["tenant"] != "beta_books" || m["subject"] != "bob" || slices.Contains(roles, any("admin")) {
		t.Fatalf("spoofed: %d %v", code, m)
	}
	for _, token := range []string{"", "wrong", k.Token} {
		if code, _ := get(token, nil); code != 401 {
			t.Errorf("token %q: %d", token, code)
		}
	}
}

func TestInvalidSettingsAreRefused(t *testing.T) {
	for name, value := range map[string]string{"QB_LOG_LEVEL": "loud", "QB_EXECUTION": "enabled"} { // execution needs a metadata store
		_, err := querybridge.New(t.Context(), querybridge.Options{Settings: func(n string) (string, bool) { return value, n == name }})
		if err == nil {
			t.Errorf("%s=%s accepted", name, value)
		}
	}
}
