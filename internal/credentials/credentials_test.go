package credentials

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckNamespace(t *testing.T) {
	ok := map[string][]string{
		"alpha_outfitters": {"env:QB_DSN_ALPHA_OUTFITTERS__SHOP", "env:QB_DSN_ALPHA_OUTFITTERS__SHOP_RO_2",
			"file:alpha_outfitters/shop", "file:alpha_outfitters/shop-ro_2"},
		"abc_": {"env:QB_DSN_ABC___X"},
	}
	for tenant, refs := range ok {
		for _, ref := range refs {
			if err := Check(tenant, ref); err != nil {
				t.Errorf("%s %s: %v", tenant, ref, err)
			}
		}
	}
	bad := map[string]string{
		"gateway config":         "env:QB_METADATA_DATABASE_URL",
		"other tenant env":       "env:QB_DSN_BETA_BOOKS__SHOP",
		"prefix of other tenant": "env:QB_DSN_ALPHA__OUTFITTERS__SHOP",
		"double underscore name": "env:QB_DSN_ALPHA_OUTFITTERS__A__B",
		"leading underscore":     "env:QB_DSN_ALPHA_OUTFITTERS___SHOP",
		"trailing underscore":    "env:QB_DSN_ALPHA_OUTFITTERS__SHOP_",
		"lowercase name":         "env:QB_DSN_ALPHA_OUTFITTERS__shop",
		"empty name":             "env:QB_DSN_ALPHA_OUTFITTERS__",
		"absolute file":          "file:/etc/passwd",
		"other tenant file":      "file:beta_books/shop",
		"traversal":              "file:alpha_outfitters/../beta_books/shop",
		"nested file":            "file:alpha_outfitters/a/b",
		"dot file":               "file:alpha_outfitters/.env",
		"unknown scheme":         "postgres://u:p@h/db",
		"no scheme":              "QB_DSN_ALPHA_OUTFITTERS__SHOP",
	}
	for name, ref := range bad {
		if err := Check("alpha_outfitters", ref); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("%s (%s): got %v", name, ref, err)
		}
	}
	// A tenant whose ID is a prefix of another cannot reach its refs.
	if err := Check("abc", "env:QB_DSN_ABC_D__X"); !errors.Is(err, ErrInvalidRef) {
		t.Errorf("prefix tenant: %v", err)
	}
	if err := Check("abc", "env:QB_DSN_ABC___X"); !errors.Is(err, ErrInvalidRef) {
		t.Errorf("tenant abc reached tenant abc_'s ref: %v", err)
	}
	if err := Check("alpha_outfitters", "vault:kv/shop"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("vault: %v", err)
	}
}

func TestResolveEnv(t *testing.T) {
	env := map[string]string{"QB_DSN_ALPHA_OUTFITTERS__SHOP": "  postgres://u:p@h/db  ", "QB_DSN_ALPHA_OUTFITTERS__EMPTY": " ",
		"QB_DSN_ALPHA_OUTFITTERS__BIG": strings.Repeat("x", MaxSecretBytes+1)}
	r := Resolver{LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }}
	if got, err := r.Resolve("alpha_outfitters", "env:QB_DSN_ALPHA_OUTFITTERS__SHOP"); err != nil || got != "postgres://u:p@h/db" {
		t.Fatalf("resolve: %q %v", got, err)
	}
	for _, ref := range []string{"env:QB_DSN_ALPHA_OUTFITTERS__MISSING", "env:QB_DSN_ALPHA_OUTFITTERS__EMPTY", "env:QB_DSN_ALPHA_OUTFITTERS__BIG"} {
		if _, err := r.Resolve("alpha_outfitters", ref); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", ref, err)
		}
	}
	// Re-checked on use: a stored ref of another tenant is refused.
	if _, err := r.Resolve("beta_books", "env:QB_DSN_ALPHA_OUTFITTERS__SHOP"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("cross-tenant resolve: %v", err)
	}
}

func TestResolveFileConfinedToDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "creds")
	if err := os.MkdirAll(filepath.Join(dir, "alpha_outfitters"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alpha_outfitters", "shop"), []byte("postgres://x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("secret-outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "alpha_outfitters", "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "alpha_outfitters", "adir"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := Resolver{Dir: dir}
	if got, err := r.Resolve("alpha_outfitters", "file:alpha_outfitters/shop"); err != nil || got != "postgres://x" {
		t.Fatalf("resolve: %q %v", got, err)
	}
	for _, ref := range []string{"file:alpha_outfitters/escape", "file:alpha_outfitters/missing", "file:alpha_outfitters/adir"} {
		if got, err := r.Resolve("alpha_outfitters", ref); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %q %v", ref, got, err)
		}
	}
	if _, err := (Resolver{}).Resolve("alpha_outfitters", "file:alpha_outfitters/shop"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no dir configured: %v", err)
	}
}
