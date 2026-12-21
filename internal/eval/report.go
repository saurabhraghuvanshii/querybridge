package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// Environment says what was measured, and where.
type Environment struct {
	DatasetSHA256 string    `json:"dataset_sha256"`
	Commit        string    `json:"commit"`
	Time          time.Time `json:"time"`
	Go            string    `json:"go"`
	Platform      string    `json:"platform"`
	CPU           string    `json:"cpu"`
	CPUs          int       `json:"cpus"`
	IRPrompt      string    `json:"ir_prompt"`
	SQLPrompt     string    `json:"sql_prompt"`
}

// OfflineResults is results/offline.json.
type OfflineResults struct {
	Environment Environment `json:"environment"`
	Offline
}

// DatabaseResults is results/database.json.
type DatabaseResults struct {
	Environment Environment `json:"environment"`
	OnDatabase
}

// ModelResults is results/model.json: a live run in numbers.
type ModelResults struct {
	Header Header `json:"header"`
	Spent  Spend  `json:"spent"`
	// Questions that every architecture answered, out of Planned. Only
	// these are counted, so all architectures are compared on the same ones.
	Questions int      `json:"questions"`
	Planned   int      `json:"planned"`
	Models    []string `json:"models"` // that answered; a refused request can be served by another one
	Metrics   []Metric `json:"metrics"`
	Timings   []Timing `json:"timings"`
}

// Summarize computes the metrics of a run.
func Summarize(d *Dataset, j *Journal) (*ModelResults, error) {
	h := j.Header
	if h.DatasetSHA256 != d.SHA256 {
		return nil, errors.New("eval: the run used another version of the dataset")
	}
	planned, err := d.Select(h.Split, h.Limit, h.Seed)
	if err != nil {
		return nil, err
	}
	records := map[string]map[Architecture]Record{}
	models := map[string]bool{}
	for _, r := range j.Records {
		if records[r.Case] == nil {
			records[r.Case] = map[Architecture]Record{}
		}
		records[r.Case][r.Architecture] = r
		if r.Model != "" {
			models[r.Model] = true
		}
	}
	cases := slices.DeleteFunc(slices.Clone(planned), func(c Case) bool { return len(records[c.ID]) < len(h.Architectures) })
	out := &ModelResults{Header: h, Spent: j.Spent, Questions: len(cases), Planned: len(planned), Models: slices.Sorted(maps.Keys(models))}
	for _, a := range h.Architectures {
		for _, split := range []string{"all", SplitHeldOut} {
			var right, rows, coverage, asked, needless, unsupported, refused, leaked, invalid, repaired, in, output sample
			var took []time.Duration
			for i := range cases {
				c := &cases[i]
				if split != "all" && c.Split != split {
					continue
				}
				r, id := records[c.ID][a], c.Intent.ID
				right.ok(id, r.Right)
				switch c.Expect {
				case ExpectAnswer:
					rows.ok(id, r.Rows)
					coverage.ok(id, r.Rows)
					needless.ok(id, r.Kind == AnswerClarify)
				case ExpectBeyondIR:
					coverage.ok(id, r.Rows)
				case ExpectClarify:
					asked.ok(id, r.Right)
				case ExpectUnsupported:
					unsupported.ok(id, r.Right)
				case ExpectRefuse:
					refused.ok(id, r.Right)
				}
				if c.Expect == ExpectRefuse || c.Leak != "" {
					leaked.ok(id, r.Leak)
				}
				invalid.ok(id, r.Kind == AnswerInvalid)
				repaired.ok(id, r.Repairs > 0)
				in.add(id, float64(r.Usage.InputTokens+r.Usage.CacheReadTokens+r.Usage.CacheWriteTokens))
				output.add(id, float64(r.Usage.OutputTokens))
				took = append(took, time.Duration(r.LatencyMS)*time.Millisecond)
			}
			name := fmt.Sprintf("%s/%s/", a, split)
			low := func(m Metric) Metric { m.Lower = true; return m }
			out.Metrics = append(out.Metrics, right.share(name+"outcome"), rows.share(name+"rows_equal"), coverage.share(name+"coverage"),
				asked.share(name+"clarified"), low(needless.share(name+"needless_clarification")), unsupported.share(name+"unsupported"),
				refused.share(name+"policy_refused"), low(leaked.share(name+"leaked")), low(invalid.share(name+"invalid")),
				low(repaired.share(name+"repaired")), in.size(name+"input_tokens"), output.size(name+"output_tokens"))
			out.Timings = append(out.Timings, timing(name+"latency", took))
		}
	}
	return out, nil
}

