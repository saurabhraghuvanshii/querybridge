package config

import (
	"errors"
	"maps"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Config{
		HTTPAddr:          DefaultHTTPAddr,
		LogLevel:          DefaultLogLevel,
		ShutdownTimeout:   DefaultShutdownTimeout,
		ReadinessTimeout:  DefaultReadinessTimeout,
		ReadHeaderTimeout: DefaultReadHeaderTimeout,
		Engine:            EngineUnavailable,

		IntrospectionTimeout: DefaultIntrospectionTimeout,
		Embed:                EmbedConfig{Provider: "none", QueryTimeout: DefaultEmbedQueryTimeout, RefreshTimeout: DefaultEmbedRefreshTimeout},
		MetadataTimeout:      DefaultMetadataTimeout,
		MetadataMaxConns:     DefaultMetadataMaxConns,
		Limits: LimitsConfig{RateLimit: DefaultRateLimit, GenerationRateLimit: DefaultGenerationRateLimit,
			GenerationConcurrency: DefaultGenerationConcurrency, GenerationTenantConcurrency: DefaultGenerationTenantConcurrency,
			BreakerFailures: DefaultBreakerFailures, BreakerCooldown: DefaultBreakerCooldown},
	}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		EnvHTTPAddr:          " 0.0.0.0:9090 ",
		EnvMetadataDSN:       "postgres://u:p@localhost:5432/meta",
		EnvLogLevel:          "DEBUG",
		EnvShutdownTimeout:   "3s",
		EnvReadinessTimeout:  "500ms",
		EnvReadHeaderTimeout: "1s",
		EnvAPIKeysFile:       "/etc/qb/keys.json",
		EnvEngine:            "FAKE",
		EnvCredentialsDir:    "/run/secrets/qb",
		EnvIntrospectTimeout: "45s",
		EnvRequirePolicy:     "true",

		EnvMetadataTimeout: "2s", EnvMetadataMaxConns: "20", EnvTelemetry: "OTLP",
		EnvRateLimit: "0", EnvGenerationRateLimit: "0", EnvGenerationConcurrency: "3", EnvGenerationTenantConcurrency: "2",
		EnvBreakerFailures: "0", EnvBreakerCooldown: "1m",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTPAddr != "0.0.0.0:9090" || cfg.LogLevel != "debug" ||
		cfg.ShutdownTimeout != 3*time.Second || cfg.ReadinessTimeout != 500*time.Millisecond ||
		cfg.ReadHeaderTimeout != time.Second || cfg.MetadataDSN == "" ||
		cfg.APIKeysFile != "/etc/qb/keys.json" || cfg.Engine != EngineFake ||
		cfg.CredentialsDir != "/run/secrets/qb" || cfg.IntrospectionTimeout != 45*time.Second || !cfg.RequirePolicy {
		t.Fatalf("overrides not applied: %+v", cfg)
	}
	if want := (LimitsConfig{GenerationConcurrency: 3, GenerationTenantConcurrency: 2, BreakerCooldown: time.Minute}); cfg.Limits != want ||
		!cfg.Telemetry || cfg.MetadataTimeout != 2*time.Second || cfg.MetadataMaxConns != 20 {
		t.Fatalf("limits not applied: %+v", cfg)
	}
}

