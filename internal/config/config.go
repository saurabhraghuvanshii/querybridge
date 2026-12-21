// Package config loads and validates gateway configuration from the
// environment. All values are validated up front so the process fails fast
// with a typed error instead of starting in a half-configured state.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Environment variable names. They are part of the operator-facing contract.
const (
	EnvHTTPAddr          = "QB_HTTP_ADDR"
	EnvMetadataDSN       = "QB_METADATA_DATABASE_URL"
	EnvLogLevel          = "QB_LOG_LEVEL"
	EnvShutdownTimeout   = "QB_SHUTDOWN_TIMEOUT"
	EnvReadinessTimeout  = "QB_READINESS_TIMEOUT"
	EnvReadHeaderTimeout = "QB_READ_HEADER_TIMEOUT"
	EnvAPIKeysFile       = "QB_API_KEYS_FILE"
	EnvEngine            = "QB_ENGINE"
	EnvCredentialsDir    = "QB_CREDENTIALS_DIR"
	EnvIntrospectTimeout = "QB_INTROSPECTION_TIMEOUT"
	EnvRequirePolicy     = "QB_REQUIRE_POLICY"
	EnvMetadataTimeout   = "QB_METADATA_TIMEOUT"
	EnvMetadataMaxConns  = "QB_METADATA_MAX_CONNS"

	// EnvTelemetry switches OpenTelemetry on. The rest is configured with the
	// standard OTEL_* variables, which package telemetry reads.
	EnvTelemetry = "QB_TELEMETRY"

	// Limits per process. 0 switches a rate limit or the breaker off.
	EnvRateLimit                   = "QB_RATE_LIMIT"
	EnvGenerationRateLimit         = "QB_GENERATION_RATE_LIMIT"
	EnvGenerationConcurrency       = "QB_GENERATION_CONCURRENCY"
	EnvGenerationTenantConcurrency = "QB_GENERATION_TENANT_CONCURRENCY"
	EnvBreakerFailures             = "QB_BREAKER_FAILURES"
	EnvBreakerCooldown             = "QB_BREAKER_COOLDOWN"

	// Execution. The others are only read when it is enabled.
	EnvExecution                  = "QB_EXECUTION"
	EnvExecutionRequireRLS        = "QB_EXECUTION_REQUIRE_RLS"
	EnvExecutionTimeout           = "QB_EXECUTION_TIMEOUT"
	EnvExecutionStatementTimeout  = "QB_EXECUTION_STATEMENT_TIMEOUT"
	EnvExecutionLockTimeout       = "QB_EXECUTION_LOCK_TIMEOUT"
	EnvExecutionConcurrency       = "QB_EXECUTION_CONCURRENCY"
	EnvExecutionTenantConcurrency = "QB_EXECUTION_TENANT_CONCURRENCY"
	EnvExecutionMaxPools          = "QB_EXECUTION_MAX_POOLS"
	EnvExecutionMaxRows           = "QB_EXECUTION_MAX_ROWS"
	EnvExecutionMaxBytes          = "QB_EXECUTION_MAX_BYTES"

	// Analysis (the agent). The others are only read when it is enabled.
	EnvAgent             = "QB_AGENT"
	EnvAgentSendRows     = "QB_AGENT_SEND_ROWS"
	EnvAgentMaxSteps     = "QB_AGENT_MAX_STEPS"
	EnvAgentMaxToolCalls = "QB_AGENT_MAX_TOOL_CALLS"
	EnvAgentMaxQueries   = "QB_AGENT_MAX_QUERIES"
	EnvAgentMaxRows      = "QB_AGENT_MAX_ROWS"
	EnvAgentMaxTokens    = "QB_AGENT_MAX_TOKENS"
	EnvAgentTimeout      = "QB_AGENT_TIMEOUT"

	// Model engine (QB_ENGINE=model).
	EnvLLMProvider       = "QB_LLM_PROVIDER"
	EnvLLMModel          = "QB_LLM_MODEL"
	EnvLLMEffort         = "QB_LLM_EFFORT"
	EnvLLMMaxTokens      = "QB_LLM_MAX_TOKENS"
	EnvLLMAllowExternal  = "QB_LLM_ALLOW_EXTERNAL"
	EnvLLMBaseURL        = "QB_LLM_BASE_URL"
	EnvLLMTimeout        = "QB_LLM_TIMEOUT"
	EnvLLMAttemptTimeout = "QB_LLM_ATTEMPT_TIMEOUT"
	EnvLLMMaxRepairs     = "QB_LLM_MAX_REPAIRS"
	EnvLLMMaxRetries     = "QB_LLM_MAX_RETRIES"
	EnvLLMMaxPromptBytes = "QB_LLM_MAX_PROMPT_BYTES"
	EnvLLMFakeScript     = "QB_LLM_FAKE_SCRIPT"

	// Schema retrieval for the model engine.
	EnvRetrieval                = "QB_RETRIEVAL"
	EnvRetrievalFullSchemaBytes = "QB_RETRIEVAL_FULL_SCHEMA_BYTES"
	EnvRetrievalMaxResources    = "QB_RETRIEVAL_MAX_RESOURCES"

	// Embeddings for the search index.
	EnvEmbedProvider       = "QB_EMBED_PROVIDER"
	EnvEmbedModel          = "QB_EMBED_MODEL"
	EnvEmbedDimensions     = "QB_EMBED_DIMENSIONS"
	EnvEmbedBaseURL        = "QB_EMBED_BASE_URL"
	EnvEmbedAPIKey         = "QB_EMBED_API_KEY"
	EnvEmbedAllowExternal  = "QB_EMBED_ALLOW_EXTERNAL"
	EnvEmbedQueryTimeout   = "QB_EMBED_QUERY_TIMEOUT"
	EnvEmbedRefreshTimeout = "QB_EMBED_REFRESH_TIMEOUT"
)

