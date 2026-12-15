package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/config"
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