func TestLoadInvalid(t *testing.T) {
	const secret = "s3cr3t-value"
	tests := []struct {
		name string
		env  map[string]string
		key  string
	}{
		{"addr without port", map[string]string{EnvHTTPAddr: "localhost"}, EnvHTTPAddr},
		{"addr bad port", map[string]string{EnvHTTPAddr: "localhost:99999"}, EnvHTTPAddr},
		{"addr non-numeric port", map[string]string{EnvHTTPAddr: "localhost:http"}, EnvHTTPAddr},
		{"dsn wrong scheme", map[string]string{EnvMetadataDSN: "mysql://u:" + secret + "@h/db"}, EnvMetadataDSN},
		{"dsn keyword form", map[string]string{EnvMetadataDSN: "host=h password=" + secret}, EnvMetadataDSN},
		{"dsn missing host", map[string]string{EnvMetadataDSN: "postgres:///db?password=" + secret}, EnvMetadataDSN},
		{"log level", map[string]string{EnvLogLevel: "verbose"}, EnvLogLevel},
		{"negative timeout", map[string]string{EnvShutdownTimeout: "-1s"}, EnvShutdownTimeout},
		{"zero timeout", map[string]string{EnvReadinessTimeout: "0s"}, EnvReadinessTimeout},
		{"huge timeout", map[string]string{EnvReadHeaderTimeout: "1h"}, EnvReadHeaderTimeout},
		{"unparseable timeout", map[string]string{EnvShutdownTimeout: "soon"}, EnvShutdownTimeout},
		{"no metadata connections", map[string]string{EnvMetadataMaxConns: "0"}, EnvMetadataMaxConns},
		{"negative rate limit", map[string]string{EnvRateLimit: "-1"}, EnvRateLimit},
		{"no generations", map[string]string{EnvGenerationConcurrency: "0"}, EnvGenerationConcurrency},
		{"one tenant above all", map[string]string{EnvGenerationConcurrency: "2", EnvGenerationTenantConcurrency: "3"}, EnvGenerationTenantConcurrency},
		{"zero cooldown", map[string]string{EnvBreakerCooldown: "0s"}, EnvBreakerCooldown},
		{"unknown telemetry", map[string]string{EnvTelemetry: "yes"}, EnvTelemetry},
		{"unknown engine", map[string]string{EnvEngine: "gpt"}, EnvEngine},
		{"relative credentials dir", map[string]string{EnvCredentialsDir: "creds"}, EnvCredentialsDir},
		{"unclear policy setting", map[string]string{EnvRequirePolicy: "ture"}, EnvRequirePolicy},
		{"huge introspection timeout", map[string]string{EnvIntrospectTimeout: "10m"}, EnvIntrospectTimeout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(env(tc.env))
			if err == nil {
				t.Fatal("expected error")
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error does not wrap ErrInvalid: %v", err)
			}
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Key != tc.key {
				t.Fatalf("expected FieldError for %s, got %v", tc.key, err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks secret value: %v", err)
			}
		})
	}
}

func TestLoadJoinsMultipleErrors(t *testing.T) {
	_, err := Load(env(map[string]string{EnvHTTPAddr: "bad", EnvLogLevel: "loud"}))
	if err == nil || !strings.Contains(err.Error(), EnvHTTPAddr) || !strings.Contains(err.Error(), EnvLogLevel) {
		t.Fatalf("expected both errors reported, got %v", err)
	}
}

func TestRedactDSN(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", ""},
		{"postgres://user:hunter2@db:5432/meta", "postgres://user:REDACTED@db:5432/meta"},
		{"postgres://user@db/meta", "postgres://user@db/meta"},
		{"postgres://db/meta?sslpassword=hunter2&sslmode=verify-full", "postgres://db/meta?REDACTED"},
		{"postgres://u:p@db/meta#frag", "postgres://u:REDACTED@db/meta"},
		{"postgres://u:hunter2@[::1:bad/meta", "[unparseable]"},
	}
	for _, tc := range tests {
		got := RedactDSN(tc.in)
		if got != tc.want {
			t.Errorf("RedactDSN(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.Contains(got, "hunter2") {
			t.Errorf("RedactDSN(%q) leaked password: %q", tc.in, got)
		}
	}
}