// Model providers (QB_LLM_PROVIDER).
const (
	LLMProviderAnthropic = "anthropic"
	LLMProviderFake      = "fake"
)

// Embedding providers (QB_EMBED_PROVIDER).
const (
	EmbedProviderNone   = "none"
	EmbedProviderLocal  = "local"
	EmbedProviderOpenAI = "openai"
)

// Engine names (mirrors package query; duplicated to keep config dependency-free).
const (
	EngineUnavailable = "unavailable"
	EngineFake        = "fake"
	EngineModel       = "model"
)

// Defaults. The HTTP listener binds to loopback unless explicitly overridden.
const (
	DefaultHTTPAddr             = "127.0.0.1:8080"
	DefaultLogLevel             = "info"
	DefaultShutdownTimeout      = 10 * time.Second
	DefaultReadinessTimeout     = 2 * time.Second
	DefaultReadHeaderTimeout    = 5 * time.Second
	DefaultIntrospectionTimeout = 30 * time.Second
	DefaultMetadataTimeout      = 5 * time.Second
	DefaultMetadataMaxConns     = 4
	maxTimeout                  = 5 * time.Minute

	DefaultRateLimit                   = 600
	DefaultGenerationRateLimit         = 60
	DefaultGenerationConcurrency       = 32
	DefaultGenerationTenantConcurrency = 8
	DefaultBreakerFailures             = 5
	DefaultBreakerCooldown             = 30 * time.Second

	DefaultLLMModel          = "claude-opus-5-5"
	DefaultLLMEffort         = "medium"
	DefaultLLMMaxTokens      = 16000
	DefaultLLMTimeout        = 60 * time.Second
	DefaultLLMAttemptTimeout = 45 * time.Second
	DefaultLLMMaxRepairs     = 2
	DefaultLLMMaxRetries     = 2
	DefaultLLMMaxPromptBytes = 256 << 10

	DefaultRetrieval                = "auto"
	DefaultRetrievalFullSchemaBytes = 64 << 10
	DefaultRetrievalMaxResources    = 8
	DefaultEmbedQueryTimeout        = 3 * time.Second
	DefaultEmbedRefreshTimeout      = 2 * time.Minute
	maxEmbedDimensions              = 4096

	DefaultExecutionTimeout           = 20 * time.Second
	DefaultExecutionStatementTimeout  = 15 * time.Second
	DefaultExecutionLockTimeout       = 2 * time.Second
	DefaultExecutionConcurrency       = 16
	DefaultExecutionTenantConcurrency = 4
	DefaultExecutionMaxPools          = 32
	// DefaultExecutionMaxRows is the largest limit of qb.ir/v1, so by default
	// only the byte cap truncates.
	DefaultExecutionMaxRows  = 1000
	DefaultExecutionMaxBytes = 2 << 20

	DefaultAgentMaxSteps     = 12
	DefaultAgentMaxToolCalls = 24
	DefaultAgentMaxQueries   = 6
	DefaultAgentMaxRows      = 200
	DefaultAgentMaxTokens    = 200_000
	DefaultAgentTimeout      = 2 * time.Minute
)

