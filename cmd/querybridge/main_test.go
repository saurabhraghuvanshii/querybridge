package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func lookup(m map[string]string) config.Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestVersionFlag(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-version"}, lookup(nil), &out, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "querybridge-gateway ") {
		t.Fatalf("unexpected version output %q", out.String())
	}
}

func TestInvalidConfigFailsFast(t *testing.T) {
	err := run(context.Background(), nil, lookup(map[string]string{config.EnvLogLevel: "loud"}), io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected config error")
	}
}

func TestUnknownFlag(t *testing.T) {
	if err := run(context.Background(), []string{"-bogus"}, lookup(nil), io.Discard, io.Discard, nil); err == nil {
		t.Fatal("expected flag error")
	}
}

// TestServeLifecycle starts the real server on an ephemeral port, exercises
// health endpoints and the -healthcheck probe, then shuts down gracefully.
func TestServeLifecycle(t *testing.T) {
	env := map[string]string{
		config.EnvHTTPAddr: "127.0.0.1:0",
		// Unreachable metadata store: liveness OK, readiness must fail closed.
		config.EnvMetadataDSN:      "postgres://qb:topsecret@127.0.0.1:1/meta?connect_timeout=1",
		config.EnvReadinessTimeout: "1s",
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := &syncBuffer{}
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, nil, lookup(env), logs, io.Discard, ready) }()

	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("server exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}

	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&live)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || live["status"] != "ok" {
		t.Fatalf("healthz: %d %v", resp.StatusCode, live)
	}

	resp, err = http.Get("http://" + addr + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("readyz should fail closed, got %d", resp.StatusCode)
	}

	probeEnv := lookup(map[string]string{config.EnvHTTPAddr: addr})
	if err := run(context.Background(), []string{"-healthcheck"}, probeEnv, io.Discard, io.Discard, nil); err != nil {
		t.Fatalf("healthcheck probe failed: %v", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shutdown error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not shut down")
	}
	if strings.Contains(logs.String(), "topsecret") {
		t.Fatal("logs leak metadata DSN password")
	}
	if !strings.Contains(logs.String(), "gateway stopped") {
		t.Fatalf("missing shutdown log: %s", logs.String())
	}
}

func TestHealthcheckFailsWhenNothingListens(t *testing.T) {
	env := lookup(map[string]string{config.EnvHTTPAddr: "127.0.0.1:1"})
	if err := run(context.Background(), []string{"-healthcheck"}, env, io.Discard, io.Discard, nil); err == nil {
		t.Fatal("expected probe failure")
	}
}