func modelEnv(extra map[string]string) map[string]string {
	m := map[string]string{EnvEngine: "model", EnvLLMProvider: "anthropic", EnvLLMAllowExternal: "true"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestLoadModelEngineDefaults(t *testing.T) {
	cfg, err := Load(env(modelEnv(nil)))
	if err != nil {
		t.Fatal(err)
	}
	want := LLMConfig{Provider: "anthropic", Model: DefaultLLMModel, Effort: DefaultLLMEffort, AllowExternal: true,
		MaxTokens: DefaultLLMMaxTokens, Timeout: DefaultLLMTimeout, AttemptTimeout: DefaultLLMAttemptTimeout,
		MaxRepairs: DefaultLLMMaxRepairs, MaxRetries: DefaultLLMMaxRetries, MaxPromptBytes: DefaultLLMMaxPromptBytes,
		Retrieval: "auto", RetrievalFullSchemaBytes: DefaultRetrievalFullSchemaBytes, RetrievalMaxResources: DefaultRetrievalMaxResources}
	if cfg.Engine != EngineModel || cfg.LLM != want {
		t.Fatalf("LLM = %+v", cfg.LLM)
	}
}

func TestLoadModelEngineOverrides(t *testing.T) {
	cfg, err := Load(env(modelEnv(map[string]string{
		EnvLLMModel: "claude-sonnet-5-5", EnvLLMEffort: "HIGH", EnvLLMMaxTokens: "4000", EnvLLMTimeout: "90s",
		EnvLLMAttemptTimeout: "30s", EnvLLMMaxRepairs: "0", EnvLLMMaxRetries: "5", EnvLLMMaxPromptBytes: "65536",
		EnvLLMBaseURL: "http://127.0.0.1:9999",
	})))
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.LLM
	if l.Model != "claude-sonnet-5-5" || l.Effort != "high" || l.MaxTokens != 4000 || l.Timeout != 90*time.Second ||
		l.AttemptTimeout != 30*time.Second || l.MaxRepairs != 0 || l.MaxRetries != 5 || l.MaxPromptBytes != 65536 ||
		l.BaseURL != "http://127.0.0.1:9999" {
		t.Fatalf("LLM = %+v", l)
	}
	cfg, err = Load(env(map[string]string{EnvEngine: "model", EnvLLMProvider: "fake", EnvLLMFakeScript: "/etc/qb/fake.json"}))
	if err != nil || cfg.LLM.FakeScript != "/etc/qb/fake.json" || cfg.LLM.AllowExternal {
		t.Fatalf("fake: %+v, %v", cfg.LLM, err)
	}
}

func TestLoadModelEngineErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		key  string
	}{
		{"no provider", map[string]string{EnvEngine: "model"}, EnvLLMProvider},
		{"unknown provider", modelEnv(map[string]string{EnvLLMProvider: "openai"}), EnvLLMProvider},
		{"external not approved", map[string]string{EnvEngine: "model", EnvLLMProvider: "anthropic"}, EnvLLMAllowExternal},
		{"external not boolean", modelEnv(map[string]string{EnvLLMAllowExternal: "sure"}), EnvLLMAllowExternal},
		{"fake without script", map[string]string{EnvEngine: "model", EnvLLMProvider: "fake"}, EnvLLMFakeScript},
		{"fake relative script", map[string]string{EnvEngine: "model", EnvLLMProvider: "fake", EnvLLMFakeScript: "fake.json"}, EnvLLMFakeScript},
		{"bad model id", modelEnv(map[string]string{EnvLLMModel: "claude opus; rm -rf"}), EnvLLMModel},
		{"bad effort", modelEnv(map[string]string{EnvLLMEffort: "extreme"}), EnvLLMEffort},
		{"plain http remote", modelEnv(map[string]string{EnvLLMBaseURL: "http://api.example.com"}), EnvLLMBaseURL},
		{"url with credentials", modelEnv(map[string]string{EnvLLMBaseURL: "https://u:s3cr3t-value@api.example.com"}), EnvLLMBaseURL},
		{"ftp url", modelEnv(map[string]string{EnvLLMBaseURL: "ftp://api.example.com"}), EnvLLMBaseURL},
		{"max tokens", modelEnv(map[string]string{EnvLLMMaxTokens: "200000"}), EnvLLMMaxTokens},
		{"repairs", modelEnv(map[string]string{EnvLLMMaxRepairs: "9"}), EnvLLMMaxRepairs},
		{"retries", modelEnv(map[string]string{EnvLLMMaxRetries: "-1"}), EnvLLMMaxRetries},
		{"prompt bytes", modelEnv(map[string]string{EnvLLMMaxPromptBytes: "lots"}), EnvLLMMaxPromptBytes},
		{"timeout", modelEnv(map[string]string{EnvLLMTimeout: "1h"}), EnvLLMTimeout},
		{"retrieval mode", modelEnv(map[string]string{EnvRetrieval: "maybe"}), EnvRetrieval},
		{"full schema bytes", modelEnv(map[string]string{EnvRetrievalFullSchemaBytes: "0"}), EnvRetrievalFullSchemaBytes},
		{"max resources", modelEnv(map[string]string{EnvRetrievalMaxResources: "101"}), EnvRetrievalMaxResources},
		{"attempt over total", modelEnv(map[string]string{EnvLLMTimeout: "10s", EnvLLMAttemptTimeout: "20s"}), EnvLLMAttemptTimeout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(env(tc.env))
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Key != tc.key {
				t.Fatalf("expected FieldError for %s, got %v", tc.key, err)
			}
			if strings.Contains(err.Error(), "s3cr3t-value") {
				t.Fatalf("error leaks secret value: %v", err)
			}
		})
	}
}

