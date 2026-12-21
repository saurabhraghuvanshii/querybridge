package gateway

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

func lookup(m map[string]string) config.Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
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
		logger := slog.New(slog.DiscardHandler)
		p, err := buildProvider(cfg, logger)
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