func TestKeygenPrintsTokenAndRecord(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run(context.Background(), []string{"keygen", "-app", "host_app", "-tenant", "alpha_outfitters",
		"-scope", "query:generate", "-expires", "24h"}, lookup(nil), &out, &errOut, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		APIKey    string         `json:"api_key"`
		KeyRecord auth.KeyRecord `json:"key_record"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	id, secret, err := auth.ParseToken(got.APIKey)
	if err != nil || id != got.KeyRecord.ID || auth.HashSecret(secret) != got.KeyRecord.SecretSHA256 ||
		got.KeyRecord.ExpiresAt == nil {
		t.Fatalf("bad keygen output: %s", out.String())
	}
	if !strings.Contains(errOut.String(), "shown once") {
		t.Fatal("missing one-time warning")
	}
}

func TestKeygenRejectsInvalidInput(t *testing.T) {
	for _, args := range [][]string{
		{"keygen", "-tenant", "alpha_outfitters", "-scope", "query:generate"},           // no app
		{"keygen", "-app", "host_app", "-scope", "query:generate"},                      // no tenant
		{"keygen", "-app", "host_app", "-tenant", "alpha_outfitters"},                   // no scope
		{"keygen", "-app", "host_app", "-tenant", "alpha_outfitters", "-scope", "root"}, // bad scope
		{"keygen", "-app", "host_app", "-tenant", "*", "-scope", "query:generate"},      // wildcard
		{"keygen", "-app", "host_app", "-tenant", "alpha_outfitters", "-scope", "query:generate", "-expires", "-1h"},
	} {
		if err := run(context.Background(), args, lookup(nil), io.Discard, io.Discard, nil); err == nil {
			t.Errorf("%v: expected error", args)
		}
	}
}

func TestKeygenAppendsToKeysFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	var tokens []string
	for range 2 {
		var out bytes.Buffer
		err := run(context.Background(), []string{"keygen", "-keys-file", path, "-app", "host_app",
			"-tenant", "beta_books", "-scope", "datasources:read"}, lookup(nil), &out, io.Discard, nil)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, strings.TrimSpace(out.String()))
	}
	kf, err := auth.LoadKeyFile(path)
	if err != nil || len(kf.Keys) != 2 {
		t.Fatalf("key file: %+v %v", kf, err)
	}
	raw, _ := os.ReadFile(path)
	for _, tok := range tokens {
		_, secret, _ := auth.ParseToken(tok)
		if strings.Contains(string(raw), secret) {
			t.Fatal("key file contains plaintext secret")
		}
	}
}

func TestMigrateRequiresDSN(t *testing.T) {
	err := run(context.Background(), []string{"migrate"}, lookup(nil), io.Discard, io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), config.EnvMetadataDSN) {
		t.Fatalf("got %v", err)
	}
}

func TestServeRejectsInvalidKeysFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	_ = os.WriteFile(path, []byte(`{"version":1,"keys":[{"id":"bad"}]}`), 0o600)
	env := lookup(map[string]string{config.EnvHTTPAddr: "127.0.0.1:0", config.EnvAPIKeysFile: path})
	if err := run(context.Background(), nil, env, io.Discard, io.Discard, nil); !errors.Is(err, auth.ErrInvalidKeyFile) {
		t.Fatalf("got %v", err)
	}
}

// TestServeV1 starts the real server with a key file and the fake engine but
// no metadata store: whoami works, datasource endpoints fail closed (503).
func TestServeV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	var tokOut bytes.Buffer
	if err := run(context.Background(), []string{"keygen", "-keys-file", path, "-app", "host_app",
		"-tenant", "alpha_outfitters", "-scope", "datasources:read"}, lookup(nil), &tokOut, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(tokOut.String())
	env := lookup(map[string]string{config.EnvHTTPAddr: "127.0.0.1:0", config.EnvAPIKeysFile: path, config.EnvEngine: "fake"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := &syncBuffer{}
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"serve"}, env, logs, io.Discard, ready) }()
	addr := <-ready

	get := func(path string, withKey bool) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if withKey {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("QB-Tenant", "alpha_outfitters")
		req.Header.Set("QB-Subject", "u1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	if r := get("/v1/whoami", true); r.StatusCode != 200 {
		t.Fatalf("whoami %d", r.StatusCode)
	}
	if r := get("/v1/whoami", false); r.StatusCode != 401 {
		t.Fatalf("unauthenticated whoami %d", r.StatusCode)
	}
	if r := get("/v1/datasources", true); r.StatusCode != 503 {
		t.Fatalf("datasources without store %d", r.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_, secret, _ := auth.ParseToken(token)
	if strings.Contains(logs.String(), secret) {
		t.Fatal("logs contain API key secret")
	}
	if !strings.Contains(logs.String(), "FAKE query engine enabled") {
		t.Fatal("fake engine warning not logged")
	}
}

func TestBuildEngine(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake.json")
	if err := os.WriteFile(script, []byte(`{"rules":[{"match":"","reply":"{}"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		env     map[string]string
		name    string
		wantErr bool
	}{
		{map[string]string{}, query.EngineUnavailable, false},
		{map[string]string{config.EnvEngine: "fake"}, query.EngineFake, false},
		{map[string]string{config.EnvEngine: "model", config.EnvLLMProvider: "fake", config.EnvLLMFakeScript: script}, query.EngineModel, false},
		{map[string]string{config.EnvEngine: "model", config.EnvLLMProvider: "anthropic", config.EnvLLMAllowExternal: "true"}, query.EngineModel, false},
		{map[string]string{config.EnvEngine: "model", config.EnvLLMProvider: "fake", config.EnvLLMFakeScript: script + ".missing"}, "", true},
	}
	for _, tc := range cases {
		cfg, err := config.Load(lookup(tc.env))
		if err != nil {
			t.Fatal(err)
		}
		e, err := buildEngine(cfg, retrieval.Retriever{}, slog.New(slog.DiscardHandler))
		if tc.wantErr != (err != nil) || (err == nil && e.Name() != tc.name) {
			t.Errorf("%v: engine %v, err %v", tc.env, e, err)
		}
	}
}

func TestBuildEmbedder(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	if e := buildEmbedder(config.EmbedConfig{Provider: "none"}, logger); e != nil {
		t.Fatalf("none: %v", e)
	}
	if e := buildEmbedder(config.EmbedConfig{Provider: "local"}, logger); e == nil || e.External() {
		t.Fatal("local")
	}
	var log strings.Builder
	e := buildEmbedder(config.EmbedConfig{Provider: "openai", Model: "m", Dimensions: 3, BaseURL: "https://e.example.com/v1",
		APIKey: "planted-key", External: true}, slog.New(slog.NewTextHandler(&log, nil)))
	if e.ID() != "openai:m:3" || !e.External() || !strings.Contains(log.String(), "external embedding server") || strings.Contains(log.String(), "planted-key") {
		t.Fatalf("%s %s", e.ID(), log.String())
	}
}
