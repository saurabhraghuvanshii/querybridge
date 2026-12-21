package conformance

import (
	"bytes"
	"os"
	"testing"
)

// TestShopSchemaIsCurrent: the embedded copy equals the one introspection
// tests maintain (go:embed cannot reach outside this directory).
func TestShopSchemaIsCurrent(t *testing.T) {
	want, err := os.ReadFile("../../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(shopSchema, want) {
		t.Fatal("testdata/shop_schema.json is out of date: copy test/integration/testdata/shop_schema.golden.json over it")
	}
}

func TestCorpusIsValid(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Cases() {
		if seen[c.Name] {
			t.Errorf("duplicate case %q", c.Name)
		}
		seen[c.Name] = true
		f := Load(t, c.Fixture)
		f.Request(t, c)
		if c.SameAs != "" {
			f.Parse(t, c.SameAs)
		}
	}
}
