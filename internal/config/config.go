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
)

// Model providers (QB_LLM_PROVIDER).
const (
	LLMProviderAnthropic = "anthropic"
	LLMProviderFake      = "fake"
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
	maxTimeout                  = 5 * time.Minute

	DefaultLLMModel          = "claude-opus-5-5"
	DefaultLLMEffort         = "medium"
	DefaultLLMMaxTokens      = 16000
	DefaultLLMTimeout        = 60 * time.Second
	DefaultLLMAttemptTimeout = 45 * time.Second
	DefaultLLMMaxRepairs     = 2
	DefaultLLMMaxRetries     = 2
	DefaultLLMMaxPromptBytes = 256 << 10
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
	// CredentialsDir holds file: introspection credentials (optional,
	// absolute path). env: references work without it.
	CredentialsDir       string
	IntrospectionTimeout time.Duration
	// LLM configures the model engine; only read when Engine is model.
	LLM LLMConfig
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

	switch cfg.Engine {
	case EngineUnavailable, EngineFake:
	case EngineModel:
		var llmErrs []error
		cfg.LLM, llmErrs = loadLLM(get)
		errs = append(errs, llmErrs...)
	default:
		errs = append(errs, &FieldError{EnvEngine, "must be unavailable, fake or model"})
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

	durations := []struct {
		key string
		def time.Duration
		dst *time.Duration
	}{
		{EnvShutdownTimeout, DefaultShutdownTimeout, &cfg.ShutdownTimeout},
		{EnvReadinessTimeout, DefaultReadinessTimeout, &cfg.ReadinessTimeout},
		{EnvReadHeaderTimeout, DefaultReadHeaderTimeout, &cfg.ReadHeaderTimeout},
		{EnvIntrospectTimeout, DefaultIntrospectionTimeout, &cfg.IntrospectionTimeout},
	}
	for _, d := range durations {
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
	}
	switch strings.ToLower(get(EnvLLMAllowExternal, "false")) {
	case "true", "1", "yes":
		c.AllowExternal = true
	case "false", "0", "no":
	default:
		errs = append(errs, &FieldError{EnvLLMAllowExternal, "must be true or false"})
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
	ints := []struct {
		key           string
		def, min, max int
		dst           *int
	}{
		{EnvLLMMaxTokens, DefaultLLMMaxTokens, 256, 128000, &c.MaxTokens},
		{EnvLLMMaxRepairs, DefaultLLMMaxRepairs, 0, 5, &c.MaxRepairs},
		{EnvLLMMaxRetries, DefaultLLMMaxRetries, 0, 5, &c.MaxRetries},
		{EnvLLMMaxPromptBytes, DefaultLLMMaxPromptBytes, 16 << 10, 4 << 20, &c.MaxPromptBytes},
	}
	for _, n := range ints {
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
	durs := []struct {
		key string
		def time.Duration
		dst *time.Duration
	}{
		{EnvLLMTimeout, DefaultLLMTimeout, &c.Timeout},
		{EnvLLMAttemptTimeout, DefaultLLMAttemptTimeout, &c.AttemptTimeout},
	}
	for _, d := range durs {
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
	if c.AttemptTimeout > c.Timeout {
		errs = append(errs, &FieldError{EnvLLMAttemptTimeout, "must not exceed " + EnvLLMTimeout})
	}
	return c, errs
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
		if h := u.Hostname(); h == "localhost" || net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback() {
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
