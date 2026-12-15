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
)

// Engine names (mirrors package query; duplicated to keep config dependency-free).
const (
	EngineUnavailable = "unavailable"
	EngineFake        = "fake"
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

	if cfg.Engine != EngineUnavailable && cfg.Engine != EngineFake {
		errs = append(errs, &FieldError{EnvEngine, "must be unavailable or fake"})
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
