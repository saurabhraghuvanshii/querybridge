package eval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadEnv(t *testing.T) *Env {
	t.Helper()
	d, err := Load("../../eval/dataset")
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEnv(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestDataset(t *testing.T) {
	d := loadEnv(t).Data
	if len(d.Cases) < 200 || len(d.Cases) > 500 {
		t.Errorf("%d questions", len(d.Cases))
	}
	// The split belongs to the intent, so a wording of a development
	// question is never held out.
	split, held := map[string]string{}, 0
	for _, c := range d.Cases {
		if s := split[c.Intent.ID]; s != "" && s != c.Split {
			t.Errorf("%s is in both splits", c.Intent.ID)
		}
		split[c.Intent.ID] = c.Split
		if c.Split == SplitHeldOut {
			held++
		}
		if (c.Expect == ExpectAnswer) != (len(c.Resources) > 0 && c.RefusedWith == "" && c.IR != nil) {
			t.Errorf("%s: resources %v", c.ID, c.Resources)
		}
	}
	if share := float64(held) / float64(len(d.Cases)); share < 0.3 || share > 0.5 {
		t.Errorf("%.2f of the questions are held out", share)
	}
	// The rule is part of the dataset: changing it would mix the splits.
	for id, want := range map[string]string{"pending-orders": SplitDev, "count-customers": SplitDev, "german-shoppers": SplitHeldOut} {
		if got := SplitOf(id); got != want {
			t.Errorf("SplitOf(%s) = %s", id, got)
		}
	}
}

func TestLoadRejectsBadLabels(t *testing.T) {
	good, err := os.ReadFile("../../eval/dataset/intents.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	first := strings.SplitN(string(good), "\n", 2)[0]
	for name, line := range map[string]string{
		"repeated ID":         first,
		"unknown key":         `{"id":"x","category":"filter","principal":"maya","questions":["q"],"expect":"clarify","sqll":"x"}`,
		"unknown principal":   `{"id":"x","category":"filter","principal":"eve","questions":["q"],"expect":"clarify"}`,
		"answer without gold": `{"id":"x","category":"filter","principal":"maya","questions":["q"],"expect":"answer"}`,
		"gold not allowed":    `{"id":"x","category":"filter","principal":"maya","questions":["q"],"expect":"clarify","sql":"SELECT 1"}`,
		"repeated question":   `{"id":"x","category":"filter","principal":"maya","questions":["q","q"],"expect":"clarify"}`,
		"other table in SQL": `{"id":"x","category":"filter","principal":"maya","questions":["q"],"expect":"answer","sql":"SELECT id FROM shop.refunds",
			"ir":{"version":"qb.ir/v1","resource":"shop.orders","select":[{"field":{"column":"id"}}],"limit":5}}`,
	} {
		dir := t.TempDir()
		for _, f := range datasetFiles {
			raw, err := os.ReadFile(filepath.Join("../../eval/dataset", f))
			if err != nil {
				t.Fatal(err)
			}
			if f == "intents.jsonl" {
				raw = append(raw, strings.ReplaceAll(line, "\n", "")+"\n"...)
			}
			if err := os.WriteFile(filepath.Join(dir, f), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Load(dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
