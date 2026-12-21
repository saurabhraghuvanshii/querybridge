// Package compat holds tests that notice breaking changes to what users of
// QueryBridge depend on. The rules are in docs/compatibility.md. The public
// Go packages are guarded in pkg/adapter, the prompt in internal/intent.
//
// The baselines list what existed when they were written. Additions pass. A
// line that disappears fails. After an intended, documented break run
//
//	go test ./internal/compat -update
//
// The migration checksums and the stored-document hashes have no such switch:
// databases already hold them.
package compat

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

var update = flag.Bool("update", false, "rewrite the baselines in testdata")

// baseline fails for every line of testdata/name that got no longer has.
func baseline(t *testing.T, name string, got []string) {
	t.Helper()
	path := "testdata/" + name
	if *update {
		slices.Sort(got)
		if err := os.WriteFile(path, []byte(strings.Join(slices.Compact(got), "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, line := range lines(t, path) {
		if !slices.Contains(got, line) {
			t.Errorf("removed or changed: %s (see docs/compatibility.md)", line)
		}
	}
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// TestAPIKeepsWhatClientsUse: operations, properties, types and enum values
// of the v1 API may be added but not removed, and requests may not demand
// more than before.
func TestAPIKeepsWhatClientsUse(t *testing.T) {
	loader := openapi3.NewLoader()
	loader.Context = context.Background()
	doc, err := loader.LoadFromFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	w := &walker{seen: map[string]bool{}}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			name := method + " " + path
			w.out = append(w.out, name)
			for _, p := range op.Parameters {
				w.out = append(w.out, fmt.Sprintf("%s %s %s", name, p.Value.In, p.Value.Name))
				if p.Value.Required {
					w.required = append(w.required, fmt.Sprintf("%s %s", name, p.Value.Name))
				}
			}
			if op.RequestBody != nil {
				for _, m := range op.RequestBody.Value.Content {
					w.request = true
					w.schema(name+" request", m.Schema)
				}
			}
			w.request = false
			for status, r := range op.Responses.Map() {
				for _, m := range r.Value.Content {
					w.schema(name+" "+status, m.Schema)
				}
			}
		}
	}
	baseline(t, "api.txt", w.out)

	slices.Sort(w.required)
	w.required = slices.Compact(w.required)
	const path = "testdata/api_required.txt"
	if *update {
		if err := os.WriteFile(path, []byte(strings.Join(w.required, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	// A new operation or a new optional object may have required fields of
	// its own; only what existed before must not become stricter.
	before, known := lines(t, path), lines(t, "testdata/api.txt")
	for _, r := range w.required {
		if owner := r[:strings.LastIndexAny(r, ". ")]; !slices.Contains(before, r) && slices.ContainsFunc(known, func(k string) bool {
			return k == owner || strings.HasPrefix(k, owner+".")
		}) {
			t.Errorf("newly required in requests: %s (see docs/compatibility.md)", r)
		}
	}
}

type walker struct {
	out, required []string
	seen          map[string]bool
	request       bool
}

// schema records ref under its component name, or under at if it is inline.
func (w *walker) schema(at string, ref *openapi3.SchemaRef) {
	if ref == nil {
		return
	}
	if ref.Ref != "" {
		name := ref.Ref[strings.LastIndex(ref.Ref, "/")+1:]
		w.out = append(w.out, at+" is "+name)
		at = name
	}
	if key := fmt.Sprint(at, w.request); w.seen[key] {
		return
	} else {
		w.seen[key] = true
	}
	s := ref.Value
	if s.Type != nil {
		w.out = append(w.out, at+": "+strings.Join(*s.Type, "|"))
	}
	for _, v := range s.Enum {
		w.out = append(w.out, fmt.Sprintf("%s = %v", at, v))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		w.schema(at+"."+name, s.Properties[name])
	}
	if w.request {
		for _, name := range s.Required {
			w.required = append(w.required, at+"."+name)
		}
	}
	w.schema(at+"[]", s.Items)
	w.schema(at+"{}", s.AdditionalProperties.Schema)
	for _, group := range []openapi3.SchemaRefs{s.AllOf, s.AnyOf, s.OneOf} {
		for i, sub := range group {
			w.schema(fmt.Sprintf("%s#%d", at, i), sub)
		}
	}
}

var (
	exportList = regexp.MustCompile(`(?s)export (?:type )?\{(.*?)\}`)
	classBody  = regexp.MustCompile(`(?m)^  (?:async )?([a-z][A-Za-z]*)(?:<[^>]*>)?\(`)
)

// TestSDKKeepsItsExports covers names only; the types are checked by the
// SDK's own tests and by the example that runs against a real gateway.
func TestSDKKeepsItsExports(t *testing.T) {
	index, err := os.ReadFile("../../sdk/typescript/src/index.ts")
	if err != nil {
		t.Fatal(err)
	}
	client, err := os.ReadFile("../../sdk/typescript/src/client.ts")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range exportList.FindAllStringSubmatch(string(index), -1) {
		for name := range strings.SplitSeq(m[1], ",") {
			if name = strings.TrimSpace(name); name != "" {
				got = append(got, name)
			}
		}
	}
	for _, m := range classBody.FindAllStringSubmatch(string(client), -1) {
		if m[1] != "constructor" {
			got = append(got, "client method "+m[1])
		}
	}
	baseline(t, "sdk.txt", got)
}

// TestMigrationsAreNotEdited: a database that has run a migration refuses a
// gateway whose copy differs, so a shipped file can never change.
func TestMigrationsAreNotEdited(t *testing.T) {
	got, err := metastore.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	pinned := lines(t, "testdata/migrations.txt")
	if len(got) < len(pinned) {
		t.Fatalf("%d migrations, %d are pinned", len(got), len(pinned))
	}
	for i, m := range got {
		line := fmt.Sprintf("%04d_%s %s", m.Version, m.Name, m.Checksum)
		if i >= len(pinned) {
			t.Logf("not pinned yet, add before it is released: %s", line)
		} else if line != pinned[i] {
			t.Errorf("migration changed: got %s, want %s. Write a new migration instead", line, pinned[i])
		}
	}
}

// TestStoredDocumentsStayReadable: snapshots and policies are stored with a
// hash of their normalized form and refused when it does not match. If
// normalization changes, every stored document becomes unreadable.
func TestStoredDocumentsStayReadable(t *testing.T) {
	raw, err := os.ReadFile("testdata/policy_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := policy.Decode(raw)
	if err != nil {
		t.Fatalf("a qb.policy/v1 document is no longer accepted: %v", err)
	}
	if got := d.Hash(); got != policyHash {
		t.Errorf("policy hash is %s, want %s", got, policyHash)
	}
	// A copy, because the test fixture may change with the fixture database.
	if raw, err = os.ReadFile("testdata/schema_v1.json"); err != nil {
		t.Fatal(err)
	}
	var s schema.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if err := schema.Normalize(&s); err != nil {
		t.Fatalf("a qb.schema/v1 document is no longer accepted: %v", err)
	}
	if got := schema.ContentHash(s); got != snapshotHash {
		t.Errorf("snapshot hash is %s, want %s", got, snapshotHash)
	}
}

const (
	policyHash   = "1636bb7e1c0f3e6b2dcd5261925df88e1197f9fb7bb751a5e74182b1ff46555d"
	snapshotHash = "024fea8a6f72b7471df8defdcf681f0769f282b9735a159a9c93ce5bcc46cb4c"
)

// TestFormatVersions: raising one of these is a breaking change by itself.
func TestFormatVersions(t *testing.T) {
	for _, v := range []struct{ got, want string }{
		{ir.Version, "qb.ir/v1"},
		{schema.FormatV1, "qb.schema/v1"},
		{policy.Format, "qb.policy/v1"},
		{adapter.InterfaceVersion, "qb.adapter/v1"},
	} {
		if v.got != v.want {
			t.Errorf("format version is %s, was %s: write a migration guide (docs/compatibility.md)", v.got, v.want)
		}
	}
}
