package ir

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

var update = flag.Bool("update", false, "rewrite testdata/canonical golden files")

// shopGolden is the reviewed introspection of the synthetic shop fixture
// (phase 03). Tests validate IR against the same schema a real gateway
// would see.
const shopGolden = "../../test/integration/testdata/shop_schema.golden.json"

func shopEffective(t testing.TB) schema.Effective {
	t.Helper()
	raw, err := os.ReadFile(shopGolden)
	if err != nil {
		t.Fatal(err)
	}
	var s schema.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if err := schema.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	return schema.Merge(s, schema.Overrides{}, 1, 0)
}

func shopCatalog(t testing.TB) *Catalog {
	t.Helper()
	e := shopEffective(t)
	return NewCatalog(&e)
}

func validFiles(t testing.TB) []string {
	t.Helper()
	files, err := filepath.Glob("testdata/valid/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no valid corpus: %v", err)
	}
	return files
}

type invalidCase struct {
	Name   string          `json:"name"`
	IR     json.RawMessage `json:"ir"`
	Issues []struct {
		Path string `json:"path"`
		Code string `json:"code"`
	} `json:"issues"`
	Spec string `json:"spec"` // reject: the JSON schema also rejects it; accept: only semantic validation does
}

func invalidCases(t testing.TB) []invalidCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/invalid.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []invalidCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestValidCorpusRoundTrips(t *testing.T) {
	cat := shopCatalog(t)
	for _, file := range validFiles(t) {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			// Structural round trip, before validation: Parse -> Marshal is
			// a fixed point after one step.
			p1, is := Parse(raw)
			if len(is) > 0 {
				t.Fatalf("parse issues: %+v", is)
			}
			m1, _ := Marshal(p1)
			p2, is := Parse(m1)
			if len(is) > 0 {
				t.Fatalf("re-parse issues: %+v", is)
			}
			m2, _ := Marshal(p2)
			if !bytes.Equal(m1, m2) || !reflect.DeepEqual(p1, p2) {
				t.Fatalf("structural round trip differs:\n%s\n%s", m1, m2)
			}

			// Validated round trip: canonical output is valid and stable.
			q, res := Check(raw, cat)
			if !res.Valid || len(res.Issues) > 0 {
				t.Fatalf("expected valid, got %+v", res.Issues)
			}
			c1, _ := Marshal(q)
			q2, res2 := Check(c1, cat)
			if !res2.Valid {
				t.Fatalf("canonical form invalid: %+v", res2.Issues)
			}
			c2, _ := Marshal(q2)
			if !bytes.Equal(c1, c2) {
				t.Fatalf("canonical form not idempotent:\n%s\n%s", c1, c2)
			}
			if !reflect.DeepEqual(res.Warnings, res2.Warnings) {
				t.Fatalf("warnings changed across round trip: %+v vs %+v", res.Warnings, res2.Warnings)
			}

			var pretty bytes.Buffer
			if err := json.Indent(&pretty, c1, "", "  "); err != nil {
				t.Fatal(err)
			}
			pretty.WriteByte('\n')
			golden := filepath.Join("testdata", "canonical", filepath.Base(file))
			if *update {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, pretty.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("missing golden (run with -update and review): %v", err)
			}
			if !bytes.Equal(want, pretty.Bytes()) {
				t.Fatalf("canonical form differs from %s:\n%s", golden, pretty.Bytes())
			}
		})
	}
}