// ErrInvalid is the sentinel wrapped by every configuration validation error.
var ErrInvalid = errors.New("invalid configuration")

// FieldError describes a single invalid configuration value. It never
// includes the raw value, because values such as DSNs may contain secrets.
type FieldError struct {
	Key    string
	Reason string
}

func (e *FieldError) Error() string { return fmt.Sprintf("%s: %s", e.Key, e.Reason) }

// Unwrap lets callers match any field error with errors.Is(err, ErrInvalid).
func (e *FieldError) Unwrap() error { return ErrInvalid }

// Config is the validated gateway configuration.
type Config struct {
	HTTPAddr          string
	MetadataDSN       string // empty means "not configured"; readiness then fails closed
	LogLevel          string
	ShutdownTimeout   time.Duration
	ReadinessTimeout  time.Duration
	ReadHeaderTimeout time.Duration
	APIKeysFile       string // empty: no keys, every /v1 request is rejected
	Engine            string
	// CredentialsDir holds file: credentials (optional, absolute path). env:
	// references work without it.
	CredentialsDir       string
	IntrospectionTimeout time.Duration
	// RequirePolicy refuses queries on datasources without an access policy.
	RequirePolicy bool
	// LLM configures the model engine; only read when Engine is model.
	LLM LLMConfig
	// Embed configures the search index.
	Embed EmbedConfig
	// Execution configures running queries; all zero when disabled.
	Execution ExecutionConfig
	// Agent configures analyses; all zero when disabled.
	Agent AgentConfig
	// MetadataTimeout bounds each use of the metadata store, and
	// MetadataMaxConns its connections.
	MetadataTimeout  time.Duration
	MetadataMaxConns int
	// Telemetry exports traces and metrics over OTLP.
	Telemetry bool
	Limits    LimitsConfig
}

// AgentConfig switches analyses on and bounds each of them.
type AgentConfig struct {
	Enabled bool
	// SendRows is the operator's explicit approval to send row values to a
	// model provider or embedding server that is not on this host.
	SendRows                                               bool
	MaxSteps, MaxToolCalls, MaxQueries, MaxRows, MaxTokens int
	Timeout                                                time.Duration
}

// LimitsConfig bounds what one tenant and all tenants can use of this
// process, and when it stops calling a failing provider.
type LimitsConfig struct {
	// RateLimit and GenerationRateLimit are requests and generations per
	// tenant and minute; 0 is no limit.
	RateLimit, GenerationRateLimit int
	// GenerationConcurrency bounds generations at once, in total and per
	// tenant.
	GenerationConcurrency, GenerationTenantConcurrency int
	// BreakerFailures consecutive failures stop calls to a provider for
	// BreakerCooldown; 0 is never.
	BreakerFailures int
	BreakerCooldown time.Duration
}

