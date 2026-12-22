package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type discard struct{ io.Writer }

func (discard) Close() error { return nil }

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestSettings(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load(env(map[string]string{"QB_API_KEY_FILE": key, "QB_MCP_TENANT": "acme", "QB_MCP_SUBJECT": "u1", "QB_MCP_ROLES": "a, b,"}))
	if err != nil || c.APIKey != "from-file" || strings.Join(c.Roles, "|") != "a|b" || c.ReturnRows || c.ReturnQuery || c.GatewayURL != "http://127.0.0.1:8080" {
		t.Errorf("%+v %v", c, err)
	}
	for want, m := range map[string]map[string]string{
		"QB_MCP_TENANT is required":        {"QB_API_KEY": "k", "QB_MCP_SUBJECT": "u"},
		"QB_MCP_SUBJECT is required":       {"QB_API_KEY": "k", "QB_MCP_TENANT": "t"},
		"QB_API_KEY or QB_API_KEY_FILE is": {"QB_MCP_TENANT": "t", "QB_MCP_SUBJECT": "u"},
		"not both":                         {"QB_API_KEY": "k", "QB_API_KEY_FILE": key},
		"cannot be read":                   {"QB_API_KEY_FILE": key + "x"},
		"QB_MCP_RETURN_ROWS must be":       {"QB_MCP_RETURN_ROWS": "maybe"},
		"QB_MCP_TIMEOUT must be":           {"QB_MCP_TIMEOUT": "-1s"},
	} {
		if _, err := load(env(m)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// TestRun talks to run over pipes, as a client does over stdin and stdout.
func TestRun(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"scopes":["datasources:read"]}`)
	}))
	defer gw.Close()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), nil, env(map[string]string{"QB_MCP_GATEWAY_URL": gw.URL, "QB_API_KEY": "secret-key",
			"QB_MCP_TENANT": "acme", "QB_MCP_SUBJECT": "u1"}), inR, outW, &stderr)
	}()
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), &mcp.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := s.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 2 {
		t.Errorf("%v %v", tools, err)
	}
	_ = s.Close()
	if err := <-done; err != nil {
		t.Errorf("after the client left: %v", err)
	}
	if strings.Contains(stderr.String(), "secret-key") {
		t.Error("the key was printed")
	}
}

func TestRunRefuses(t *testing.T) {
	var out, stderr bytes.Buffer
	ok := map[string]string{"QB_API_KEY": "k", "QB_MCP_TENANT": "t", "QB_MCP_SUBJECT": "u", "QB_MCP_GATEWAY_URL": "http://gateway.example"}
	if err := run(context.Background(), nil, env(ok), nil, discard{&out}, &stderr); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Errorf("%v", err)
	}
	if err := run(context.Background(), []string{"--tenant=x"}, env(ok), nil, discard{&out}, &stderr); err == nil {
		t.Error("unknown flag accepted")
	}
	if out.Len() != 0 {
		t.Errorf("wrote %q to the protocol stream", out.String())
	}
	if err := run(context.Background(), []string{"-version"}, env(nil), nil, discard{&out}, &stderr); err != nil || !strings.HasPrefix(out.String(), "querybridge-mcp ") {
		t.Errorf("%q %v", out.String(), err)
	}
}
