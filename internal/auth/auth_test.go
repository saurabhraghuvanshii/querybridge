package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
)

func TestGenerateAndParseToken(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	id, secret, err := ParseToken(k.Token)
	if err != nil {
		t.Fatal(err)
	}
	if id != k.KeyID || HashSecret(secret) != k.SecretSHA256 {
		t.Fatal("round trip mismatch")
	}
	k2, _ := GenerateKey()
	if k2.Token == k.Token || k2.KeyID == k.KeyID {
		t.Fatal("keys not unique")
	}
}

func TestParseTokenRejectsMalformed(t *testing.T) {
	good, _ := GenerateKey()
	id, secret, _ := ParseToken(good.Token)
	for _, tok := range []string{
		"", "qbk_", "Bearer " + good.Token, strings.TrimPrefix(good.Token, TokenPrefix),
		"qbk_" + id, "qbk_" + id + "." + secret + "x", "qbk_" + strings.ToUpper(id) + "." + secret,
		"qbk_" + id + "." + secret[:42] + "!", "qbk_" + id + ":" + secret,
	} {
		if _, _, err := ParseToken(tok); !errors.Is(err, ErrMalformedToken) {
			t.Errorf("ParseToken(%q) = %v, want ErrMalformedToken", tok, err)
		}
	}
}

func validRecord(k GeneratedKey) KeyRecord {
	return KeyRecord{
		ID: k.KeyID, ApplicationID: "host_app", SecretSHA256: k.SecretSHA256,
		Tenants: []string{"alpha_outfitters", "beta_books"},
		Scopes:  []Scope{ScopeQueryGenerate, ScopeDatasourcesRead},
	}
}

func TestKeyFileValidation(t *testing.T) {
	k, _ := GenerateKey()
	mutate := func(f func(*KeyRecord)) KeyFile {
		r := validRecord(k)
		f(&r)
		return KeyFile{Version: 1, Keys: []KeyRecord{r}}
	}
	tests := []struct {
		name string
		kf   KeyFile
		ok   bool
	}{
		{"valid", mutate(func(*KeyRecord) {}), true},
		{"empty keys ok", KeyFile{Version: 1}, true},
		{"bad version", KeyFile{Version: 2}, false},
		{"bad id", mutate(func(r *KeyRecord) { r.ID = "XYZ" }), false},
		{"bad app", mutate(func(r *KeyRecord) { r.ApplicationID = "A" }), false},
		{"bad hash", mutate(func(r *KeyRecord) { r.SecretSHA256 = "abc" }), false},
		{"no tenants", mutate(func(r *KeyRecord) { r.Tenants = nil }), false},
		{"wildcard tenant", mutate(func(r *KeyRecord) { r.Tenants = []string{"*"} }), false},
		{"no scopes", mutate(func(r *KeyRecord) { r.Scopes = nil }), false},
		{"unknown scope", mutate(func(r *KeyRecord) { r.Scopes = []Scope{"admin"} }), false},
		{"duplicate id", KeyFile{Version: 1, Keys: []KeyRecord{validRecord(k), validRecord(k)}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.kf.Validate()
			if tc.ok != (err == nil) {
				t.Fatalf("Validate() = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && !errors.Is(err, ErrInvalidKeyFile) {
				t.Fatalf("error does not wrap ErrInvalidKeyFile: %v", err)
			}
		})
	}
}

func TestParseKeyFileStrict(t *testing.T) {
	for _, data := range []string{
		`{"version":1,"keys":[],"extra":true}`,
		`{"version":1,"keys":[]} {"version":1}`,
		`not json`,
	} {
		if _, err := ParseKeyFile([]byte(data)); !errors.Is(err, ErrInvalidKeyFile) {
			t.Errorf("ParseKeyFile(%q) = %v", data, err)
		}
	}
}

func TestWriteAndLoadKeyFile(t *testing.T) {
	k, _ := GenerateKey()
	path := filepath.Join(t.TempDir(), "keys.json")
	kf := KeyFile{Version: 1, Keys: []KeyRecord{validRecord(k)}}
	if err := WriteKeyFile(path, kf); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v err %v", st.Mode(), err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), k.Token) || strings.Contains(string(raw), strings.SplitN(k.Token, ".", 2)[1]) {
		t.Fatal("key file contains the plaintext secret")
	}
	got, err := LoadKeyFile(path)
	if err != nil || len(got.Keys) != 1 || got.Keys[0].ID != k.KeyID {
		t.Fatalf("got %+v err %v", got, err)
	}
	if _, err := LoadKeyFile(filepath.Join(t.TempDir(), "missing.json")); !errors.Is(err, ErrInvalidKeyFile) {
		t.Fatalf("missing file: %v", err)
	}
	if err := WriteKeyFile(path, KeyFile{Version: 9}); err == nil {
		t.Fatal("WriteKeyFile accepted invalid content")
	}
}