func TestCanonicalizationExamples(t *testing.T) {
	cat := shopCatalog(t)
	read := func(name string) map[string]any {
		raw, err := os.ReadFile(filepath.Join("testdata", "canonical", name))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	_ = cat
	// Defaults are explicit: direction, nulls, via direction, timezone.
	m := read("03_to_one_projection.json")
	sel := m["select"].([]any)[1].(map[string]any)["field"].(map[string]any)["via"].([]any)[0].(map[string]any)
	if sel["direction"] != "forward" || m["timezone"] != "UTC" {
		t.Fatalf("defaults not explicit: %v", m)
	}
	// Decimals become exact strings; -0.00 loses its sign; in() values dedupe.
	m = read("10_decimal_and_types.json")
	args := m["where"].(map[string]any)["args"].([]any)
	if v := args[0].(map[string]any)["value"]; v != "10" {
		t.Fatalf("decimal number not canonicalized to string: %#v", v)
	}
	if v := args[1].(map[string]any)["value"]; v != "99.990" {
		t.Fatalf("decimal scale must be preserved: %#v", v)
	}
	if v := args[2].(map[string]any)["value"]; v != "0.00" {
		t.Fatalf("negative zero: %#v", v)
	}
	m = read("02_nested_predicates.json")
	args = m["where"].(map[string]any)["args"].([]any)
	in := args[0].(map[string]any)["args"].([]any)[0].(map[string]any)["values"].([]any)
	if len(in) != 2 {
		t.Fatalf("in values not deduplicated: %v", in)
	}
	// timestamptz literals are normalized to UTC.
	if v := args[3].(map[string]any)["value"]; v != "2024-12-31T18:30:00Z" {
		t.Fatalf("timestamptz not normalized to UTC: %#v", v)
	}
}

func TestInvalidCorpus(t *testing.T) {
	cat := shopCatalog(t)
	seen := map[string]bool{}
	for _, c := range invalidCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			_, res := Check(c.IR, cat)
			if res.Valid {
				t.Fatal("expected invalid")
			}
			var got, want []string
			for _, is := range res.Issues {
				got = append(got, is.Path+" "+is.Code)
				if is.Message == "" {
					t.Errorf("issue without message: %+v", is)
				}
			}
			for _, is := range c.Issues {
				want = append(want, is.Path+" "+is.Code)
				seen[is.Code] = true
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("issues\n got: %v\nwant: %v\nfull: %+v", got, want, res.Issues)
			}
		})
	}
	// Every error code except those only reachable from raw bytes or limits
	// tested below must be exercised by the corpus.
	for _, code := range IssueCodes() {
		switch code {
		case CodeMalformed, CodeTooLarge, CodeDuplicateKey:
			continue // TestParseRejectsMalformedBytes
		}
		if !seen[code] {
			t.Errorf("issue code %s has no corpus case", code)
		}
	}
}

func TestParseRejectsMalformedBytes(t *testing.T) {
	deep := strings.Repeat("[", MaxJSONDepth+2) + strings.Repeat("]", MaxJSONDepth+2)
	many := `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[` +
		strings.Repeat(`{"field":{"column":"id"}},`, MaxJSONNodes/2) + `{"field":{"column":"id"}}]}`
	big := `{"version":"qb.ir/v1","resource":"` + strings.Repeat("x", MaxBytes) + `","limit":1}`
	cases := []struct {
		name, raw, path, code string
	}{
		{"empty", ``, "", CodeMalformed},
		{"not json", `version: qb.ir/v1`, "", CodeMalformed},
		{"array root", `[{"version":"qb.ir/v1"}]`, "", CodeMalformed},
		{"string root", `"qb.ir/v1"`, "", CodeMalformed},
		{"trailing data", `{"version":"qb.ir/v1","resource":"shop.orders","limit":1} {}`, "", CodeMalformed},
		{"truncated", `{"version":"qb.ir/v1","resource":`, "", CodeMalformed},
		{"invalid utf-8", "{\"version\":\"qb.ir/v1\",\"resource\":\"shop.\xff\",\"limit\":1}", "", CodeMalformed},
		{"duplicate top-level key", `{"version":"qb.ir/v1","resource":"shop.orders","resource":"shop.customers","limit":1}`, "/resource", CodeDuplicateKey},
		{"duplicate nested key", `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id","column":"email"}}]}`, "/select/0/field/column", CodeDuplicateKey},
		{"duplicate op", `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}],"where":{"op":"is_null","op":"exists","field":{"column":"id"}}}`, "/where/op", CodeDuplicateKey},
		{"too deep", deep, "", CodeTooComplex},
		{"too many nodes", many, "", CodeTooComplex},
		{"too large", big, "", CodeTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q, is := Parse([]byte(c.raw))
			if q != nil {
				t.Errorf("expected no query, got %+v", q)
			}
			if len(is) != 1 || is[0].Path != c.path || is[0].Code != c.code {
				t.Fatalf("got %+v, want %s %s", is, c.path, c.code)
			}
		})
	}
}

