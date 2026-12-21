package datasource

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
)

func ptr(s string) *string { return &s }

var testKinds = Kinds{KindPostgreSQL: {Discovery: true, TenantScope: true, Execution: true}, "mongodb": {TenantScope: true}, "plain": {}}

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
		{"other available kind", CreateRequest{Name: "shop_db", Kind: "mongodb", TenantColumn: ptr("tenant_id")}, false, "", ""},
		{"introspection of a kind without it", CreateRequest{Name: "shop_db", Kind: "mongodb",
			IntrospectionCredentialRef: ptr("env:QB_DSN_ALPHA_OUTFITTERS__SHOP")}, false, apierror.CodeInvalidRequest, "introspection_credential_ref"},
		{"tenant column on a kind without scoping", CreateRequest{Name: "shop_db", Kind: "plain", TenantColumn: ptr("tenant_id")}, false, apierror.CodeInvalidRequest, "tenant_column"},
		{"bad mode", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: "admin"}, false, apierror.CodeInvalidRequest, "mode"},
		{"credential with generation_only", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, CredentialRef: ptr("env:X")}, false, apierror.CodeInvalidRequest, "credential_ref"},
		{"execution missing credential", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution}, true, apierror.CodeInvalidRequest, "credential_ref"},
		{"raw DSN rejected as credential_ref", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution,
			CredentialRef: ptr("postgres://u:secret@db/x")}, true, apierror.CodeInvalidRequest, "credential_ref"},
		{"execution disabled", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("env:SHOP_DSN")}, false, apierror.CodeExecutionDisabled, ""},
		{"execution enabled ok", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("env:QB_DSN_ALPHA_OUTFITTERS__SHOP")}, true, "", ""},
		{"execution credential from a file", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("file:alpha_outfitters/shop")}, true, "", ""},
		{"execution with vault", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("vault:kv/shop")}, true, apierror.CodeInvalidRequest, "credential_ref"},
		{"execution credential of other tenant", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("env:QB_DSN_BETA_BOOKS__SHOP")}, true, apierror.CodeInvalidRequest, "credential_ref"},
		{"execution credential is gateway config", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Mode: ModeExecution, CredentialRef: ptr("env:QB_METADATA_DATABASE_URL")}, true, apierror.CodeInvalidRequest, "credential_ref"},
		{"execution of a kind without it", CreateRequest{Name: "shop_db", Kind: "mongodb", Mode: ModeExecution, CredentialRef: ptr("env:QB_DSN_ALPHA_OUTFITTERS__SHOP")}, true, apierror.CodeInvalidRequest, "mode"},
		{"long description", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL, Description: strings.Repeat("é", 501)}, false, apierror.CodeInvalidRequest, "description"},
		{"introspection ref in generation_only", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL,
			IntrospectionCredentialRef: ptr("env:QB_DSN_ALPHA_OUTFITTERS__SHOP")}, false, "", ""},
		{"introspection ref of other tenant", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL,
			IntrospectionCredentialRef: ptr("env:QB_DSN_BETA_BOOKS__SHOP")}, false, apierror.CodeInvalidRequest, "introspection_credential_ref"},
		{"introspection ref is gateway config", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL,
			IntrospectionCredentialRef: ptr("env:QB_METADATA_DATABASE_URL")}, false, apierror.CodeInvalidRequest, "introspection_credential_ref"},
		{"introspection ref raw DSN", CreateRequest{Name: "shop_db", Kind: KindPostgreSQL,
			IntrospectionCredentialRef: ptr("postgres://u:secret@db/x")}, false, apierror.CodeInvalidRequest, "introspection_credential_ref"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			err := req.Validate(tc.execOK, "alpha_outfitters", testKinds)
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

func TestUpdateRequestValidate(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	tests := []struct {
		name    string
		req     UpdateRequest
		wantErr bool
		want    Update
	}{
		{"empty", UpdateRequest{}, true, Update{}},
		{"description", UpdateRequest{Description: ptr("d")}, false, Update{Description: ptr("d")}},
		{"long description", UpdateRequest{Description: ptr(strings.Repeat("x", 501))}, true, Update{}},
		{"set ref", UpdateRequest{IntrospectionCredentialRef: raw(`"file:alpha_outfitters/shop"`)}, false,
			Update{SetIntrospectionRef: true, IntrospectionRef: ptr("file:alpha_outfitters/shop")}},
		{"clear ref", UpdateRequest{IntrospectionCredentialRef: raw(`null`)}, false, Update{SetIntrospectionRef: true}},
		{"foreign ref", UpdateRequest{IntrospectionCredentialRef: raw(`"file:beta_books/shop"`)}, true, Update{}},
		{"non-string ref", UpdateRequest{IntrospectionCredentialRef: raw(`42`)}, true, Update{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.req.Validate("alpha_outfitters")
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if err != nil {
				return
			}
			if got.SetIntrospectionRef != tc.want.SetIntrospectionRef ||
				(got.IntrospectionRef == nil) != (tc.want.IntrospectionRef == nil) ||
				(got.IntrospectionRef != nil && *got.IntrospectionRef != *tc.want.IntrospectionRef) ||
				(got.Description == nil) != (tc.want.Description == nil) {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestMemoryStoreUpdateIsTenantScoped(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	ds, _ := s.Create(ctx, Datasource{ID: "ds_00000000000000000000000000000001", TenantID: "alpha_outfitters", Name: "shop"})
	if _, err := s.Update(ctx, "beta_books", ds.ID, Update{Description: ptr("x")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant update: %v", err)
	}
	got, err := s.Update(ctx, "alpha_outfitters", ds.ID, Update{SetIntrospectionRef: true, IntrospectionRef: ptr("file:alpha_outfitters/shop")})
	if err != nil || got.IntrospectionCredentialRef == nil || got.Description != "" {
		t.Fatalf("update: %v %+v", err, got)
	}
	got, _ = s.Update(ctx, "alpha_outfitters", ds.ID, Update{Description: ptr("d")})
	if got.IntrospectionCredentialRef == nil || got.Description != "d" {
		t.Fatalf("partial update clobbered fields: %+v", got)
	}
}

func TestUpdateCheckKind(t *testing.T) {
	ref, col := ptr("env:QB_DSN_ALPHA_OUTFITTERS__SHOP"), ptr("tenant_id")
	for _, tc := range []struct {
		kind   Kind
		u      Update
		fields string
	}{
		{KindPostgreSQL, Update{IntrospectionRef: ref, TenantColumn: col}, ""},
		{"mongodb", Update{TenantColumn: col}, ""},
		{"mongodb", Update{IntrospectionRef: ref}, "introspection_credential_ref"},
		{"plain", Update{IntrospectionRef: ref, TenantColumn: col}, "introspection_credential_ref tenant_column"},
		{"plain", Update{SetIntrospectionRef: true, SetTenantColumn: true}, ""}, // clearing
		{"removed", Update{TenantColumn: col}, "kind"},
	} {
		var fields []string
		if err := tc.u.CheckKind(tc.kind, testKinds); err != nil {
			for _, d := range err.Details {
				fields = append(fields, d.Field)
			}
		}
		if got := strings.Join(fields, " "); got != tc.fields {
			t.Errorf("%s %+v: got %q, want %q", tc.kind, tc.u, got, tc.fields)
		}
	}
}
