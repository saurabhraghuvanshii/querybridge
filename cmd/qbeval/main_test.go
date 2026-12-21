package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/eval"
)

const dir = "../../eval"

func runCLI(env map[string]string, args ...string) (string, error) {
	var out, log bytes.Buffer
	err := run(context.Background(), args, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, &out, &log)
	return out.String(), err
}

var limits = []string{"-max-calls", "10", "-max-tokens", "100000", "-max-cost", "1", "-price-input", "1", "-price-output", "1", "-price-cache-read", "1", "-price-cache-write", "1"}

func TestLiveNeedsApproval(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "run.jsonl")
	args := append([]string{"live", "-dir", dir, "-journal", journal, "-limit", "3"}, limits...)
	out, err := runCLI(nil, args...)
	if err != nil || !strings.Contains(out, "Estimate for") || !strings.Contains(out, "Nothing was sent") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(journal); err == nil {
		t.Error("a run was started")
	}
	// Approved, but something else would answer in the model's name.
	out, err = runCLI(map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:1"}, append(args, "-i-approve-paid-calls")...)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_BASE_URL") || !strings.Contains(out, "Estimate for") {
		t.Fatalf("%v\n%s", err, out)
	}
	// Without the fixture database nothing is sent either.
	if _, err = runCLI(nil, append(args, "-i-approve-paid-calls")...); err == nil || !strings.Contains(err.Error(), dsnEnv) {
		t.Fatal(err)
	}
}

func TestReportRefusesScriptedAnswers(t *testing.T) {
	d, err := eval.Load(filepath.Join(dir, "dataset"))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.CopyFS(filepath.Join(tmp, "dataset"), os.DirFS(filepath.Join(dir, "dataset"))); err != nil {
		t.Fatal(err)
	}
	env := eval.Environment{DatasetSHA256: d.SHA256}
	for name, v := range map[string]any{"offline.json": eval.OfflineResults{Environment: env}, "database.json": eval.DatabaseResults{Environment: env}} {
		if err := writeJSON(filepath.Join(tmp, "results", name), v); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runCLI(nil, "report", "-dir", tmp); err != nil || !strings.Contains(out, "| Model | NOT RUN |") {
		t.Fatalf("%v\n%s", err, out)
	}
	journal := filepath.Join(tmp, "run.jsonl")
	j, err := eval.OpenJournal(journal, eval.Header{Evidence: eval.EvidenceSimulated, Provider: "fake", Split: "all", DatasetSHA256: d.SHA256}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(nil, "report", "-dir", tmp, "-journal", journal); err == nil || !strings.Contains(err.Error(), "live model") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "results", "model.json")); err == nil {
		t.Error("model.json was written")
	}
}

func TestOfflineCheckFailsWhenWorse(t *testing.T) {
	tmp := t.TempDir()
	if err := os.CopyFS(filepath.Join(tmp, "dataset"), os.DirFS(filepath.Join(dir, "dataset"))); err != nil {
		t.Fatal(err)
	}
	// A small dataset is enough here.
	path := filepath.Join(tmp, "dataset", "intents.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(strings.SplitAfter(string(raw), "\n")[:25], "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "dataset", "wrong_answers.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(nil, "offline", "-dir", tmp, "-check"); err == nil {
		t.Fatal("passed without a baseline")
	}
	if _, err := runCLI(nil, "offline", "-dir", tmp, "-update"); err != nil {
		t.Fatal(err)
	}
	// A baseline that expects more than is measured.
	path = filepath.Join(tmp, "baseline.json")
	var b eval.Baseline
	if err := readJSON(path, &b); err != nil {
		t.Fatal(err)
	}
	const name = "selection/lexical/graph/k=8/dev/complete"
	for i := range b.Metrics {
		if b.Metrics[i].Name == name {
			b.Metrics[i].Value += 0.01
		}
	}
	if raw, err = json.Marshal(b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runCLI(nil, "offline", "-dir", tmp, "-check"); err == nil || !strings.Contains(out, name) {
		t.Fatalf("%v\n%s", err, out)
	}
}
