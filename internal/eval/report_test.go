package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

func TestScriptedAnswersAreNeverModelResults(t *testing.T) {
	e, dir := loadEnv(t), t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	p := &mockModel{name: llm.FakeProviderName}
	h := testHeader(e, 2)
	h.Evidence = EvidenceModel // a wrong claim is replaced
	if err := RunLive(context.Background(), e, mockDB{}, p, path, h, false, nil); err != nil {
		t.Fatal(err)
	}
	j, err := ReadJournal(path)
	if err != nil || j.Header.Evidence != EvidenceSimulated {
		t.Fatalf("%v %+v", err, j.Header)
	}
	m, err := Summarize(e.Data, j)
	if err != nil {
		t.Fatal(err)
	}
	for _, claim := range []Evidence{EvidenceSimulated, EvidenceModel} {
		m.Header.Evidence, m.Header.Provider = claim, llm.FakeProviderName
		if err := WriteModelResults(dir, m); !errors.Is(err, errNotModel) {
			t.Errorf("%s: %v", claim, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "model.json")); err == nil {
		t.Error("model.json was written")
	}
	env := Environment{DatasetSHA256: e.Data.SHA256}
	if _, err := Report(e.Data, OfflineResults{Environment: env}, DatabaseResults{Environment: env}, m); !errors.Is(err, errNotModel) {
		t.Errorf("report: %v", err)
	}
	// The runner itself refuses a journal that claims more than the provider.
	j.Header.Evidence = EvidenceModel
	if err := (&Runner{Env: e, DB: mockDB{}, Provider: p, Journal: j}).Run(context.Background()); err == nil {
		t.Error("the runner accepted scripted answers as a model's")
	}
}

func TestReportWithoutAModel(t *testing.T) {
	e := loadEnv(t)
	env := Environment{DatasetSHA256: e.Data.SHA256}
	text, err := Report(e.Data, OfflineResults{Environment: env}, DatabaseResults{Environment: env}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(text, "NOT RUN"); n < 13*len(Architectures) {
		t.Errorf("only %d cells say NOT RUN", n)
	}
	env.DatasetSHA256 = "other"
	if _, err := Report(e.Data, OfflineResults{Environment: env}, DatabaseResults{Environment: env}, nil); err == nil {
		t.Error("results of another dataset were accepted")
	}
}
