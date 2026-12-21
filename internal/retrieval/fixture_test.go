package retrieval_test

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

var typeCategory = map[string]schema.Category{"int": schema.CategoryInteger, "text": schema.CategoryText,
	"decimal": schema.CategoryDecimal, "date": schema.CategoryDate, "timestamptz": schema.CategoryTimestampTZ, "bool": schema.CategoryBoolean}

var enumType = regexp.MustCompile(`^enum\(([a-z_.]+)\)$`)

// loadSchema parses testdata/schema.txt and adds distractors generated
// tables, so ranking competes against a large schema.
func loadSchema(t testing.TB, distractors int) (schema.Snapshot, schema.Overrides) {
	t.Helper()
	raw, err := os.ReadFile("testdata/schema.txt")
	if err != nil {
		t.Fatal(err)
	}
	s := schema.Snapshot{Format: schema.FormatV1}
	o := schema.Overrides{Resources: map[string]schema.ResourceOverride{}}
	split := func(id string) (string, string) { a, b, _ := strings.Cut(id, "."); return a, b }
	list := func(v string) (out []string) {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	for n, line := range strings.Split(string(raw), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		op, rest := line[:1], line[2:]
		f := strings.Split(rest, "|")
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		var cur *schema.Resource
		if len(s.Resources) > 0 {
			cur = &s.Resources[len(s.Resources)-1]
		}
		switch op {
		case "E":
			id, vals, _ := strings.Cut(rest, " ")
			sn, name := split(id)
			s.Enums = append(s.Enums, schema.Enum{Schema: sn, Name: name, Values: list(vals)})
		case "T":
			sn, name := split(f[0])
			s.Resources = append(s.Resources, schema.Resource{Schema: sn, Name: name, Kind: schema.KindTable, Description: f[1],
				PrimaryKey: &schema.Key{Name: name + "_pkey", Columns: []string{"id"}}})
			o.Resources[f[0]] = schema.ResourceOverride{Synonyms: list(f[2]), Columns: map[string]schema.ColumnOverride{}}
		case "C":
			for _, c := range strings.Split(rest, ";") {
				name, typ, _ := strings.Cut(strings.TrimSpace(c), " ")
				typ, target, _ := strings.Cut(typ, ">")
				sc := schema.Column{Name: name, Type: typ, Category: typeCategory[typ], Nullable: name != "id"}
				if m := enumType.FindStringSubmatch(typ); m != nil {
					sc.Category, sc.Enum = schema.CategoryEnum, m[1]
				}
				if sc.Category == "" {
					t.Fatalf("line %d: bad type %q", n+1, typ)
				}
				cur.Columns = append(cur.Columns, sc)
				if target != "" {
					s.Relationships = append(s.Relationships, schema.Relationship{Name: cur.Name + "_" + name + "_fkey", Source: schema.SourceForeignKey,
						From: schema.Endpoint{Resource: cur.Schema + "." + cur.Name, Columns: []string{name}},
						To:   schema.Endpoint{Resource: target, Columns: []string{"id"}}})
				}
			}
		case "D":
			i := slices.IndexFunc(cur.Columns, func(c schema.Column) bool { return c.Name == f[0] })
			cur.Columns[i].Description = f[1]
			o.Resources[cur.Schema+"."+cur.Name].Columns[f[0]] = schema.ColumnOverride{Synonyms: list(f[2])}
		}
	}
	// Distractors reuse ordinary business words in combinations no question asks for.
	subjects := strings.Fields("plant fleet lab clinic library course donor permit parcel_locker sensor meter tenant_portal venue crew harvest")
	things := strings.Fields("readings schedules inspections bookings documents contracts maintenance_jobs alerts allocations visits notes ratings")
	for i := range distractors {
		sub, th := subjects[i%len(subjects)], things[(i/len(subjects))%len(things)]
		name := sub + "_" + th
		if g := i / (len(subjects) * len(things)); g > 0 {
			name = fmt.Sprintf("%s_%d", name, g+1)
		}
		s.Resources = append(s.Resources, schema.Resource{Schema: "misc", Name: name, Kind: schema.KindTable,
			Description: fmt.Sprintf("The %s recorded for each %s.", strings.ReplaceAll(th, "_", " "), strings.ReplaceAll(sub, "_", " ")),
			PrimaryKey:  &schema.Key{Name: name + "_pkey", Columns: []string{"id"}},
			Columns: []schema.Column{{Name: "id", Type: "bigint", Category: schema.CategoryInteger},
				{Name: "name", Type: "text", Category: schema.CategoryText}, {Name: "status", Type: "text", Category: schema.CategoryText},
				{Name: "amount", Type: "numeric", Category: schema.CategoryDecimal}, {Name: "owner", Type: "text", Category: schema.CategoryText},
				{Name: "created_at", Type: "timestamptz", Category: schema.CategoryTimestampTZ}, {Name: "comment", Type: "text", Category: schema.CategoryText}}})
	}
	if err := schema.Normalize(&s); err != nil {
		t.Fatalf("%v: %+v", err, err.(*schema.ValidationError).Problems)
	}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatalf("%v", err)
	}
	return s, o
}

var testScope = retrieval.Scope{Tenant: "alpha", DatasourceID: "ds_1"}

type question struct {
	Q         string   `json:"q"`
	Split     string   `json:"split"`
	Kind      string   `json:"kind"`
	Resources []string `json:"resources"`
	Columns   []string `json:"columns"`
	Vocab     []string `json:"vocab"`
}

func loadQuestions(t testing.TB) ([]question, []vocab.Term) {
	t.Helper()
	raw, err := os.ReadFile("testdata/questions.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Terms     []vocab.Term
		Questions []question
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	terms, err := vocab.Normalize(f.Terms)
	if err != nil {
		t.Fatal(err)
	}
	return f.Questions, terms
}

// corpus is the recall fixture as a Source; the labels are checked against
// the schema so a typo in the fixture cannot pass as a retrieval miss.
func corpus(t testing.TB, distractors int) (retrieval.Source, []question) {
	t.Helper()
	s, o := loadSchema(t, distractors)
	eff := schema.Merge(s, o, 1, 1)
	qs, terms := loadQuestions(t)
	entries, issues := vocab.Resolve(&eff, terms, nil)
	if len(issues) > 0 || len(eff.Issues) > 0 {
		t.Fatalf("fixture: %v %v", issues, eff.Issues)
	}
	known := map[string]bool{}
	for _, r := range eff.Resources {
		known[r.ID] = true
		for _, c := range r.Columns {
			known[r.ID+"."+c.Name] = true
		}
	}
	for _, e := range entries {
		known[e.Resource+"."+e.Column+"="+e.Value] = true
	}
	for _, q := range qs {
		for _, l := range slices.Concat(q.Resources, q.Columns, q.Vocab) {
			if !known[l] {
				t.Fatalf("fixture label %q (question %q) does not exist", l, q.Q)
			}
		}
	}
	return retrieval.Source{Ref: retrieval.SourceRef{SnapshotVersion: 1, OverridesRevision: 1, VocabularyRevision: 1}, Schema: &eff, Entries: entries}, qs
}
