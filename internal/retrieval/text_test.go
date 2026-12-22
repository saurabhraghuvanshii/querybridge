package retrieval

import (
	"reflect"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func TestTokensUnifySpellings(t *testing.T) {
	for _, group := range [][]string{
		{"total_amount", "totalAmount", "Total amounts", "TOTAL-AMOUNT"},
		{"cancelled", "canceled", "cancel", "Cancels"},
		{"shipping", "shipped", "ships"},
		{"bills", "billing", "billed"},
		{"categories", "category"},
		{"boxes", "box"},
		{"addresses", "address"},
		{"prices", "pricing", "priced"},
	} {
		want := tokens(group[0])
		for _, s := range group[1:] {
			if got := tokens(s); !reflect.DeepEqual(got, want) {
				t.Errorf("tokens(%q) = %v, want %v as for %q", s, got, want, group[0])
			}
		}
	}
	if got := tokens("Größe überfällig 数量"); len(got) != 3 {
		t.Errorf("non-ASCII words: %q", got)
	}
	if got := tokens("?? -- \x00"); len(got) != 0 {
		t.Errorf("no words expected: %q", got)
	}
}

func TestWindowsOverlap(t *testing.T) {
	ws := strings.Fields(strings.Repeat("w ", 100))
	for i := range ws {
		ws[i] = "w" + strings.Repeat("x", i)
	}
	got := windows(strings.Join(ws, " "), 40, 10)
	if len(got) != 3 {
		t.Fatalf("%d windows", len(got))
	}
	// Every run of up to overlap+1 words is whole in at least one window.
	for i := 0; i+11 <= len(ws); i++ {
		phrase := " " + strings.Join(ws[i:i+11], " ") + " "
		found := false
		for _, w := range got {
			found = found || strings.Contains(" "+w+" ", phrase)
		}
		if !found {
			t.Fatalf("words %d-%d are cut in every window", i, i+10)
		}
	}
	if windows("  ", 40, 10) != nil || len(windows("a b", 40, 10)) != 1 {
		t.Fatal("short input")
	}
}

func TestChunksAreDeterministicAndSkipTheTenantColumn(t *testing.T) {
	s := schema.Snapshot{Format: schema.FormatV1, Resources: []schema.Resource{{Schema: "a", Name: "t", Kind: schema.KindTable,
		Description: strings.Repeat("long text ", 60),
		Columns:     []schema.Column{{Name: "id", Type: "int", Category: schema.CategoryInteger}, {Name: "tenant_id", Type: "text", Category: schema.CategoryText}}}}}
	if err := schema.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	eff := schema.Merge(s, schema.Overrides{}, 1, 0)
	tc := "tenant_id"
	a, b := buildChunks(&eff, nil, &tc), buildChunks(&eff, nil, &tc)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("chunks are not deterministic")
	}
	resourceChunks := 0
	for _, c := range a {
		if strings.Contains(c.text, "tenant") {
			t.Fatalf("tenant column in chunk %q", c.text)
		}
		if c.kind == chunkResource {
			resourceChunks++
		}
	}
	if resourceChunks < 4 { // 120 words: three description windows, plus columns
		t.Fatalf("%d resource chunks", resourceChunks)
	}
}

func TestNamesSomething(t *testing.T) {
	chunks := []chunk{{text: "Orders placed through the Spring Sale"}}
	for q, want := range map[string]bool{
		"reviews with Ben Okafor": true, "Anna Meyer reports": true, "reports of Carla Souza's team": true, "wer ist Jürgen": true,
		"reviews with ben": false, "Reviews": false, "orders in February": false, "Which orders? Show them": false, "orders of the Spring Sale": false,
		"orders in USD": false, "": false, "...": false, "orders Which": false,
	} {
		if got := namesSomething(q, chunks); got != want {
			t.Errorf("%q: %v", q, got)
		}
	}
}

func TestRoot(t *testing.T) {
	for _, p := range [][2]string{{"approved", "approver"}, {"reviewed", "reviewer"}, {"managed", "manager"}, {"created", "creator"}} {
		if a, b := root(stem(p[0])), root(stem(p[1])); a != b {
			t.Errorf("%v: %s and %s", p, a, b)
		}
	}
	for _, w := range []string{"user", "her", "order"} {
		if root(w) == "" || len(root(w)) < 3 {
			t.Errorf("%s: %q", w, root(w))
		}
	}
}
