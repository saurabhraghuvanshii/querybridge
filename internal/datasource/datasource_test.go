package datasource

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
)

func ptr(s string) *string { return &s }

func TestCreateRequestValidate(t *testing.T) {
	tests := []struct {
		name      string
		req       CreateRequest
		execOK    bool
		wantCode  apierror.Code
		wantField string
	}{
		{"defaults to generation_only", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL}, false, "", ""},
		{"bad name", CreateRequest{Name: "Shop DB", Kind: KindPostgreSQL}, false, apierror.CodeInvalidRequest, "name"},
		{"bad kind", CreateRequest{Name: "shop_db", Kind: "mysql"}, false, apierror.CodeInvalidRequest, "kind"},
		{"bad mode", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: "admin"}, false, apierror.CodeInvalidRequest, "mode"},
		{"credential with generation_only", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, CredentialRef: ptr("env:X")}, false, apierror.CodeInvalidRequest, "credential_ref"},
		{"execution missing credential", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution}, true, apierror.CodeInvalidRequest, "credential_ref"},
		{"raw DSN rejected as credential_ref", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution,
			CredentialRef: ptr("postgres://u:secret@db/x")}, true, apierror.CodeInvalidRequest, "credential_ref"},
		{"execution disabled", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("env:SHOP_DSN")}, false, apierror.CodeExecutionDisabled, ""},
		{"execution enabled ok", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("vault:kv/shop")}, true, "", ""},
		{"long description", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Description: strings.Repeat("é", 501)}, false, apierror.CodeInvalidRequest, "description"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			err := req.Validate(tc.execOK)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("unexpected error %v", err)
				}
				if req.Mode == "" {
					t.Fatal("mode not defaulted")
				}
				return
			}
			if err == nil || err.Code != tc.wantCode {
				t.Fatalf("got %v want %s", err, tc.wantCode)
			}
			if tc.wantField != "" && (len(err.Details) == 0 || err.Details[0].Field != tc.wantField) {
				t.Fatalf("details %+v", err.Details)
			}
			for _, d := range err.Details {
				if strings.Contains(d.Reason, "secret@") {
					t.Fatal("error echoes the rejected value")
				}
			}
		})
	}
}

func TestIDs(t *testing.T) {
	id, err := NewID()
	if err != nil || !ValidID(id) {
		t.Fatalf("id %q err %v", id, err)
	}
	for _, bad := range []string{"", "ds_", "ds_XYZ", "../etc", "ds_" + strings.Repeat("a", 31)} {
		if ValidID(bad) {
			t.Errorf("ValidID(%q) = true", bad)
		}
	}
}

func TestMemoryStoreTenantScoping(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	mk := func(tenant, name string) Datasource {
		id, _ := NewID()
		d, err := s.Create(ctx, Datasource{ID: id, TenantID: tenant, Name: name, Kind: KindPostgreSQL, Mode: ModeGenerationOnly})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	a1 := mk("alpha_outfitters", "one")
	mk("alpha_outfitters", "two")
	mk("alpha_outfitters", "three")
	b1 := mk("beta_books", "one") // same name, different tenant is fine

	if _, err := s.Create(ctx, Datasource{ID: "ds_x", TenantID: "alpha_outfitters", Name: "one"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, err := s.Get(ctx, "beta_books", a1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant get: %v", err)
	}
	if got, err := s.Get(ctx, "beta_books", b1.ID); err != nil || got.Name != "one" {
		t.Fatalf("get: %v", err)
	}

	var all []Datasource
	after := ""
	for {
		items, next, err := s.List(ctx, "alpha_outfitters", ListOptions{Limit: 2, After: after})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, items...)
		if next == "" {
			break
		}
		after = next
	}
	if len(all) != 3 {
		t.Fatalf("paginated list returned %d", len(all))
	}
	for _, d := range all {
		if d.TenantID != "alpha_outfitters" {
			t.Fatal("list leaked another tenant")
		}
	}
}
