package pgsql

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
)

// FuzzCompile: any document the validator accepts compiles, with or
// without tenant scoping, to well-formed SQL (one SELECT, dense typed
// placeholders, no stray literals or comments), or fails with a typed
// tenant_scope_unavailable / unsafe_join error. It never panics.
func FuzzCompile(f *testing.F) {
	files, _ := filepath.Glob("../ir/testdata/valid/*.json")
	extra, _ := filepath.Glob("testdata/cases/*.json")
	for _, file := range append(files, extra...) {
		raw, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	fx := shop(f)
	f.Fuzz(func(t *testing.T, raw []byte) {
		q, res := ir.Check(raw, fx.cat)
		if !res.Valid {
			return
		}
		for _, tenant := range []*TenantScope{nil, alpha} {
			c, err := Compile(q, fx.sch, Options{Now: fixedNow, Tenant: tenant})
			var ce *Error
			if errors.As(err, &ce) && (ce.Code == CodeTenantScope || ce.Code == CodeUnsafeJoin) {
				continue
			}
			if err != nil {
				t.Fatalf("valid IR failed to compile: %v\n%s", err, raw)
			}
			checkWellFormed(t, c)
		}
	})
}
