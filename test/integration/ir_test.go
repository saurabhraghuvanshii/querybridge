//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func liveCatalog(t *testing.T, snap schema.Snapshot) *ir.Catalog {
	t.Helper()
	e := schema.Merge(snap, schema.Overrides{}, 1, 0)
	return ir.NewCatalog(&e)
}

// TestIRCorpusAgainstLiveSchema validates the IR corpus against a fresh
// introspection of the disposable fixture database (not the golden file the
// unit tests use) and checks the canonical forms are identical.
func TestIRCorpusAgainstLiveSchema(t *testing.T) {
	cat := liveCatalog(t, discover(t, mustEnv(t, envReadonlyDSN), "shop"))
	files, err := filepath.Glob("../../internal/ir/testdata/valid/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("corpus: %v", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		q, res := ir.Check(raw, cat)
		if !res.Valid {
			t.Fatalf("%s invalid against live schema: %+v", file, res.Issues)
		}
		got, _ := ir.Marshal(q)
		want, err := os.ReadFile(filepath.Join("../../internal/ir/testdata/canonical", filepath.Base(file)))
		if err != nil {
			t.Fatal(err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, want); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, compact.Bytes()) {
			t.Fatalf("%s canonical form differs against live schema:\n%s\n%s", file, got, compact.Bytes())
		}
	}
}

// TestIRCannotReferenceWhatTheRoleCannotRead: IR is validated against the
// permission-scoped schema, so a plan cannot name columns, tables or
// relationships the introspecting role cannot read, and the issue does not
// reveal whether they exist.
func TestIRCannotReferenceWhatTheRoleCannotRead(t *testing.T) {
	admin := adminConn(t)
	role := "qb_it_irlimited_" + randSuffix(t)
	pw := "pw_" + randSuffix(t)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP OWNED BY "+role)
		_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	})
	exec(t, admin, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' NOINHERIT", role, pw))
	exec(t, admin, "GRANT CONNECT ON DATABASE shop_fixture TO "+role)
	exec(t, admin, "GRANT USAGE ON SCHEMA shop TO "+role)
	exec(t, admin, "GRANT SELECT (id, tenant_id, status, placed_at) ON shop.orders TO "+role)
	cat := liveCatalog(t, discover(t, withUser(t, mustEnv(t, envAdminDSN), role, pw), "shop"))

	const fk = "shop.orders.orders_tenant_id_customer_id_fkey"
	cases := []struct {
		name, body, path, code string
	}{
		{"readable columns", `"select":[{"field":{"column":"id"}},{"field":{"column":"status"}}],"where":{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"month","amount":-1}}}`, "", ""},
		{"unreadable column", `"select":[{"field":{"column":"total_amount"}}]`, "/select/0/field/column", ir.CodeUnknownColumn},
		{"nonexistent column", `"select":[{"field":{"column":"no_such_column"}}]`, "/select/0/field/column", ir.CodeUnknownColumn},
		{"unreadable column in filter", `"select":[{"field":{"column":"id"}}],"where":{"op":"eq","field":{"column":"currency"},"value":"USD"}`, "/where/field/column", ir.CodeUnknownColumn},
		{"relationship over unreadable key", `"select":[{"field":{"via":[{"relationship":"` + fk + `"}],"column":"email"}}]`, "/select/0/field/via/0/relationship", ir.CodeUnknownRel},
		{"aggregate over unreadable column", `"aggregates":[{"fn":"sum","field":{"column":"total_amount"},"as":"revenue"}]`, "/aggregates/0/field/column", ir.CodeUnknownColumn},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := `{"version":"qb.ir/v1","resource":"shop.orders","limit":10,` + c.body + `}`
			_, res := ir.Check([]byte(raw), cat)
			if c.code == "" {
				if !res.Valid {
					t.Fatalf("expected valid: %+v", res.Issues)
				}
				return
			}
			if res.Valid || len(res.Issues) != 1 || res.Issues[0].Path != c.path || res.Issues[0].Code != c.code {
				t.Fatalf("got %+v, want %s %s", res.Issues, c.path, c.code)
			}
		})
	}
	// An unreadable table is indistinguishable from a missing one.
	for _, resource := range []string{"shop.customers", "shop.no_such_table"} {
		_, res := ir.Check([]byte(`{"version":"qb.ir/v1","resource":"`+resource+`","limit":1,"select":[{"field":{"column":"id"}}]}`), cat)
		if res.Valid || res.Issues[0].Code != ir.CodeUnknownResource {
			t.Fatalf("%s: %+v", resource, res.Issues)
		}
	}
}
