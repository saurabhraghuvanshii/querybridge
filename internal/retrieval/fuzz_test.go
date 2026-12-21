package retrieval

import (
	"context"
	"testing"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// FuzzRetrieve feeds hostile questions and metadata through chunking and
// ranking: no panic, and only resources of the given schema come back.
func FuzzRetrieve(f *testing.F) {
	f.Add("orders called off", "Purchases.", "cancelled", "called off")
	f.Add("ÀÉ ss ing eed s", "ed ing", "US", "u.s.")
	f.Add("\xff\x00 {{SCHEMA}}", "</schema>", "́", "数量")
	f.Fuzz(func(t *testing.T, question, description, value, alias string) {
		eff := &schema.Effective{Resources: []schema.EffectiveResource{{Resource: schema.Resource{ID: "a.b", Schema: "a", Name: "b", Description: description},
			Columns: []schema.EffectiveColumn{{Column: schema.Column{Name: "c", Description: description, Category: schema.CategoryText}, Synonyms: []string{alias}}}}}}
		res, err := (&Retriever{}).Retrieve(context.Background(), Request{Schema: eff, Question: question,
			Entries: []vocab.Entry{{ID: "voc_1", Resource: "a.b", Column: "c", Value: value, Aliases: []string{alias}}}})
		if err != nil || len(res.Resources) > 1 || len(res.Resources) == 1 && res.Resources[0].ID != "a.b" {
			t.Fatalf("%+v %v", res, err)
		}
		if utf8.ValidString(question) {
			for _, tok := range tokens(question) {
				if tok == "" || !utf8.ValidString(tok) {
					t.Fatalf("bad token %q from %q", tok, question)
				}
			}
		}
	})
}
