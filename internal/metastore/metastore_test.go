package metastore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestOpenRejectsEmptyDSN(t *testing.T) {
	if _, err := Open(context.Background(), ""); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
}

func TestOpenInvalidDSNDoesNotLeak(t *testing.T) {
	_, err := Open(context.Background(), "postgres://u:hunter2@host:notaport/db")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("error leaks password: %v", err)
	}
}

func TestNilStoreCheck(t *testing.T) {
	var s *Store
	if err := s.Check(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
	s.Close() // must not panic
}

func TestNotConfiguredCheck(t *testing.T) {
	c := NotConfiguredCheck{}
	if c.Name() != CheckName || !errors.Is(c.Check(context.Background()), ErrNotConfigured) {
		t.Fatal("NotConfiguredCheck must fail closed")
	}
}

// TestUnreachableFailsWithinDeadline verifies Open is lazy and the probe
// honours the caller's deadline against a port nothing listens on.
func TestUnreachableFailsWithinDeadline(t *testing.T) {
	s, err := Open(context.Background(), "postgres://u:p@127.0.0.1:1/db?connect_timeout=1")
	if err != nil {
		t.Fatalf("Open should be lazy: %v", err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := s.Check(ctx); err == nil {
		t.Fatal("expected probe failure")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("probe exceeded deadline")
	}
}
