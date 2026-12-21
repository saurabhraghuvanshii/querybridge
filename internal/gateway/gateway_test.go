package gateway

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/config"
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