// ExecutionConfig switches query execution on and bounds it.
type ExecutionConfig struct {
	Enabled bool
	// RequireRLS refuses database roles that row-level security does not
	// restrict to one tenant.
	RequireRLS bool
	// Timeout bounds a whole execution, connecting included.
	Timeout, StatementTimeout, LockTimeout time.Duration
	// Concurrency and TenantConcurrency bound queries running at once, and
	// TenantConcurrency also the connections of each pool.
	Concurrency, TenantConcurrency int
	// MaxPools bounds the credentials with open connections.
	MaxPools int
	// MaxRows and MaxBytes truncate results.
	MaxRows, MaxBytes int
}

// EmbedConfig configures the embedding provider.
type EmbedConfig struct {
	Provider   string
	Model      string
	Dimensions int
	BaseURL    string
	APIKey     string // secret: never logged
	// External is true when BaseURL is not a loopback address. It needs the
	// operator's explicit approval (QB_EMBED_ALLOW_EXTERNAL), because schema
	// metadata, vocabulary and questions are sent there.
	External       bool
	QueryTimeout   time.Duration
	RefreshTimeout time.Duration
}

// LLMConfig configures the model engine and its provider. Provider
// credentials are not configuration: the Anthropic SDK reads
// ANTHROPIC_API_KEY (or an `ant auth login` profile) itself.
type LLMConfig struct {
	Provider string
	Model    string
	Effort   string
	// AllowExternal is the operator's explicit approval to send effective
	// schemas and end-user questions to an external provider.
	AllowExternal  bool
	BaseURL        string
	MaxTokens      int
	Timeout        time.Duration
	AttemptTimeout time.Duration
	MaxRepairs     int
	MaxRetries     int
	MaxPromptBytes int
	FakeScript     string

	Retrieval                string // auto, always or off
	RetrievalFullSchemaBytes int
	RetrievalMaxResources    int
}

// Lookup abstracts os.LookupEnv so tests can inject environments.
type Lookup func(key string) (string, bool)