func TestComplexityLimits(t *testing.T) {
	cat := shopCatalog(t)
	leaf := `{"op":"is_null","field":{"column":"id"}}`
	wrap := func(where string) string {
		return `{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[{"field":{"column":"id"}}],"where":` + where + `}`
	}
	join := func(n int, s string) string { return strings.TrimSuffix(strings.Repeat(s+",", n), ",") }
	inner := `{"op":"and","args":[` + join(5, leaf) + `]}`
	cases := []struct {
		name, raw, path, code string
	}{
		{"too many logical args", wrap(`{"op":"and","args":[` + join(MaxLogicalArgs+1, leaf) + `]}`), "/where/args", CodeOutOfRange},
		{"too many predicate nodes", wrap(`{"op":"or","args":[` + join(MaxLogicalArgs, inner) + `]}`), "", CodeTooComplex},
		{"too many in values", wrap(`{"op":"in","field":{"column":"id"},"values":[` + join(MaxInValues+1, "1") + `]}`), "/where/values", CodeOutOfRange},
		{"too many select items", strings.Replace(wrap(leaf), `"select":[{"field":{"column":"id"}}]`,
			`"select":[`+join(MaxSelect+1, `{"field":{"column":"id"}}`)+`]`, 1), "/select", CodeOutOfRange},
		{"text value too long", wrap(`{"op":"eq","field":{"column":"currency"},"value":"` + strings.Repeat("é", MaxTextValue+1) + `"}`), "/where/value", CodeInvalidValue},
		{"NUL in text", wrap(`{"op":"eq","field":{"column":"currency"},"value":"US\u0000D"}`), "/where/value", CodeInvalidValue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, res := Check([]byte(c.raw), cat)
			if res.Valid || len(res.Issues) != 1 || res.Issues[0].Code != c.code ||
				(c.path != "" && res.Issues[0].Path != c.path) {
				t.Fatalf("got %+v, want %s %s", res.Issues, c.path, c.code)
			}
		})
	}
	// Exactly at the limits is accepted.
	ok := wrap(`{"op":"in","field":{"column":"id"},"values":[` + join(MaxInValues, "1") + `]}`)
	if _, res := Check([]byte(ok), cat); !res.Valid {
		t.Fatalf("in with %d values rejected: %+v", MaxInValues, res.Issues)
	}
	deep := leaf
	for range MaxPredicateDepth - 1 {
		deep = `{"op":"not","arg":` + deep + `}`
	}
	if _, res := Check([]byte(wrap(deep)), cat); !res.Valid {
		t.Fatalf("depth %d rejected: %+v", MaxPredicateDepth, res.Issues)
	}
}

func TestIssuesAreBounded(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"version":"qb.ir/v1","resource":"shop.orders","limit":1,"select":[`)
	for i := range MaxSelect {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{"field":{"column":"nope"}}`)
	}
	sb.WriteString(`]}`)
	_, res := Check([]byte(sb.String()), shopCatalog(t))
	if len(res.Issues) != MaxIssues {
		t.Fatalf("got %d issues, want cap %d", len(res.Issues), MaxIssues)
	}
}

