package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/breaker"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func lookup(m map[string]string) config.Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func noCircuit(string) *breaker.Breaker { return nil }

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
		logger := slog.New(slog.DiscardHandler)
		p, err := buildProvider(cfg, noCircuit, logger)
		var e query.Engine
		if err == nil {
			e, err = buildEngine(cfg, p, retrieval.Retriever{}, logger)
		}
		if tc.wantErr != (err != nil) || (err == nil && e.Name() != tc.name) {
			t.Errorf("%v: engine %v, err %v", tc.env, e, err)
		}
	}
}

// externalProvider is a provider that is not on this host.
type externalProvider struct{ llm.FakeProvider }

func (*externalProvider) External() bool { return true }

// TestRowsStayOnThisHost: neither an external model nor an external
// embedding server gets rows without the operator's approval.
func TestRowsStayOnThisHost(t *testing.T) {
	for _, tc := range []struct {
		model, embedding, approved, shown bool
	}{
		{false, false, false, true},
		{true, false, false, false},
		{false, true, false, false},
		{true, true, true, true},
	} {
		var p llm.Provider = &llm.FakeProvider{Rules: []llm.Rule{{Reply: "x"}}}
		if tc.model {
			p = &externalProvider{}
		}
		cfg := config.Config{Agent: config.AgentConfig{SendRows: tc.approved, MaxSteps: 1, MaxTokens: 1000, Timeout: time.Second}, Embed: config.EmbedConfig{External: tc.embedding}}
		var log strings.Builder
		res := buildAgent(cfg, p, retrieval.Retriever{}, slog.New(slog.NewTextHandler(&log, nil))).Run(t.Context(), nil, "q", agent.Limits{Steps: 1, Tokens: 1, TimeoutMS: 1000})
		if res.Model.RowsShown != tc.shown || strings.Contains(log.String(), "sends rows") != tc.approved {
			t.Errorf("%+v: shown %v, log %s", tc, res.Model.RowsShown, log.String())
		}
	}
}

func TestBuildEmbedder(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	if e := buildEmbedder(config.EmbedConfig{Provider: "none"}, noCircuit, logger); e != nil {
		t.Fatalf("none: %v", e)
	}
	if e := buildEmbedder(config.EmbedConfig{Provider: "local"}, noCircuit, logger); e == nil || e.External() {
		t.Fatal("local")
	}
	var log strings.Builder
	e := buildEmbedder(config.EmbedConfig{Provider: "openai", Model: "m", Dimensions: 3, BaseURL: "https://e.example.com/v1",
		APIKey: "planted-key", External: true}, noCircuit, slog.New(slog.NewTextHandler(&log, nil)))
	if e.ID() != "openai:m:3" || !e.External() || !strings.Contains(log.String(), "external embedding server") || strings.Contains(log.String(), "planted-key") {
		t.Fatalf("%s %s", e.ID(), log.String())
	}
}

// TestLimitsAreWired: settings reach the parts that enforce them.
func TestLimitsAreWired(t *testing.T) {
	dir := t.TempDir()
	key, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := json.Marshal(auth.KeyFile{Version: auth.KeyFileVersion, Keys: []auth.KeyRecord{{ID: key.KeyID, ApplicationID: "app",
		SecretSHA256: key.SecretSHA256, Tenants: []string{"alpha"}, Scopes: auth.AllScopes()}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "keys.json")
	if err := os.WriteFile(path, keys, 0o600); err != nil {
		t.Fatal(err)
	}
	env := lookup(map[string]string{config.EnvAPIKeysFile: path, config.EnvRateLimit: "2"})
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	g, err := New(context.Background(), cfg, env, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	var got []int
	for range 3 {
		r := httptest.NewRequest(http.MethodGet, "/v1/whoami", nil)
		r.Header.Set("Authorization", "Bearer "+key.Token)
		r.Header.Set("QB-Tenant", "alpha")
		r.Header.Set("QB-Subject", "ann")
		w := httptest.NewRecorder()
		g.Handler.ServeHTTP(w, r)
		got = append(got, w.Code)
	}
	if !slices.Equal(got, []int{200, 200, 429}) {
		t.Errorf("%v", got)
	}
	if !strings.Contains(log.String(), "route=/v1/whoami") || strings.Contains(log.String(), "alpha") {
		t.Error(log.String())
	}

	var circuits []string
	circuit := func(name string) *breaker.Breaker { circuits = append(circuits, name); return nil }
	cfg.Engine, cfg.LLM.Provider = config.EngineModel, "anthropic"
	if _, err := buildProvider(cfg, circuit, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	buildEmbedder(config.EmbedConfig{Provider: "openai", Model: "m", Dimensions: 3, BaseURL: "http://127.0.0.1:1/v1"}, circuit, slog.New(slog.DiscardHandler))
	if !slices.Equal(circuits, []string{"model", "embedder"}) {
		t.Errorf("circuits %v", circuits)
	}
}

// TestModelBehindCircuit: the provider that buildProvider makes uses the circuit.
func TestModelBehindCircuit(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake.json")
	if err := os.WriteFile(script, []byte(`{"rules":[{"match":"","error":"unavailable"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(lookup(map[string]string{config.EnvEngine: config.EngineModel, config.EnvLLMProvider: config.LLMProviderFake, config.EnvLLMFakeScript: script}))
	if err != nil {
		t.Fatal(err)
	}
	b := breaker.New("model", 1, time.Minute, nil)
	p, err := buildProvider(cfg, func(string) *breaker.Breaker { return b }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	e, err := buildEngine(cfg, p, retrieval.Retriever{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Generate(context.Background(), query.GenerateInput{
		Schema:  &schema.Effective{Resources: []schema.EffectiveResource{{}}},
		Request: query.GenerateRequest{Question: "orders"},
		Check:   func(json.RawMessage) (query.Plan, error) { return query.Plan{}, nil },
	})
	if err == nil || b.State() != breaker.Open {
		t.Errorf("%v, circuit %s", err, b.State())
	}
}