type fixture struct {
	auth     *Authenticator
	token    string
	disabled string
	expired  string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	good, _ := GenerateKey()
	dis, _ := GenerateKey()
	exp, _ := GenerateKey()
	past := now.Add(-time.Second)
	rDis, rExp := validRecord(dis), validRecord(exp)
	rDis.Disabled = true
	rExp.ExpiresAt = &past
	kf := KeyFile{Version: 1, Keys: []KeyRecord{validRecord(good), rDis, rExp}}
	if err := kf.Validate(); err != nil {
		t.Fatal(err)
	}
	return fixture{
		auth:  NewAuthenticator(kf, func() time.Time { return now }),
		token: good.Token, disabled: dis.Token, expired: exp.Token,
	}
}

func req(headers map[string][]string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/v1/whoami", nil)
	for k, vs := range headers {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	return r
}

func TestAuthenticate(t *testing.T) {
	f := newFixture(t)
	bearer := func(tok string) []string { return []string{"Bearer " + tok} }
	ok := func(extra map[string][]string) map[string][]string {
		h := map[string][]string{
			"Authorization": bearer(f.token),
			HeaderTenant:    {"alpha_outfitters"},
			HeaderSubject:   {"user-42"},
		}
		for k, v := range extra {
			if v == nil {
				delete(h, k)
			} else {
				h[k] = v
			}
		}
		return h
	}
	_, wrongSecret, _ := ParseToken(f.token)
	other, _ := GenerateKey()
	wrongSecretToken := strings.Replace(f.token, wrongSecret, strings.SplitN(other.Token, ".", 2)[1], 1)

	tests := []struct {
		name     string
		headers  map[string][]string
		wantCode apierror.Code
		wantHTTP int
	}{
		{"missing authorization", ok(map[string][]string{"Authorization": nil}), apierror.CodeUnauthenticated, 401},
		{"repeated authorization", ok(map[string][]string{"Authorization": {"Bearer " + f.token, "Bearer " + f.token}}), apierror.CodeUnauthenticated, 401},
		{"basic scheme", ok(map[string][]string{"Authorization": {"Basic " + f.token}}), apierror.CodeUnauthenticated, 401},
		{"malformed token", ok(map[string][]string{"Authorization": bearer("qbk_nope")}), apierror.CodeUnauthenticated, 401},
		{"unknown key id", ok(map[string][]string{"Authorization": bearer(other.Token)}), apierror.CodeUnauthenticated, 401},
		{"wrong secret", ok(map[string][]string{"Authorization": bearer(wrongSecretToken)}), apierror.CodeUnauthenticated, 401},
		{"disabled key", ok(map[string][]string{"Authorization": bearer(f.disabled)}), apierror.CodeUnauthenticated, 401},
		{"expired key", ok(map[string][]string{"Authorization": bearer(f.expired)}), apierror.CodeUnauthenticated, 401},
		{"missing tenant", ok(map[string][]string{HeaderTenant: nil}), apierror.CodeInvalidPrincipal, 400},
		{"repeated tenant", ok(map[string][]string{HeaderTenant: {"alpha_outfitters", "gamma_gadgets"}}), apierror.CodeInvalidPrincipal, 400},
		{"malformed tenant", ok(map[string][]string{HeaderTenant: {"Alpha'; DROP"}}), apierror.CodeInvalidPrincipal, 400},
		{"spoofed tenant", ok(map[string][]string{HeaderTenant: {"gamma_gadgets"}}), apierror.CodeTenantNotAllowed, 403},
		{"missing subject", ok(map[string][]string{HeaderSubject: nil}), apierror.CodeInvalidPrincipal, 400},
		{"bad subject", ok(map[string][]string{HeaderSubject: {"a b"}}), apierror.CodeInvalidPrincipal, 400},
		{"bad role", ok(map[string][]string{HeaderRoles: {"admin,Root"}}), apierror.CodeInvalidPrincipal, 400},
		{"repeated roles", ok(map[string][]string{HeaderRoles: {"a1", "b1"}}), apierror.CodeInvalidPrincipal, 400},
		{"too many roles", ok(map[string][]string{HeaderRoles: {manyRoles(33)}}), apierror.CodeInvalidPrincipal, 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, rej := f.auth.Authenticate(req(tc.headers))
			if rej == nil {
				t.Fatal("expected rejection")
			}
			if rej.Err.Code != tc.wantCode || rej.Err.Status != tc.wantHTTP {
				t.Fatalf("got %s/%d want %s/%d (%s)", rej.Err.Code, rej.Err.Status, tc.wantCode, tc.wantHTTP, rej.Reason)
			}
			// Every 401 must look identical to callers (no key enumeration).
			if tc.wantHTTP == 401 && rej.Err.Message != apierror.Unauthenticated().Message {
				t.Fatalf("401 message differs: %q", rej.Err.Message)
			}
		})
	}

	t.Run("success", func(t *testing.T) {
		p, rej := f.auth.Authenticate(req(ok(map[string][]string{HeaderRoles: {" support , admin,support"}})))
		if rej != nil {
			t.Fatalf("unexpected rejection: %+v", rej)
		}
		if p.ApplicationID != "host_app" || p.Tenant != "alpha_outfitters" || p.Subject != "user-42" ||
			strings.Join(p.Roles, ",") != "admin,support" || !p.HasScope(ScopeQueryGenerate) || p.HasScope(ScopeQueryExecute) {
			t.Fatalf("principal %+v", p)
		}
	})
	t.Run("lowercase bearer scheme", func(t *testing.T) {
		h := ok(map[string][]string{"Authorization": {"bearer " + f.token}})
		if _, rej := f.auth.Authenticate(req(h)); rej != nil {
			t.Fatalf("rejected: %+v", rej)
		}
	})
	t.Run("empty key set rejects everything", func(t *testing.T) {
		a := NewAuthenticator(KeyFile{Version: 1}, nil)
		if _, rej := a.Authenticate(req(ok(nil))); rej == nil || rej.Err.Code != apierror.CodeUnauthenticated {
			t.Fatal("empty authenticator must fail closed")
		}
	})
}

