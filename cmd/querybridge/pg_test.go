package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestPGRejectsInvalidInvocations(t *testing.T) {
	const snap = "../../test/integration/testdata/shop_schema.golden.json"
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no subcommand":     {nil, "unknown or missing subcommand"},
		"no schema":         {[]string{"check-role"}, "-schema"},
		"system schema":     {[]string{"check-role", "-schema", "pg_catalog"}, "-schema"},
		"no DSN":            {[]string{"check-role", "-schema", "shop"}, envIntrospectDSN},
		"no role":           {[]string{"rls", "-snapshot", snap, "-tenant-column", "tenant_id"}, "-role"},
		"no such column":    {[]string{"rls", "-snapshot", snap, "-tenant-column", "org_id", "-role", "r"}, "org_id"},
		"not a snapshot":    {[]string{"rls", "-snapshot", "main.go", "-tenant-column", "org_id", "-role", "r"}, "snapshot"},
		"missing snapshot":  {[]string{"rls", "-snapshot", "nope.json", "-tenant-column", "org_id", "-role", "r"}, "snapshot"},
		"trailing argument": {[]string{"check-role", "-schema", "shop", "x"}, "no other arguments"},
	} {
		var out, errb bytes.Buffer
		err := run(context.Background(), append([]string{"pg"}, tc.args...), lookup(nil), &out, &errb, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("%s: %v, output %q", name, err, out.String())
		}
	}
}

func TestPGRLS(t *testing.T) {
	var out, errb bytes.Buffer
	if err := run(context.Background(), []string{"pg", "rls", "-snapshot", "../../test/integration/testdata/shop_schema.golden.json",
		"-tenant-column", "tenant_id", "-role", "qb_readonly"}, lookup(nil), &out, &errb, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Count(got, "CREATE POLICY") != 5 || !strings.Contains(got, `SKIPPED "shop"."tenants"`) {
		t.Fatal(got)
	}
}

func TestCheckRoleConnectionErrorDoesNotLeakDSN(t *testing.T) {
	var out, errb bytes.Buffer
	err := run(context.Background(), []string{"pg", "check-role", "-schema", "shop", "-timeout", "5s"},
		lookup(map[string]string{envIntrospectDSN: "postgres://leaky:hunter2@127.0.0.1:1/db"}), &out, &errb, nil)
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "leaky") {
		t.Fatalf("got %v", err)
	}
}