// Load builds a Config from lookup, applying defaults and validating values.
// All field errors are joined so operators see every problem at once.
func Load(lookup Lookup) (Config, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}

	var errs []error
	cfg := Config{
		HTTPAddr:       get(EnvHTTPAddr, DefaultHTTPAddr),
		MetadataDSN:    get(EnvMetadataDSN, ""),
		LogLevel:       strings.ToLower(get(EnvLogLevel, DefaultLogLevel)),
		APIKeysFile:    get(EnvAPIKeysFile, ""),
		Engine:         strings.ToLower(get(EnvEngine, EngineUnavailable)),
		CredentialsDir: get(EnvCredentialsDir, ""),
	}

	if cfg.CredentialsDir != "" && !filepath.IsAbs(cfg.CredentialsDir) {
		errs = append(errs, &FieldError{EnvCredentialsDir, "must be an absolute path"})
	}

	var err error
	if cfg.RequirePolicy, err = parseBool(get(EnvRequirePolicy, "false")); err != nil {
		errs = append(errs, &FieldError{EnvRequirePolicy, err.Error()})
	}

	switch cfg.Engine {
	case EngineUnavailable, EngineFake:
	case EngineModel:
		var llmErrs []error
		cfg.LLM, llmErrs = loadLLM(get)
		errs = append(errs, llmErrs...)
	default:
		errs = append(errs, &FieldError{EnvEngine, "must be unavailable, fake or model"})
	}

	var embedErrs []error
	cfg.Embed, embedErrs = loadEmbed(get)
	errs = append(errs, embedErrs...)

	switch strings.ToLower(get(EnvExecution, "disabled")) {
	case "disabled":
	case "enabled":
		var execErrs []error
		cfg.Execution, execErrs = loadExecution(get)
		errs = append(errs, execErrs...)
		if cfg.MetadataDSN == "" {
			errs = append(errs, &FieldError{EnvExecution, "needs " + EnvMetadataDSN + ": every execution is recorded there"})
		}
	default:
		errs = append(errs, &FieldError{EnvExecution, "must be disabled or enabled"})
	}

	switch strings.ToLower(get(EnvAgent, "disabled")) {
	case "disabled":
	case "enabled":
		var agentErrs []error
		cfg.Agent, agentErrs = loadAgent(get)
		errs = append(errs, agentErrs...)
		if cfg.Engine != EngineModel || !cfg.Execution.Enabled {
			errs = append(errs, &FieldError{EnvAgent, "needs " + EnvEngine + "=model and " + EnvExecution + "=enabled"})
		}
	default:
		errs = append(errs, &FieldError{EnvAgent, "must be disabled or enabled"})
	}

	if _, port, err := net.SplitHostPort(cfg.HTTPAddr); err != nil {
		errs = append(errs, &FieldError{EnvHTTPAddr, "must be host:port"})
	} else if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		errs = append(errs, &FieldError{EnvHTTPAddr, "port must be 0-65535"})
	}

	if cfg.MetadataDSN != "" {
		if err := validateDSN(cfg.MetadataDSN); err != nil {
			errs = append(errs, &FieldError{EnvMetadataDSN, err.Error()})
		}
	}

	switch cfg.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, &FieldError{EnvLogLevel, "must be one of debug, info, warn, error"})
	}

	errs = append(errs, loadDurations(get, []durationSetting{
		{EnvShutdownTimeout, DefaultShutdownTimeout, &cfg.ShutdownTimeout},
		{EnvReadinessTimeout, DefaultReadinessTimeout, &cfg.ReadinessTimeout},
		{EnvReadHeaderTimeout, DefaultReadHeaderTimeout, &cfg.ReadHeaderTimeout},
		{EnvIntrospectTimeout, DefaultIntrospectionTimeout, &cfg.IntrospectionTimeout},
		{EnvMetadataTimeout, DefaultMetadataTimeout, &cfg.MetadataTimeout},
		{EnvBreakerCooldown, DefaultBreakerCooldown, &cfg.Limits.BreakerCooldown},
	})...)
	errs = append(errs, loadInts(get, []intSetting{
		{EnvMetadataMaxConns, DefaultMetadataMaxConns, 1, 1000, &cfg.MetadataMaxConns},
		{EnvRateLimit, DefaultRateLimit, 0, 1_000_000, &cfg.Limits.RateLimit},
		{EnvGenerationRateLimit, DefaultGenerationRateLimit, 0, 1_000_000, &cfg.Limits.GenerationRateLimit},
		{EnvGenerationConcurrency, DefaultGenerationConcurrency, 1, 10_000, &cfg.Limits.GenerationConcurrency},
		{EnvGenerationTenantConcurrency, DefaultGenerationTenantConcurrency, 1, 10_000, &cfg.Limits.GenerationTenantConcurrency},
		{EnvBreakerFailures, DefaultBreakerFailures, 0, 1000, &cfg.Limits.BreakerFailures},
	})...)
	if cfg.Limits.GenerationTenantConcurrency > cfg.Limits.GenerationConcurrency {
		errs = append(errs, &FieldError{EnvGenerationTenantConcurrency, "must not exceed " + EnvGenerationConcurrency})
	}
	switch strings.ToLower(get(EnvTelemetry, "disabled")) {
	case "disabled":
	case "otlp":
		cfg.Telemetry = true
	default:
		errs = append(errs, &FieldError{EnvTelemetry, "must be disabled or otlp"})
	}

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

