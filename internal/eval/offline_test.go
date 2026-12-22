package eval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

// The evaluation repeats the engine's selection to vary it. Both must agree
// on the default, or the numbers would describe something else.
func TestSelectionIsTheEngines(t *testing.T) {
	e := loadEnv(t)
	for i := range e.Data.Cases {
		c := &e.Data.Cases[i]
		sel, err := e.selectSchema(context.Background(), &retrieval.Retriever{}, c, selectedTables, true)
		if err != nil {
			t.Fatal(err)
		}
		req, ok, err := e.firstRequest(context.Background(), TypedIR, c, 100)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			if len(sel.resources) > 0 {
				t.Errorf("%s: the engine found nothing, the evaluation %v", c.ID, sel.resources)
			}
			continue
		}
		if len(sel.resources) == 0 { // no word matched: the engine lists names, the SQL prompts are empty
			if !strings.Contains(req.Messages[0].Text, `"overview":true`) || strings.Contains(req.System, `"columns":[{"name"`) {
				t.Errorf("%s: the engine shows more than an overview", c.ID)
			}
			continue
		}
		text, err := intent.RenderSchema(sel.schema, e.callers[c.Principal].ds.TenantColumn)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(req.System, "<schema>\n"+text+"\n</schema>") {
			t.Errorf("%s: the engine shows another schema than %v", c.ID, sel.resources)
		}
		var msg struct {
			Vocabulary []json.RawMessage
			Joins      []struct{ Between [2]string }
		}
		if err := json.Unmarshal([]byte(req.Messages[0].Text[strings.Index(req.Messages[0].Text, "{"):]), &msg); err != nil {
			t.Fatal(err)
		}
		pairs := map[[2]string]bool{}
		for _, j := range msg.Joins {
			pairs[j.Between] = true
		}
		if len(msg.Vocabulary) != len(sel.vocabulary) || len(pairs) > len(sel.joins) || len(pairs) == 0 && len(sel.joins) > 0 {
			t.Errorf("%s: vocabulary %d and %d, joins %d and %d", c.ID, len(msg.Vocabulary), len(sel.vocabulary), len(pairs), len(sel.joins))
		}
	}
}

// What the policy hides must be missing from every prompt, or a comparison
// of architectures would compare different knowledge.
func TestPromptsHideForbiddenColumns(t *testing.T) {
	e := loadEnv(t)
	for _, tc := range []struct{ intent, secret string }{{"analyst-emails", "customer-012"}, {"analyst-emails", "email text"}, {"analyst-emails", `"email"`},
		{"warehouse-prices", "unit_price"}, {"warehouse-customers", "shop.customers"}, {"support-refunds", "shop.refunds"}} {
		c := e.caseOf(tc.intent)
		for _, a := range Architectures {
			req, _, err := e.firstRequest(context.Background(), a, c, 100)
			if err != nil {
				t.Fatal(err)
			}
			_, shown, _ := strings.Cut(req.System, "<schema>\n") // the examples before it name columns too
			if strings.Contains(shown, tc.secret) {
				t.Errorf("%s: %s shows %s", tc.intent, a, tc.secret)
			}
		}
	}
}

func TestArchitecturesDiffer(t *testing.T) {
	e := loadEnv(t)
	c := e.caseOf("top-spenders")
	text := map[Architecture]string{}
	for _, a := range Architectures {
		req, ok, err := e.firstRequest(context.Background(), a, c, 100)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		text[a] = req.System + req.Messages[0].Text
	}
	has := func(a Architecture, s string, want bool) {
		if strings.Contains(text[a], s) != want {
			t.Errorf("%s: contains %q is %v", a, s, !want)
		}
	}
	for a, want := range map[Architecture]bool{DirectSQL: true, FullSQL: true, RetrievalSQL: false, GraphSQL: false, TypedIR: false} {
		has(a, "legacy.orders_import", want)
	}
	has(DirectSQL, "foreign key", false)
	has(DirectSQL, "called off", false)
	has(FullSQL, "foreign key shop.orders (tenant_id, customer_id) references shop.customers (tenant_id, id)", true)
	has(FullSQL, "called off", true)
	has(RetrievalSQL, `"joins"`, false)
	has(GraphSQL, `"joins"`, true)
	has(TypedIR, "qb.ir/v1", true)
	for _, a := range Architectures[:4] {
		has(a, "tenant_id = 'alpha_outfitters'", true)
		has(a, "2026-06-24T09:30:00Z", true)
	}
}

func TestBaseline(t *testing.T) {
	b := Baseline{DatasetSHA256: "d", Metrics: []Metric{{Name: "recall", Value: 0.9, N: 10}, {Name: "bytes", Value: 1000, N: 10, Lower: true, Bytes: true}, {Name: "alarms", Value: 0.1, N: 10, Lower: true}}}
	now := func(recall, bytes, alarms float64) []Metric {
		return []Metric{{Name: "recall", Value: recall, N: 10}, {Name: "bytes", Value: bytes, N: 10}, {Name: "alarms", Value: alarms, N: 10}}
	}
	for name, tc := range map[string]struct {
		sha           string
		ms            []Metric
		worse, better int
	}{
		"same":            {"d", now(0.9, 1000, 0.1), 0, 0},
		"lower recall":    {"d", now(0.8999, 1000, 0.1), 1, 0},
		"higher recall":   {"d", now(1, 1000, 0.1), 0, 1},
		"slightly larger": {"d", now(0.9, 1015, 0.1), 0, 0},
		"larger":          {"d", now(0.9, 1030, 0.1), 1, 0},
		"more alarms":     {"d", now(0.9, 1000, 0.2), 1, 0},
		"metric missing":  {"d", now(0.9, 1000, 0.1)[:2], 1, 0},
		"other sample":    {"d", append(now(0.9, 1000, 0.1)[:2], Metric{Name: "alarms", Value: 0.1, N: 9}), 1, 0},
		"other dataset":   {"e", now(1, 1, 0), 1, 0},
	} {
		if w, g := b.Compare(tc.sha, tc.ms); len(w) != tc.worse || len(g) != tc.better {
			t.Errorf("%s: worse %v, better %v", name, w, g)
		}
	}
}
