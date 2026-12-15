package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIntrospectRejectsInvalidInvocations(t *testing.T) {
	cases := map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"no schema":           {[]string{}, nil, "schemas"},
		"system schema":       {[]string{"-schema", "pg_catalog"}, nil, "not allowed"},
		"no dsn":              {[]string{"-schema", "shop"}, nil, envIntrospectDSN},
		"upload without args": {[]string{"-schema", "shop", "-upload"}, map[string]string{envIntrospectDSN: "postgres://x"}, "-upload requires"},
		"upload without key": {[]string{"-schema", "shop", "-upload", "-gateway", "http://127.0.0.1:1", "-datasource", "ds_1", "-tenant", "alpha_outfitters"},
			map[string]string{envIntrospectDSN: "postgres://x"}, envAPIKey},
		"bad gateway url": {[]string{"-schema", "shop", "-upload", "-gateway", "ftp://h", "-datasource", "ds_1", "-tenant", "t"},
			map[string]string{envIntrospectDSN: "postgres://x", envAPIKey: "k"}, "http(s)"},
		"gateway with credentials": {[]string{"-schema", "shop", "-upload", "-gateway", "http://u:p@h", "-datasource", "ds_1", "-tenant", "t"},
			map[string]string{envIntrospectDSN: "postgres://x", envAPIKey: "k"}, "without credentials"},
		"extra args": {[]string{"-schema", "shop", "extra"}, nil, "unexpected arguments"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var out, errb bytes.Buffer
			err := run(context.Background(), append([]string{"introspect"}, tc.args...), lookup(tc.env), &out, &errb, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestIntrospectConnectionErrorDoesNotLeakDSN(t *testing.T) {
	var out, errb bytes.Buffer
	env := map[string]string{envIntrospectDSN: "postgres://leaky:hunter2@127.0.0.1:1/db?connect_timeout=2"}
	err := run(context.Background(), []string{"introspect", "-schema", "shop", "-timeout", "5s"}, lookup(env), &out, &errb, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, s := range []string{"hunter2", "leaky"} {
		if strings.Contains(err.Error(), s) || strings.Contains(errb.String(), s) {
			t.Fatalf("DSN leaked: %v / %s", err, errb.String())
		}
	}
}

func TestUploadSnapshot(t *testing.T) {
	var got *http.Request
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		gotBody, _ = io.ReadAll(r.Body)
		if r.Header.Get("QB-Tenant") == "beta_books" {
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":{"code":"tenant_not_allowed","message":"nope","request_id":"r"}}`))
			return
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"created":true}`))
	}))
	defer srv.Close()
	var out bytes.Buffer
	err := uploadSnapshot(context.Background(), srv.URL+"/", "ds_abc", "alpha_outfitters", "cli", "qbk_x.y", []byte(`{}`), &out)
	if err != nil || out.String() != `{"created":true}` {
		t.Fatalf("upload: %v %q", err, out.String())
	}
	if got.URL.Path != "/v1/datasources/ds_abc/schema/snapshots" || got.Header.Get("Authorization") != "Bearer qbk_x.y" ||
		got.Header.Get("QB-Subject") != "cli" || got.Header.Get("Content-Type") != "application/json" || string(gotBody) != "{}" {
		t.Fatalf("request: %s %v %s", got.URL.Path, got.Header, gotBody)
	}
	err = uploadSnapshot(context.Background(), srv.URL, "ds_abc", "beta_books", "cli", "qbk_x.y", []byte(`{}`), &out)
	if err == nil || !strings.Contains(err.Error(), "403 tenant_not_allowed") {
		t.Fatalf("rejection: %v", err)
	}
	// Redirects are not followed (the API key must not be forwarded).
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	got = nil
	if err := uploadSnapshot(context.Background(), redirect.URL, "ds_abc", "alpha_outfitters", "cli", "k", []byte(`{}`), &out); err == nil || got != nil {
		t.Fatalf("redirect followed: %v", err)
	}
}

func TestCheckGatewayURLWarnsOnCleartext(t *testing.T) {
	var errb bytes.Buffer
	if err := checkGatewayURL("http://127.0.0.1:8080", &errb); err != nil || errb.Len() != 0 {
		t.Fatalf("loopback: %v %q", err, errb.String())
	}
	if err := checkGatewayURL("http://gateway.internal", &errb); err != nil || !strings.Contains(errb.String(), "plain http") {
		t.Fatalf("remote http: %v %q", err, errb.String())
	}
}