func loadLLM(get func(key, def string) string) (LLMConfig, []error) {
	var errs []error
	c := LLMConfig{
		Provider:   strings.ToLower(get(EnvLLMProvider, "")),
		Model:      get(EnvLLMModel, DefaultLLMModel),
		Effort:     strings.ToLower(get(EnvLLMEffort, DefaultLLMEffort)),
		BaseURL:    get(EnvLLMBaseURL, ""),
		FakeScript: get(EnvLLMFakeScript, ""),
		Retrieval:  strings.ToLower(get(EnvRetrieval, DefaultRetrieval)),
	}
	switch c.Retrieval {
	case "auto", "always", "off":
	default:
		errs = append(errs, &FieldError{EnvRetrieval, "must be auto, always or off"})
	}
	var err error
	if c.AllowExternal, err = parseBool(get(EnvLLMAllowExternal, "false")); err != nil {
		errs = append(errs, &FieldError{EnvLLMAllowExternal, err.Error()})
	}
	switch c.Provider {
	case LLMProviderAnthropic:
		if !c.AllowExternal {
			errs = append(errs, &FieldError{EnvLLMAllowExternal,
				"must be true to use the anthropic provider: effective schemas and end-user questions are sent to Anthropic"})
		}
	case LLMProviderFake:
		if c.FakeScript == "" || !filepath.IsAbs(c.FakeScript) {
			errs = append(errs, &FieldError{EnvLLMFakeScript, "an absolute path is required for the fake provider"})
		}
	case "":
		errs = append(errs, &FieldError{EnvLLMProvider, "is required when QB_ENGINE=model (anthropic or fake)"})
	default:
		errs = append(errs, &FieldError{EnvLLMProvider, "must be anthropic or fake"})
	}
	if !validModelID(c.Model) {
		errs = append(errs, &FieldError{EnvLLMModel, "must be 1-100 characters of letters, digits, '.', '-', '_', ':' or '@'"})
	}
	switch c.Effort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		errs = append(errs, &FieldError{EnvLLMEffort, "must be low, medium, high, xhigh or max"})
	}
	if c.BaseURL != "" {
		if err := validateBaseURL(c.BaseURL); err != nil {
			errs = append(errs, &FieldError{EnvLLMBaseURL, err.Error()})
		}
	}
	errs = append(errs, loadInts(get, []intSetting{
		{EnvLLMMaxTokens, DefaultLLMMaxTokens, 256, 128000, &c.MaxTokens},
		{EnvLLMMaxRepairs, DefaultLLMMaxRepairs, 0, 5, &c.MaxRepairs},
		{EnvLLMMaxRetries, DefaultLLMMaxRetries, 0, 5, &c.MaxRetries},
		{EnvLLMMaxPromptBytes, DefaultLLMMaxPromptBytes, 16 << 10, 4 << 20, &c.MaxPromptBytes},
		{EnvRetrievalFullSchemaBytes, DefaultRetrievalFullSchemaBytes, 1, 4 << 20, &c.RetrievalFullSchemaBytes},
		{EnvRetrievalMaxResources, DefaultRetrievalMaxResources, 1, 100, &c.RetrievalMaxResources},
	})...)
	errs = append(errs, loadDurations(get, []durationSetting{
		{EnvLLMTimeout, DefaultLLMTimeout, &c.Timeout},
		{EnvLLMAttemptTimeout, DefaultLLMAttemptTimeout, &c.AttemptTimeout},
	})...)
	if c.AttemptTimeout > c.Timeout {
		errs = append(errs, &FieldError{EnvLLMAttemptTimeout, "must not exceed " + EnvLLMTimeout})
	}
	return c, errs
}

