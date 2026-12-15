package config

import (
	"errors"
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
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTPAddr != "0.0.0.0:9090" || cfg.LogLevel != "debug" ||
		cfg.ShutdownTimeout != 3*time.Second || cfg.ReadinessTimeout != 500*time.Millisecond ||
		cfg.ReadHeaderTimeout != time.Second || cfg.MetadataDSN == "" ||
		cfg.APIKeysFile != "/etc/qb/keys.json" || cfg.Engine != EngineFake ||
		cfg.CredentialsDir != "/run/secrets/qb" || cfg.IntrospectionTimeout != 45*time.Second {
		t.Fatalf("overrides not applied: %+v", cfg)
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
		{"unknown engine", map[string]string{EnvEngine: "gpt"}, EnvEngine},
		{"relative credentials dir", map[string]string{EnvCredentialsDir: "creds"}, EnvCredentialsDir},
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