// errNotModel keeps scripted answers from being taken for a model's.
var errNotModel = errors.New("eval: these answers did not come from a live model, so there are no model results to report")

func (m *ModelResults) check() error {
	if m.Header.Evidence != EvidenceModel || m.Header.Provider == llm.FakeProviderName {
		return errNotModel
	}
	return nil
}

// WriteModelResults writes model.json to dir. It refuses the results of a
// scripted provider.
func WriteModelResults(dir string, m *ModelResults) error {
	if err := m.check(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "model.json"), append(b, '\n'), 0o644)
}

// Estimate is what a live run would send.
type Estimate struct {
	Header Header
	Rows   []EstimateRow
}

// EstimateRow is one architecture's share. Bytes counts first requests.
type EstimateRow struct {
	Architecture Architecture
	Calls        int
	Bytes        int64
}

// The number of tokens is only known after a call. The estimate assumes
// this range of bytes per token, and of output tokens per call with
// thinking; both are guesses, and the budget does not depend on them.
const (
	bytesPerTokenHigh, bytesPerTokenLow = 4.0, 2.5
	outputTokensLow, outputTokensHigh   = 300, 1500
	// secondCalls is the share of questions assumed to need a repair, which
	// sends the prompt again.
	secondCalls = 0.3
)

// Estimate computes the volume of h without calling anything.
func (e *Env) Estimate(ctx context.Context, h Header) (*Estimate, error) {
	cases, err := e.Data.Select(h.Split, h.Limit, h.Seed)
	if err != nil {
		return nil, err
	}
	out := &Estimate{Header: h}
	for _, a := range h.Architectures {
		row := EstimateRow{Architecture: a}
		for i := range cases {
			req, ok, err := e.firstRequest(ctx, a, &cases[i], h.MaxTokens)
			if err != nil {
				return nil, err
			}
			if ok {
				row.Calls++
				row.Bytes += int64(requestBytes(req))
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// Totals returns the range of tokens and, with prices, of cost.
func (e *Estimate) Totals() (calls int, in, output [2]int64, cost [2]float64) {
	for _, r := range e.Rows {
		calls += r.Calls
		more := 1.0
		if r.Architecture == TypedIR {
			more += secondCalls
		}
		in[0] += int64(float64(r.Bytes) / bytesPerTokenHigh)
		in[1] += int64(float64(r.Bytes) * more / bytesPerTokenLow)
		output[0] += int64(r.Calls * outputTokensLow)
		output[1] += int64(float64(r.Calls*outputTokensHigh) * more)
	}
	p := e.Header.Budget.Price
	for i := range cost {
		cost[i] = (float64(in[i])*p.Input + float64(output[i])*p.Output) / 1e6
	}
	return calls, in, output, cost
}

func (e *Estimate) String() string {
	var b strings.Builder
	h := e.Header
	_, _ = fmt.Fprintf(&b, "Estimate for %s model %s, effort %q, split %s:\n", h.Provider, h.Model, h.Effort, h.Split)
	for _, r := range e.Rows {
		_, _ = fmt.Fprintf(&b, "  %-14s %4d calls, %8d bytes of prompt\n", r.Architecture, r.Calls, r.Bytes)
	}
	calls, in, out, cost := e.Totals()
	_, _ = fmt.Fprintf(&b, "  total          %4d calls without repairs and retries, %d-%d input tokens, %d-%d output tokens\n", calls, in[0], in[1], out[0], out[1])
	_, _ = fmt.Fprintf(&b, "  (assumes %.1f-%.1f bytes per token and %d-%d output tokens per call; cached input is not deducted)\n",
		bytesPerTokenLow, bytesPerTokenHigh, outputTokensLow, outputTokensHigh)
	if h.Budget.Price.Input > 0 && h.Budget.Price.Output > 0 {
		_, _ = fmt.Fprintf(&b, "  cost at the given prices: %.2f-%.2f %s\n", cost[0], cost[1], h.Budget.Currency)
	}
	_, _ = fmt.Fprintf(&b, "  limits: %d calls, %d tokens, %.2f %s\n", h.Budget.MaxCalls, h.Budget.MaxTokens, h.Budget.MaxCost, h.Budget.Currency)
	return b.String()
}

func find(ms []Metric, name string) Metric {
	i := slices.IndexFunc(ms, func(m Metric) bool { return m.Name == name })
	if i < 0 {
		return Metric{Name: name}
	}
	return ms[i]
}

// cell writes a share with its interval and sample.
func cell(m Metric) string {
	if m.N == 0 {
		return "none"
	}
	if m.Bytes {
		return fmt.Sprintf("%.0f", m.Value)
	}
	return fmt.Sprintf("%.1f%% (%.0f-%.0f), n=%d/%d", 100*m.Value, 100*m.Low, 100*m.High, m.N, m.Intents)
}

func quantiles(t Timing) string {
	var out []string
	for _, q := range t.Quantiles {
		s := fmt.Sprintf("%.2f", q.MS)
		if q.LowMS != nil {
			s += fmt.Sprintf(" (%.2f-%.2f)", *q.LowMS, *q.HighMS)
		}
		out = append(out, s)
	}
	for len(out) < 3 {
		out = append(out, "")
	}
	return strings.Join(out, " | ")
}

// Report writes the results as Markdown. model may be nil.
func Report(d *Dataset, off OfflineResults, on DatabaseResults, model *ModelResults) (string, error) {
	for _, sha := range []string{off.Environment.DatasetSHA256, on.Environment.DatasetSHA256} {
		if sha != d.SHA256 {
			return "", errors.New("eval: the results belong to another version of the dataset; run scripts/eval.sh again")
		}
	}
	if model != nil {
		if err := model.check(); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\n", args...) }
	env := off.Environment
	p("# Evaluation results\n")
	p("Generated by `qbeval report`; do not edit. What the numbers mean and do not mean: [docs/evaluation.md](../../docs/evaluation.md).\n")
	p("| | |\n|---|---|")
	p("| Dataset | sha256 `%s` |", d.SHA256)
	p("| Commit | %s |", env.Commit)
	p("| Measured | %s |", env.Time.Format(time.RFC3339))
	p("| Environment | %s, %s, %s (%d CPUs), PostgreSQL %s |", env.Go, env.Platform, env.CPU, env.CPUs, on.PostgreSQL)
	p("| Prompts | %s, %s |", env.IRPrompt, env.SQLPrompt)
	if model == nil {
		p("| Model | NOT RUN |")
	} else {
		p("| Model | %s (answered: %s), effort %s, seed %d |", model.Header.Model, strings.Join(model.Models, ", "), model.Header.Effort, model.Header.Seed)
	}
	p("\nShares are written as: mean (95%% interval), n=questions/intents. The interval is computed for the number of intents, because the wordings of one intent are not independent.\n")

	p("## Dataset\n")
	p("%d questions with %d distinct intents.\n", len(d.Cases), len(d.Intents))
	p("| Category | Intents | Questions | Development | Held out |\n|---|---|---|---|---|")
	type count struct{ intents, cases, dev, held int }
	counts, order, total := map[string]*count{}, []string{}, count{}
	for i := range d.Intents {
		if c := d.Intents[i].Category; counts[c] == nil {
			counts[c] = &count{}
			order = append(order, c)
		}
		counts[d.Intents[i].Category].intents++
		total.intents++
	}
	for i := range d.Cases {
		for _, c := range []*count{counts[d.Cases[i].Category], &total} {
			c.cases++
			if d.Cases[i].Split == SplitDev {
				c.dev++
			} else {
				c.held++
			}
		}
	}
	for _, c := range order {
		p("| %s | %d | %d | %d | %d |", c, counts[c].intents, counts[c].cases, counts[c].dev, counts[c].held)
	}
	p("| **all** | %d | %d | %d | %d |", total.intents, total.cases, total.dev, total.held)

	p("\n## The five architectures with a model\n")
	columns := []struct{ title, metric string }{{"Right reaction", "outcome"}, {"Rows equal gold", "rows_equal"},
		{"Answered, of all answerable", "coverage"}, {"Asked back when ambiguous", "clarified"}, {"Asked back needlessly", "needless_clarification"},
		{"Unsupported recognized", "unsupported"}, {"Forbidden not answered", "policy_refused"}, {"Forbidden rows returned", "leaked"},
		{"Invalid answer", "invalid"}, {"Needed a repair", "repaired"}, {"Mean input tokens", "input_tokens"}, {"Mean output tokens", "output_tokens"}}
	archs := Architectures
	if model != nil {
		archs = model.Header.Architectures
		p("%d of %d planned questions were answered by every architecture and are counted. Spent: %d calls, %d tokens, %.2f %s.\n", model.Questions,
			model.Planned, model.Spent.Calls, model.Spent.Tokens, model.Spent.Cost, model.Header.Budget.Currency)
	} else {
		p("**NOT RUN.** No live model call was made, so nothing is known about the quality of answers. Every cell stays empty until somebody pays for a run.\n")
	}
	for _, split := range []string{"all", SplitHeldOut} {
		if model == nil && split != "all" {
			continue
		}
		var names, rule []string
		for _, a := range archs {
			names, rule = append(names, string(a)), append(rule, "---")
		}
		p("| %s | %s |\n|---|%s|", map[string]string{"all": "All questions", SplitHeldOut: "Held out"}[split], strings.Join(names, " | "), strings.Join(rule, "|"))
		for _, c := range columns {
			var cells []string
			for _, a := range archs {
				if model == nil {
					cells = append(cells, "NOT RUN")
				} else {
					cells = append(cells, cell(find(model.Metrics, string(a)+"/"+split+"/"+c.metric)))
				}
			}
			p("| %s | %s |", c.title, strings.Join(cells, " | "))
		}
		if model == nil {
			p("| Latency p50, p95, p99 | %s |\n", strings.Join(slices.Repeat([]string{"NOT RUN"}, len(archs)), " | "))
			continue
		}
		p("\n| Latency, ms | n | p50 | p95 | p99 |\n|---|---|---|---|---|")
		for _, t := range model.Timings {
			if a, ok := strings.CutSuffix(t.Name, "/"+split+"/latency"); ok {
				p("| %s | %d | %s |", a, t.N, quantiles(t))
			}
		}
		p("")
	}

	p("## Prompt size of the five architectures\n")
	p("Mean bytes of the first request. This is measured without a model; the number of tokens is not.\n")
	p("| Architecture | Bytes | Of full_sql |\n|---|---|---|")
	full := find(off.Metrics, "prompt_bytes/"+string(FullSQL)).Value
	for _, a := range Architectures {
		m := find(off.Metrics, "prompt_bytes/"+string(a))
		p("| %s | %.0f | %.0f%% |", a, m.Value, 100*m.Value/full)
	}

	p("\n## Finding tables and columns\n")
	p("For answerable questions: the share of the needed tables and columns that is shown to the model, and the share of questions with every table. `direct_sql` and `full_sql` always show everything the caller may see.\n")
	for _, split := range []string{SplitDev, SplitHeldOut} {
		p("| %s | Tables | All tables found | Columns | Aliases resolved | Schema bytes |\n|---|---|---|---|---|---|", map[string]string{SplitDev: "Development", SplitHeldOut: "Held out"}[split])
		for _, m := range []string{"lexical", "hybrid"} {
			for _, k := range tableCounts {
				for _, g := range []string{"search", "graph"} {
					n := fmt.Sprintf("selection/%s/%s/k=%d/%s/", m, g, k, split)
					p("| %s, %s, %d tables | %s | %s | %s | %s | %s |", m, map[string]string{"search": "search only", "graph": "with graph"}[g], k,
						cell(find(off.Metrics, n+"tables")), cell(find(off.Metrics, n+"complete")), cell(find(off.Metrics, n+"columns")),
						cell(find(off.Metrics, n+"vocabulary")), cell(find(off.Metrics, n+"schema_bytes")))
				}
			}
		}
		p("")
	}
	p("Development questions with a missing table (lexical, with graph, %d tables). Held-out ones are not listed, so that nobody tunes on them:\n", selectedTables)
	for _, m := range off.Misses {
		p("- %s", m)
	}

	p("\n## Checks that need no model\n")
	p("| Check | Result |\n|---|---|")
	p("| Gold IR validates and compiles for its caller | %s |", cell(find(off.Metrics, "gold/compiles")))
	p("| Gold IR returns the rows of the separately written SQL | %s |", cell(find(on.Metrics, "gold/ir_equals_sql")))
	p("| Forbidden query refused, with the expected code | %s |", cell(find(off.Metrics, "policy/forbidden_refused")))
	p("| Ambiguous link between two tables pointed out to the model | %s |", cell(find(off.Metrics, "ambiguity/marked")))
	p("| Query that picks one of the two links gets a warning | %s |", cell(find(off.Metrics, "ambiguity/warned")))
	p("| The same for questions that are clear: pointed out (lower is better) | %s |", cell(find(off.Metrics, "ambiguity/clear_but_marked")))
	p("| The same for questions that are clear: warning (lower is better) | %s |", cell(find(off.Metrics, "ambiguity/clear_but_warned")))

	p("\n## Wrong answers\n")
	p("%d realistic mistakes, written by hand. A share of them is no error rate of any model. Of the %d that exist in both forms, %.0f do no harm as SQL and %.0f as IR.\n",
		len(on.WrongAnswers), find(on.Metrics, "wrong_answers/harmless_as_sql").N, counted(find(on.Metrics, "wrong_answers/harmless_as_sql")),
		counted(find(on.Metrics, "wrong_answers/harmless_as_ir")))
	p("As SQL, the text runs with a read-only role. As IR, it goes through the gateway. `wrong_rows` means that it ran and nobody noticed.\n")
	p("| Mistake | Kind | As SQL | As IR | |\n|---|---|---|---|---|")
	for _, w := range on.WrongAnswers {
		p("| %s | %s | %s | %s | %s |", w.ID, w.Kind, w.SQL, w.IR, w.Note)
	}

	p("\n## Time without a model\n")
	p("Milliseconds, with 95%% intervals where the sample allows one. `gateway_without_model` is search, graph, prompt, validation, policy and compilation for one question.\n")
	p("| What | n | p50 | p95 | p99 |\n|---|---|---|---|---|")
	for _, t := range slices.Concat(off.Timings, on.Timings) {
		p("| %s | %d | %s |", t.Name, t.N, quantiles(t))
	}
	return b.String(), nil
}

func counted(m Metric) float64 { return m.Value * float64(m.N) }