func loadExecution(get func(key, def string) string) (ExecutionConfig, []error) {
	c := ExecutionConfig{Enabled: true}
	var errs []error
	var err error
	if c.RequireRLS, err = parseBool(get(EnvExecutionRequireRLS, "false")); err != nil {
		errs = append(errs, &FieldError{EnvExecutionRequireRLS, err.Error()})
	}
	errs = append(errs, loadDurations(get, []durationSetting{
		{EnvExecutionTimeout, DefaultExecutionTimeout, &c.Timeout},
		{EnvExecutionStatementTimeout, DefaultExecutionStatementTimeout, &c.StatementTimeout},
		{EnvExecutionLockTimeout, DefaultExecutionLockTimeout, &c.LockTimeout},
	})...)
	errs = append(errs, loadInts(get, []intSetting{
		{EnvExecutionConcurrency, DefaultExecutionConcurrency, 1, 1000, &c.Concurrency},
		{EnvExecutionTenantConcurrency, DefaultExecutionTenantConcurrency, 1, 1000, &c.TenantConcurrency},
		{EnvExecutionMaxPools, DefaultExecutionMaxPools, 1, 1000, &c.MaxPools},
		{EnvExecutionMaxRows, DefaultExecutionMaxRows, 1, 1000, &c.MaxRows},
		// The SDK accepts responses of up to 8 MiB.
		{EnvExecutionMaxBytes, DefaultExecutionMaxBytes, 1 << 10, 6 << 20, &c.MaxBytes},
	})...)
	if len(errs) > 0 {
		return c, errs
	}
	// PostgreSQL counts milliseconds, and 0 would mean no limit.
	for key, d := range map[string]time.Duration{EnvExecutionStatementTimeout: c.StatementTimeout, EnvExecutionLockTimeout: c.LockTimeout} {
		if d < time.Millisecond || d > c.Timeout {
			errs = append(errs, &FieldError{key, "must be at least 1ms and not exceed " + EnvExecutionTimeout})
		}
	}
	if c.TenantConcurrency > c.Concurrency {
		errs = append(errs, &FieldError{EnvExecutionTenantConcurrency, "must not exceed " + EnvExecutionConcurrency})
	}
	return c, errs
}

func loadAgent(get func(key, def string) string) (AgentConfig, []error) {
	c := AgentConfig{Enabled: true}
	var errs []error
	var err error
	if c.SendRows, err = parseBool(get(EnvAgentSendRows, "false")); err != nil {
		errs = append(errs, &FieldError{EnvAgentSendRows, err.Error()})
	}
	errs = append(errs, loadInts(get, []intSetting{
		{EnvAgentMaxSteps, DefaultAgentMaxSteps, 1, 100, &c.MaxSteps},
		{EnvAgentMaxToolCalls, DefaultAgentMaxToolCalls, 1, 200, &c.MaxToolCalls},
		{EnvAgentMaxQueries, DefaultAgentMaxQueries, 1, 50, &c.MaxQueries},
		{EnvAgentMaxRows, DefaultAgentMaxRows, 1, 1000, &c.MaxRows},
		{EnvAgentMaxTokens, DefaultAgentMaxTokens, 1000, 5_000_000, &c.MaxTokens},
	})...)
	return c, append(errs, loadDurations(get, []durationSetting{{EnvAgentTimeout, DefaultAgentTimeout, &c.Timeout}})...)
}

type intSetting struct {
	key           string
	def, min, max int
	dst           *int
}

func loadInts(get func(key, def string) string, settings []intSetting) []error {
	var errs []error
	for _, n := range settings {
		raw := get(n.key, "")
		if raw == "" {
			*n.dst = n.def
			continue
		}
		v, err := strconv.Atoi(raw)
		if err != nil || v < n.min || v > n.max {
			errs = append(errs, &FieldError{n.key, fmt.Sprintf("must be an integer between %d and %d", n.min, n.max)})
			continue
		}
		*n.dst = v
	}
	return errs
}

type durationSetting struct {
	key string
	def time.Duration
	dst *time.Duration
}

func loadDurations(get func(key, def string) string, settings []durationSetting) []error {
	var errs []error
	for _, d := range settings {
		raw := get(d.key, "")
		if raw == "" {
			*d.dst = d.def
			continue
		}
		v, err := time.ParseDuration(raw)
		if err != nil || v <= 0 || v > maxTimeout {
			errs = append(errs, &FieldError{d.key, "must be a positive duration no greater than 5m"})
			continue
		}
		*d.dst = v
	}
	return errs
}

func parseBool(raw string) (bool, error) {
	switch strings.ToLower(raw) {
	case "true", "1", "yes":
		return true, nil
	case "false", "0", "no":
		return false, nil
	}
	return false, errors.New("must be true or false")
}

