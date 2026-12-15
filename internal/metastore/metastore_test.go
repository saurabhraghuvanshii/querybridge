package metastore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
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

func TestEmbeddedMigrationsValid(t *testing.T) {
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 || ms[0].Version != 1 || ms[0].Checksum == "" || ms[0].SQL == "" {
		t.Fatalf("unexpected migrations: %+v", ms)
	}
}

func TestLoadMigrationsRejectsBadSets(t *testing.T) {
	tests := map[string]fstest.MapFS{
		"gap":      {"migrations/0001_a.sql": {Data: []byte("x")}, "migrations/0003_c.sql": {Data: []byte("x")}},
		"bad name": {"migrations/1_a.sql": {Data: []byte("x")}},
		"no dir":   {},
	}
	for name, fsys := range tests {
		if _, err := loadMigrations(fsys); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestVerifyApplied(t *testing.T) {
	ms := []Migration{{Version: 1, Checksum: "aa"}, {Version: 2, Checksum: "bb"}}
	if err := verifyApplied(map[int]string{1: "aa"}, ms); err != nil {
		t.Fatalf("subset should verify: %v", err)
	}
	if err := verifyApplied(map[int]string{1: "zz"}, ms); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("got %v", err)
	}
	if err := verifyApplied(map[int]string{3: "cc"}, ms); !errors.Is(err, ErrUnknownMigration) {
		t.Fatalf("got %v", err)
	}
}