// TestValidateProgrammaticQuery covers queries built in Go (for example by
// a future engine) that never went through Parse.
func TestValidateProgrammaticQuery(t *testing.T) {
	cat := shopCatalog(t)
	base := func() *Query {
		return &Query{Version: Version, Resource: "shop.orders", Limit: 1, Timezone: "UTC",
			Select: []SelectItem{{Field: FieldRef{Column: "id"}}}}
	}
	cases := []struct {
		name   string
		mutate func(*Query)
		path   string
		code   string
	}{
		{"version", func(q *Query) { q.Version = "qb.ir/v2" }, "/version", CodeUnsupportedVersion},
		{"limit", func(q *Query) { q.Limit = 0 }, "/limit", CodeOutOfRange},
		{"offset", func(q *Query) { q.Offset = -1 }, "/offset", CodeOutOfRange},
		{"timezone", func(q *Query) { q.Timezone = "" }, "/timezone", CodeInvalidValue},
		{"unknown op", func(q *Query) { q.Where = &Predicate{Op: "raw"} }, "/where/op", CodeUnsupportedOp},
		{"nil arg", func(q *Query) { q.Where = &Predicate{Op: OpNot} }, "/where/arg", CodeMissingField},
		{"empty args", func(q *Query) { q.Where = &Predicate{Op: OpAnd} }, "/where/args", CodeOutOfRange},
		{"bad step direction", func(q *Query) {
			q.Select[0].Field.Via = []Step{{Relationship: "shop.orders.orders_tenant_id_customer_id_fkey", Direction: "sideways"}}
		}, "/select/0/field/via/0/direction", CodeInvalidValue},
		{"missing value", func(q *Query) {
			q.Where = &Predicate{Op: OpEq, Field: &FieldRef{Column: "id"}}
		}, "/where/value", CodeMissingField},
		{"bad sort direction", func(q *Query) {
			q.OrderBy = []OrderItem{{Field: &FieldRef{Column: "id"}, Direction: "up", Nulls: NullsLast}}
		}, "/order_by/0/direction", CodeInvalidValue},
		{"exists without path", func(q *Query) { q.Where = &Predicate{Op: OpExists} }, "/where/path", CodeMissingField},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := base()
			c.mutate(q)
			res := Validate(q, cat)
			if res.Valid || res.Issues[0].Path != c.path || res.Issues[0].Code != c.code {
				t.Fatalf("got %+v, want %s %s", res.Issues, c.path, c.code)
			}
		})
	}
}

func TestResolutionAnnotations(t *testing.T) {
	raw, _ := os.ReadFile("testdata/valid/03_to_one_projection.json")
	q, res := Check(raw, shopCatalog(t))
	if !res.Valid {
		t.Fatal(res.Issues)
	}
	r := q.Select[1].Field.Resolved()
	if r == nil || r.Resource != "shop.customers" || r.Column != "full_name" || r.Type.Category != schema.CategoryText {
		t.Fatalf("resolution: %+v", r)
	}
	if r.Type.Nullable {
		t.Fatal("NOT NULL column through a mandatory foreign key must not be nullable")
	}
	if ot := q.Where.OperandType(); ot == nil || ot.Category != schema.CategoryEnum || ot.Enum != "shop.customer_tier" {
		t.Fatalf("operand type: %+v", ot)
	}
}

func TestLogTextHidesWhatTheAuthorWrote(t *testing.T) {
	for path, want := range map[string]string{
		"/where/args/0/field/column": "c@/where/args/0/field/column",
		"/zqxsecret":                 "c@/?",
		"/select/12/zqx~1secret":     "c@/select/12/?",
		"/select/99999999999999":     "c@/select/?",
		"":                           "c@",
	} {
		if got := (Issue{Path: path, Code: "c", Message: "zqxsecret"}).LogText(); got != want {
			t.Errorf("%q: %q, want %q", path, got, want)
		}
	}
	// All keys that real documents use are known, or logs would lose positions.
	files, _ := filepath.Glob("testdata/canonical/*.json")
	if len(files) == 0 {
		t.Fatal("no corpus")
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for k, x := range v {
				if !pathKeys[k] {
					t.Errorf("key %s is not in pathKeys", k)
				}
				walk(x)
			}
		}
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		walk(doc)
	}
}