func loadEmbed(get func(key, def string) string) (EmbedConfig, []error) {
	c := EmbedConfig{Provider: strings.ToLower(get(EnvEmbedProvider, EmbedProviderNone))}
	errs := loadDurations(get, []durationSetting{
		{EnvEmbedQueryTimeout, DefaultEmbedQueryTimeout, &c.QueryTimeout},
		{EnvEmbedRefreshTimeout, DefaultEmbedRefreshTimeout, &c.RefreshTimeout},
	})
	allow, err := parseBool(get(EnvEmbedAllowExternal, "false"))
	if err != nil {
		errs = append(errs, &FieldError{EnvEmbedAllowExternal, err.Error()})
	}
	switch c.Provider {
	case EmbedProviderNone, EmbedProviderLocal:
		return c, errs
	case EmbedProviderOpenAI:
	default:
		return c, append(errs, &FieldError{EnvEmbedProvider, "must be none, local or openai"})
	}
	c.Model, c.BaseURL, c.APIKey = get(EnvEmbedModel, ""), get(EnvEmbedBaseURL, ""), get(EnvEmbedAPIKey, "")
	if !validEmbedModel(c.Model) {
		errs = append(errs, &FieldError{EnvEmbedModel, "is required: 1-100 characters of letters, digits, '.', '-', '_', ':', '@' or '/'"})
	}
	if c.Dimensions, err = strconv.Atoi(get(EnvEmbedDimensions, "")); err != nil || c.Dimensions < 1 || c.Dimensions > maxEmbedDimensions {
		errs = append(errs, &FieldError{EnvEmbedDimensions,
			fmt.Sprintf("is required: the model's vector size, an integer between 1 and %d", maxEmbedDimensions)})
	}
	if strings.ContainsFunc(c.APIKey, func(r rune) bool { return r <= ' ' || r > '~' }) {
		errs = append(errs, &FieldError{EnvEmbedAPIKey, "must be printable ASCII without spaces"})
	}
	if c.BaseURL == "" {
		return c, append(errs, &FieldError{EnvEmbedBaseURL, "is required, e.g. http://127.0.0.1:11434/v1"})
	}
	if err := validateBaseURL(c.BaseURL); err != nil {
		return c, append(errs, &FieldError{EnvEmbedBaseURL, err.Error()})
	}
	u, _ := url.Parse(c.BaseURL) // validated above
	c.External = !isLoopback(u.Hostname())
	if c.External && !allow {
		errs = append(errs, &FieldError{EnvEmbedAllowExternal,
			"must be true for an embedding server that is not on this host: schema metadata, vocabulary and end-user questions are sent to it"})
	}
	return c, errs
}

// validEmbedModel also accepts "/", as in Hugging Face model names.
func validEmbedModel(s string) bool { return s != "" && validModelID(strings.ReplaceAll(s, "/", "-")) }

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
}

func validModelID(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(".-_:@", r)) {
			return false
		}
	}
	return true
}

// validateBaseURL accepts https URLs, and http only for loopback hosts
// (local test doubles), so prompts never travel in clear text.
func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("must be an http(s) URL without credentials, query or fragment")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopback(u.Hostname()) {
			return nil
		}
		return errors.New("http is only allowed for loopback hosts; use https")
	}
	return errors.New("scheme must be https")
}

// validateDSN accepts postgres:// or postgresql:// URLs only. Keyword/value
// DSNs are rejected to keep redaction and validation unambiguous.
func validateDSN(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		return errors.New("must be a valid postgres:// URL")
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return errors.New("scheme must be postgres or postgresql")
	}
	if u.Host == "" {
		return errors.New("host is required")
	}
	return nil
}

// RedactDSN returns a DSN safe for logs: the password and all query
// parameters (which may carry passwords or key paths) are removed.
func RedactDSN(dsn string) string {
	if dsn == "" {
		return ""
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return "[unparseable]"
	}
	if u.User != nil {
		if _, has := u.User.Password(); has {
			u.User = url.UserPassword(u.User.Username(), "REDACTED")
		}
	}
	if u.RawQuery != "" {
		u.RawQuery = "REDACTED"
	}
	u.Fragment = ""
	return u.String()
}