func manyRoles(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "r" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	return strings.Join(parts, ",")
}

func TestMiddlewareAndScopes(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	var seen Principal
	inner := RequireScope(ScopeQueryGenerate, logger, func(w http.ResponseWriter, r *http.Request) {
		seen, _ = FromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
	execOnly := RequireScope(ScopeQueryExecute, logger, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := Middleware(f.auth, logger, inner)

	good := map[string][]string{"Authorization": {"Bearer " + f.token}, HeaderTenant: {"beta_books"}, HeaderSubject: {"u1"}}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req(good))
	if rec.Code != http.StatusNoContent || seen.Tenant != "beta_books" {
		t.Fatalf("code %d principal %+v", rec.Code, seen)
	}

	rec = httptest.NewRecorder()
	Middleware(f.auth, logger, execOnly).ServeHTTP(rec, req(good))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(apierror.CodeInsufficientScope)) {
		t.Fatalf("scope check: %d %s", rec.Code, rec.Body.String())
	}

	bad := map[string][]string{"Authorization": {"Bearer " + f.token + "tamper"}}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req(bad))
	if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("code %d", rec.Code)
	}
	var env apierror.Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error.Code != apierror.CodeUnauthenticated {
		t.Fatalf("envelope %s", rec.Body.String())
	}
	_, secret, _ := ParseToken(f.token)
	if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), f.token) {
		t.Fatal("logs contain API key material")
	}
	if !strings.Contains(logs.String(), "request rejected by authentication") {
		t.Fatal("rejection not logged")
	}

	rec = httptest.NewRecorder()
	inner.ServeHTTP(rec, req(nil)) // no principal in context
	if rec.Code != 401 {
		t.Fatalf("RequireScope without principal: %d", rec.Code)
	}
}
