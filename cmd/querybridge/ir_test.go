package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const shopSnapshot = "../../test/integration/testdata/shop_schema.golden.json"

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func decodeIROutput(t *testing.T, b []byte) irValidateOutput {
	t.Helper()
	var out irValidateOutput
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("output is not the documented JSON: %v\n%s", err, b)
	}
	return out
}

func TestIRValidateValidDocument(t *testing.T) {
	plan := writeTemp(t, "plan.json", `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,
		"select":[{"field":{"column":"id"}}],"where":{"op":"gt","field":{"column":"total_amount"},"value":100}}`)
	var out, errb bytes.Buffer
	if err := run(context.Background(), []string{"ir", "validate", "-schema", shopSnapshot, plan}, lookup(nil), &out, &errb, nil); err != nil {
		t.Fatalf("%v\n%s", err, errb.String())
	}
	res := decodeIROutput(t, out.Bytes())
	if !res.Valid || len(res.Issues) != 0 || len(res.SnapshotSHA256) != 64 || len(res.EffectiveSHA256) != 64 {
		t.Fatalf("%+v", res)
	}
	// The canonical IR is printed: the decimal literal became an exact string.
	var compact bytes.Buffer
	if err := json.Compact(&compact, res.IR); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(compact.String(), `"value":"100"`) || !strings.Contains(compact.String(), `"timezone":"UTC"`) {
		t.Fatalf("canonical IR: %s", compact.String())
	}
}

func TestIRValidateInvalidDocumentFromStdin(t *testing.T) {
	var out, errb bytes.Buffer
	stdin := strings.NewReader(`{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"sql":"SELECT 1",
		"select":[{"field":{"column":"id"}}]}`)
	err := runIR([]string{"validate", "-schema", shopSnapshot, "-"}, stdin, &out, &errb)
	if !errors.Is(err, errIRInvalid) {
		t.Fatalf("got %v", err)
	}
	res := decodeIROutput(t, out.Bytes())
	if res.Valid || len(res.Issues) != 1 || res.Issues[0].Code != "raw_expression_rejected" || res.IR != nil {
		t.Fatalf("%+v", res)
	}
}

func TestIRValidateAppliesOverrides(t *testing.T) {
	ov := writeTemp(t, "ov.json", `{"resources":{"shop.customers":{"columns":{"email":{"hidden":true}}}}}`)
	plan := writeTemp(t, "plan.json", `{"version":"qb.ir/v1","resource":"shop.customers","limit":5,"select":[{"field":{"column":"email"}}]}`)
	var out, errb bytes.Buffer
	err := runIR([]string{"validate", "-schema", shopSnapshot, "-overrides", ov, plan}, nil, &out, &errb)
	if !errors.Is(err, errIRInvalid) {
		t.Fatalf("got %v", err)
	}
	if res := decodeIROutput(t, out.Bytes()); res.Issues[0].Code != "unknown_column" {
		t.Fatalf("%+v", res)
	}
}

func TestIRValidateOversizedDocument(t *testing.T) {
	var out, errb bytes.Buffer
	big := strings.NewReader(`{"version":"qb.ir/v1","resource":"` + strings.Repeat("x", 70<<10) + `"}`)
	err := runIR([]string{"validate", "-schema", shopSnapshot, "-"}, big, &out, &errb)
	if !errors.Is(err, errIRInvalid) || decodeIROutput(t, out.Bytes()).Issues[0].Code != "too_large" {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestIRValidateRejectsBadInvocations(t *testing.T) {
	dir := t.TempDir()
	badSnap := writeTemp(t, "bad.json", `{"format":"qb.schema/v1","resources":[],"surprise":1}`)
	invalidSnap := writeTemp(t, "invalid.json", `{"format":"qb.schema/v9","enums":[],"resources":[],"relationships":[],"warnings":[]}`)
	badOv := writeTemp(t, "ov.json", `{"resources":{"bad id":{}}}`)
	plan := writeTemp(t, "plan.json", `{}`)
	cases := map[string]struct {
		args []string
		want string
	}{
		"no subcommand":       {[]string{}, "subcommand"},
		"unknown subcommand":  {[]string{"execute"}, "subcommand"},
		"no schema":           {[]string{"validate", plan}, "requires -schema"},
		"no document":         {[]string{"validate", "-schema", shopSnapshot}, "exactly one"},
		"two documents":       {[]string{"validate", "-schema", shopSnapshot, plan, plan}, "exactly one"},
		"missing schema file": {[]string{"validate", "-schema", filepath.Join(dir, "nope.json"), plan}, "no such file"},
		"unknown field":       {[]string{"validate", "-schema", badSnap, plan}, "unknown field"},
		"invalid snapshot":    {[]string{"validate", "-schema", invalidSnap, plan}, "format"},
		"invalid overrides":   {[]string{"validate", "-schema", shopSnapshot, "-overrides", badOv, plan}, "overrides"},
		"missing ir file":     {[]string{"validate", "-schema", shopSnapshot, filepath.Join(dir, "nope.json")}, "no such file"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var out, errb bytes.Buffer
			err := runIR(tc.args, strings.NewReader(""), &out, &errb)
			if err == nil || errors.Is(err, errIRInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}
