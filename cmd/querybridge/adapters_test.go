package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
)

const rowsPlan = `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}],
	"where":{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":0}}}}`

func compileCmd(t *testing.T, plan string, args ...string) (irCompileOutput, string, error) {
	t.Helper()
	args = append([]string{"ir", "compile", "-schema", shopSnapshot, "-now", "2026-03-15T10:30:00Z"}, args...)
	var out, errb bytes.Buffer
	err := run(context.Background(), append(args, writeTemp(t, "plan.json", plan)), lookup(nil), &out, &errb, nil)
	var res irCompileOutput
	if err == nil || errors.Is(err, errIRInvalid) {
		if jerr := json.Unmarshal(out.Bytes(), &res); jerr != nil {
			t.Fatalf("%v\n%s", jerr, out.String())
		}
	}
	return res, out.String(), err
}

// TestIRCompileAllAdapters: one IR document, three query languages.
func TestIRCompileAllAdapters(t *testing.T) {
	for kind, want := range map[string]string{
		"postgresql": `SELECT t0."id" AS "id" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text AND t0."placed_at" >= $2::timestamptz LIMIT $3::bigint`,
		"mongodb": `{"database":"shop","collection":"orders","pipeline":[{"$match":{"$expr":{"$eq":["$tenant_id","$$p1"]}}},` +
			`{"$match":{"$expr":{"$gte":["$placed_at","$$p2"]}}},{"$limit":5},{"$project":{"_id":0,"id":{"$ifNull":["$id",null]}}}]}`,
		"efl": `FIND shop.orders SHOW id WHERE tenant_id = :1 AND placed_at >= :2 LIMIT 5`,
	} {
		res, raw, err := compileCmd(t, rowsPlan, "-adapter", kind, "-tenant-column", "tenant_id", "-tenant", "alpha_outfitters")
		if err != nil || !res.Valid || res.Query == nil {
			t.Fatalf("%s: %v\n%s", kind, err, raw)
		}
		p := res.Query.Parameters
		if res.Query.Text != want || p[0].Value != "alpha_outfitters" || p[1].Value != "2026-03-15T00:00:00Z" || res.Query.Columns[0].Name != "id" {
			t.Errorf("%s: %s", kind, raw)
		}
	}
}

func TestIRCompileRefusals(t *testing.T) {
	res, raw, err := compileCmd(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"aggregates":[{"fn":"count","as":"n"}]}`, "-adapter", "efl")
	if !errors.Is(err, errIRInvalid) || res.Valid || res.Query != nil || len(res.Issues) != 1 || res.Issues[0].Code != adapter.CodeUnsupported {
		t.Errorf("aggregate on efl: %v\n%s", err, raw)
	}
	res, raw, err = compileCmd(t, `{"version":"qb.ir/v1","resource":"shop.nope","limit":5}`, "-adapter", "mongodb")
	if !errors.Is(err, errIRInvalid) || res.Valid || len(res.Issues) == 0 {
		t.Errorf("invalid IR: %v\n%s", err, raw)
	}
	for want, args := range map[string][]string{
		"-adapter must be one of [": {"-adapter", "oracle"},
		"-adapter must be one of":   {},
		"used together":             {"-adapter", "efl", "-tenant", "x"},
		"must be an RFC 3339 time":  {"-adapter", "efl", "-now", "yesterday"},
	} {
		if _, _, err := compileCmd(t, rowsPlan, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v, want %q", args, err, want)
		}
	}
}

func TestAdaptersCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if err := run(context.Background(), []string{"adapters"}, lookup(nil), &out, &errb, nil); err != nil {
		t.Fatal(err)
	}
	var ms []adapter.Manifest
	if err := json.Unmarshal(out.Bytes(), &ms); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	kinds := map[string]bool{} // custom builds have more
	for _, m := range ms {
		kinds[m.Kind] = true
	}
	if !kinds["postgresql"] || !kinds["mongodb"] || !kinds["efl"] {
		t.Errorf("%v", kinds)
	}
	if err := run(context.Background(), []string{"adapters", "extra"}, lookup(nil), &out, &errb, nil); err == nil {
		t.Error("extra argument accepted")
	}
}