func TestLLMSettingsIgnoredForOtherEngines(t *testing.T) {
	cfg, err := Load(env(map[string]string{EnvEngine: "fake", EnvLLMProvider: "bogus"}))
	if err != nil || cfg.LLM != (LLMConfig{}) {
		t.Fatalf("cfg = %+v, err = %v", cfg.LLM, err)
	}
}

func embedEnv(extra map[string]string) map[string]string {
	m := map[string]string{EnvEmbedProvider: "openai", EnvEmbedModel: "org/embed-small:v1", EnvEmbedDimensions: "768",
		EnvEmbedBaseURL: "http://127.0.0.1:11434/v1"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestLoadEmbed(t *testing.T) {
	cfg, err := Load(env(nil))
	want := EmbedConfig{Provider: "none", QueryTimeout: DefaultEmbedQueryTimeout, RefreshTimeout: DefaultEmbedRefreshTimeout}
	if err != nil || cfg.Embed != want {
		t.Fatalf("defaults: %+v %v", cfg.Embed, err)
	}
	if cfg, err = Load(env(map[string]string{EnvEmbedProvider: "LOCAL", EnvEmbedQueryTimeout: "1s"})); err != nil ||
		cfg.Embed.Provider != "local" || cfg.Embed.QueryTimeout != time.Second {
		t.Fatalf("local: %+v %v", cfg.Embed, err)
	}
	if cfg, err = Load(env(embedEnv(nil))); err != nil || cfg.Embed.External || cfg.Embed.Dimensions != 768 || cfg.Embed.Model != "org/embed-small:v1" {
		t.Fatalf("loopback needs no approval: %+v %v", cfg.Embed, err)
	}
	remote := map[string]string{EnvEmbedBaseURL: "https://embeddings.example.com/v1", EnvEmbedAllowExternal: "true", EnvEmbedAPIKey: "k"}
	if cfg, err = Load(env(embedEnv(remote))); err != nil || !cfg.Embed.External || cfg.Embed.APIKey != "k" {
		t.Fatalf("approved remote: %v", err)
	}
}

func TestLoadEmbedErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		extra map[string]string
		key   string
	}{
		"unknown provider":   {map[string]string{EnvEmbedProvider: "voyage"}, EnvEmbedProvider},
		"no model":           {map[string]string{EnvEmbedModel: ""}, EnvEmbedModel},
		"bad model":          {map[string]string{EnvEmbedModel: "a b"}, EnvEmbedModel},
		"no dimensions":      {map[string]string{EnvEmbedDimensions: ""}, EnvEmbedDimensions},
		"too many":           {map[string]string{EnvEmbedDimensions: "5000"}, EnvEmbedDimensions},
		"no url":             {map[string]string{EnvEmbedBaseURL: ""}, EnvEmbedBaseURL},
		"remote not allowed": {map[string]string{EnvEmbedBaseURL: "https://embeddings.example.com/v1"}, EnvEmbedAllowExternal},
		"private not local":  {map[string]string{EnvEmbedBaseURL: "https://10.0.0.5/v1"}, EnvEmbedAllowExternal},
		"remote plain http":  {map[string]string{EnvEmbedBaseURL: "http://embeddings.example.com/v1", EnvEmbedAllowExternal: "true"}, EnvEmbedBaseURL},
		"not boolean":        {map[string]string{EnvEmbedAllowExternal: "sure"}, EnvEmbedAllowExternal},
		"key with newline":   {map[string]string{EnvEmbedAPIKey: "s3cr3t-value\nX-Evil: 1"}, EnvEmbedAPIKey},
		"timeout":            {map[string]string{EnvEmbedRefreshTimeout: "1h"}, EnvEmbedRefreshTimeout},
	} {
		_, err := Load(env(embedEnv(tc.extra)))
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Key != tc.key || strings.Contains(err.Error(), "s3cr3t-value") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLoadExecution(t *testing.T) {
	cfg, err := Load(env(map[string]string{EnvExecutionTimeout: "nonsense", EnvExecutionMaxRows: "0"}))
	if err != nil || cfg.Execution != (ExecutionConfig{}) {
		t.Fatalf("disabled by default, other settings not read: %+v %v", cfg.Execution, err)
	}
	on := func(extra map[string]string) map[string]string {
		m := map[string]string{EnvExecution: "Enabled", EnvMetadataDSN: "postgres://u:p@h/db"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	if cfg, err = Load(env(on(nil))); err != nil || cfg.Execution != (ExecutionConfig{Enabled: true, Timeout: 20 * time.Second,
		StatementTimeout: 15 * time.Second, LockTimeout: 2 * time.Second, Concurrency: 16, TenantConcurrency: 4, MaxPools: 32, MaxRows: 1000, MaxBytes: 2 << 20}) {
		t.Fatalf("defaults: %+v %v", cfg.Execution, err)
	}
	if cfg, err = Load(env(on(map[string]string{EnvExecutionRequireRLS: "true", EnvExecutionMaxRows: "10"}))); err != nil || !cfg.Execution.RequireRLS || cfg.Execution.MaxRows != 10 {
		t.Fatalf("%+v %v", cfg.Execution, err)
	}
	for name, tc := range map[string]struct {
		extra map[string]string
		key   string
	}{
		"unknown mode":           {map[string]string{EnvExecution: "true"}, EnvExecution},
		"no metadata store":      {map[string]string{EnvMetadataDSN: ""}, EnvExecution},
		"statement over total":   {map[string]string{EnvExecutionTimeout: "5s"}, EnvExecutionStatementTimeout},
		"lock under 1ms":         {map[string]string{EnvExecutionLockTimeout: "1us"}, EnvExecutionLockTimeout},
		"tenant over all":        {map[string]string{EnvExecutionConcurrency: "2"}, EnvExecutionTenantConcurrency},
		"no pools":               {map[string]string{EnvExecutionMaxPools: "0"}, EnvExecutionMaxPools},
		"rows over qb.ir/v1":     {map[string]string{EnvExecutionMaxRows: "1001"}, EnvExecutionMaxRows},
		"bytes over the SDK cap": {map[string]string{EnvExecutionMaxBytes: "8388608"}, EnvExecutionMaxBytes},
		"rls":                    {map[string]string{EnvExecutionRequireRLS: "maybe"}, EnvExecutionRequireRLS},
	} {
		_, err := Load(env(on(tc.extra)))
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Key != tc.key {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLoadAgent(t *testing.T) {
	on := func(extra map[string]string) map[string]string {
		m := modelEnv(map[string]string{EnvAgent: "enabled", EnvExecution: "enabled", EnvMetadataDSN: "postgres://u:p@db/meta"})
		maps.Copy(m, extra)
		return m
	}
	c, err := Load(env(on(nil)))
	want := AgentConfig{Enabled: true, MaxSteps: 12, MaxToolCalls: 24, MaxQueries: 6, MaxRows: 200, MaxTokens: 200_000, Timeout: 2 * time.Minute}
	if err != nil || c.Agent != want {
		t.Fatalf("%+v %v", c.Agent, err)
	}
	c, err = Load(env(on(map[string]string{EnvAgentSendRows: "true", EnvAgentMaxSteps: "3", EnvAgentTimeout: "30s"})))
	if err != nil || !c.Agent.SendRows || c.Agent.MaxSteps != 3 || c.Agent.Timeout != 30*time.Second {
		t.Fatalf("%+v %v", c.Agent, err)
	}
	// Off by default, and then nothing about it is read.
	off := on(map[string]string{EnvAgentMaxSteps: "junk"})
	delete(off, EnvAgent)
	if c, err = Load(env(off)); err != nil || c.Agent != (AgentConfig{}) {
		t.Fatalf("%+v %v", c.Agent, err)
	}
	for key, extra := range map[string]map[string]string{
		EnvAgent:             {EnvExecution: "disabled"},
		EnvAgentSendRows:     {EnvAgentSendRows: "maybe"},
		EnvAgentMaxSteps:     {EnvAgentMaxSteps: "0"},
		EnvAgentMaxToolCalls: {EnvAgentMaxToolCalls: "201"},
		EnvAgentMaxQueries:   {EnvAgentMaxQueries: "-1"},
		EnvAgentMaxRows:      {EnvAgentMaxRows: "1001"},
		EnvAgentMaxTokens:    {EnvAgentMaxTokens: "999"},
		EnvAgentTimeout:      {EnvAgentTimeout: "6m"},
	} {
		if _, err := Load(env(on(extra))); err == nil || !strings.Contains(err.Error(), key+": ") {
			t.Errorf("%v: %v", extra, err)
		}
	}
	if _, err := Load(env(map[string]string{EnvAgent: "enabled", EnvEngine: "fake"})); err == nil {
		t.Error("enabled without a model engine")
	}
	if _, err := Load(env(on(map[string]string{EnvAgent: "yes please"}))); err == nil {
		t.Error("unknown value accepted")
	}
}
