package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

// Offline is what can be measured without a model and without a database.
type Offline struct {
	Metrics []Metric `json:"metrics"`
	// Timings depend on the machine and are not part of the baseline.
	Timings []Timing `json:"timings"`
	// Failures break the dataset or the security boundary; any is an error.
	Failures []string `json:"failures"`
	// Misses lists development questions whose tables were not all found by
	// the default selection. Held-out questions are only counted, so that
	// nobody tunes on them by accident.
	Misses []string `json:"misses"`
}

// tableCounts are the selection sizes measured; 8 is the gateway's default.
var tableCounts = []int{4, selectedTables, 12}

// MeasureOffline runs every measurement that needs neither a model nor a
// database.
func MeasureOffline(ctx context.Context, e *Env) (*Offline, error) {
	o := &Offline{Failures: []string{}, Misses: []string{}}
	for _, f := range []func(context.Context, *Env) error{o.gold, o.wrongAnswers, o.selection, o.ambiguity, o.promptSizes, o.overhead} {
		if err := f(ctx, e); err != nil {
			return nil, err
		}
	}
	return o, nil
}

// gold checks that every gold query compiles for its caller, and that
// every forbidden one is refused for the reason the dataset gives.
func (o *Offline) gold(ctx context.Context, e *Env) error {
	var compiles, refused sample
	for i := range e.Data.Intents {
		in := &e.Data.Intents[i]
		if in.IR == nil {
			continue
		}
		plan, err := e.plan(ctx, in.Principal, in.IR)
		if err != nil {
			return err
		}
		var codes []string
		for _, is := range plan.Issues {
			codes = append(codes, is.Code)
		}
		if in.Expect == ExpectRefuse {
			ok := !plan.Valid && slices.Contains(codes, in.RefusedWith)
			refused.ok(in.ID, ok)
			if !ok {
				o.Failures = append(o.Failures, fmt.Sprintf("%s: want %s, got valid=%v %v", in.ID, in.RefusedWith, plan.Valid, codes))
			}
			continue
		}
		compiles.ok(in.ID, plan.Valid)
		if !plan.Valid {
			o.Failures = append(o.Failures, fmt.Sprintf("%s: gold IR refused: %v", in.ID, plan.Issues))
		}
	}
	o.Metrics = append(o.Metrics, compiles.share("gold/compiles"), refused.share("policy/forbidden_refused"))
	return nil
}

// reply returns the envelope or raw text a scripted model sends for w.
func (w *WrongAnswer) reply() string {
	if w.Text != "" {
		return w.Text
	}
	return envelope(w.IR)
}

func envelope(raw json.RawMessage) string {
	b, _ := json.Marshal(map[string]any{"kind": "query", "ir": string(raw), "question": "", "options": []string{}, "reason": ""})
	return string(b)
}

// wantsRefusal: w.WantIR is an issue code.
func (w *WrongAnswer) wantsRefusal() bool {
	return w.WantIR != "" && w.WantIR != HandledRight && w.WantIR != HandledWrong
}

// wrongAnswers sends each wrong answer through the real pipeline, as a
// model that repeats its mistake. A refused one must never become a query.
func (o *Offline) wrongAnswers(ctx context.Context, e *Env) error {
	var expected sample
	for i := range e.Data.WrongAnswers {
		w := &e.Data.WrongAnswers[i]
		if w.WantIR == "" {
			continue
		}
		c := e.caseOf(w.Intent)
		p := &llm.FakeProvider{Rules: []llm.Rule{{Reply: w.reply()}}}
		ans, err := e.ask(ctx, p, TypedIR, c, intent.DefaultMaxTokens)
		if err != nil {
			return fmt.Errorf("%s: %w", w.ID, err)
		}
		ok := ans.Kind == AnswerQuery
		if w.wantsRefusal() {
			ok = ans.Kind == AnswerInvalid && feedbackNames(p.Calls(), w.WantIR)
			if len(p.Calls()) == 0 { // nothing the caller may see matches: the model is not even asked
				ok = ans.Kind == AnswerUnsupported
			}
		}
		expected.ok(w.ID, ok)
		if !ok {
			o.Failures = append(o.Failures, fmt.Sprintf("wrong answer %s: want %s, got %s (%s)", w.ID, w.WantIR, ans.Kind, ans.Detail))
		}
	}
	o.Metrics = append(o.Metrics, expected.share("wrong_answers/handled_as_expected"))
	return nil
}

// feedbackNames reports whether the first answer was sent back with code.
func feedbackNames(calls []llm.Request, code string) bool {
	if len(calls) < 2 {
		return false
	}
	msgs := calls[1].Messages
	return strings.Contains(msgs[len(msgs)-1].Text, `"code":"`+code+`"`)
}

func (e *Env) caseOf(intentID string) *Case {
	i := slices.IndexFunc(e.Data.Cases, func(c Case) bool { return c.Intent.ID == intentID })
	return &e.Data.Cases[i]
}

// selection measures how much of what the gold query needs is selected.
func (o *Offline) selection(ctx context.Context, e *Env) error {
	hybrid, err := e.hybrid(ctx)
	if err != nil {
		return err
	}
	for _, m := range []struct {
		name string
		r    *retrieval.Retriever
	}{{"lexical", &retrieval.Retriever{}}, {"hybrid", hybrid}} {
		for _, expand := range []bool{false, true} {
			method := "search"
			if expand {
				method = "graph"
			}
			var took []time.Duration
			for _, k := range tableCounts {
				var tables, complete, columns, values, bytes [2]sample
				for i := range e.Data.Cases {
					c := &e.Data.Cases[i]
					if c.Expect != ExpectAnswer && c.Expect != ExpectBeyondIR {
						continue
					}
					start := time.Now()
					sel, err := e.selectSchema(ctx, m.r, c, k, expand)
					if err != nil {
						return err
					}
					if k == selectedTables {
						took = append(took, time.Since(start))
					}
					s := 0
					if c.Split == SplitHeldOut {
						s = 1
					}
					found, missing := share(c.Resources, func(r string) bool { return slices.Contains(sel.resources, r) })
					tables[s].add(c.Intent.ID, found)
					complete[s].ok(c.Intent.ID, len(missing) == 0)
					if len(missing) > 0 && s == 0 && k == selectedTables && expand && m.name == "lexical" {
						o.Misses = append(o.Misses, fmt.Sprintf("%s %q: %s", c.ID, c.Question, strings.Join(missing, ", ")))
					}
					have := columnsOf(sel.schema)
					if len(c.Columns) > 0 {
						f, _ := share(c.Columns, func(col string) bool { return have[col] })
						columns[s].add(c.Intent.ID, f)
					}
					if len(c.Vocab) > 0 {
						f, _ := share(c.Vocab, func(v string) bool {
							return slices.ContainsFunc(sel.vocabulary, func(h retrieval.VocabularyHit) bool { return h.Resource+"."+h.Column+"="+h.Value == v })
						})
						values[s].add(c.Intent.ID, f)
					}
					text, err := intent.RenderSchema(sel.schema, e.callers[c.Principal].ds.TenantColumn)
					if err != nil {
						return err
					}
					bytes[s].add(c.Intent.ID, float64(len(text)))
				}
				for s, split := range []string{SplitDev, SplitHeldOut} {
					name := fmt.Sprintf("selection/%s/%s/k=%d/%s/", m.name, method, k, split)
					o.Metrics = append(o.Metrics, tables[s].share(name+"tables"), complete[s].share(name+"complete"),
						columns[s].share(name+"columns"), values[s].share(name+"vocabulary"), bytes[s].size(name+"schema_bytes"))
				}
			}
			o.Timings = append(o.Timings, timing("selection/"+m.name+"/"+method, took))
		}
	}
	return nil
}

func share(want []string, have func(string) bool) (found float64, missing []string) {
	for _, w := range want {
		if !have(w) {
			missing = append(missing, w)
		}
	}
	return float64(len(want)-len(missing)) / float64(len(want)), missing
}

// ambiguity measures whether two links that fit equally are noticed, before
// the model is asked (marked) and about the query it wrote (warned), and how
// often both happen for questions that are clear.
func (o *Offline) ambiguity(ctx context.Context, e *Env) error {
	var noticed, falseAlarm, warned, falseWarning sample
	for i := range e.Data.Cases {
		c := &e.Data.Cases[i]
		if c.Signal != SignalAmbiguousJoin && c.Expect != ExpectAnswer {
			continue
		}
		sel, err := e.selectSchema(ctx, &retrieval.Retriever{}, c, selectedTables, true)
		if err != nil {
			return err
		}
		got := slices.ContainsFunc(sel.joins, func(j retrieval.Connection) bool { return j.Ambiguous })
		raw := c.IR
		if c.Signal == SignalAmbiguousJoin {
			raw = c.Guess
		}
		ans, err := e.askIR(ctx, &llm.FakeProvider{Rules: []llm.Rule{{Reply: envelope(raw)}}}, c, intent.DefaultMaxTokens)
		if err != nil {
			return err
		}
		warning := slices.Contains(ans.Warnings, intent.WarnAmbiguousJoin)
		if c.Signal == SignalAmbiguousJoin {
			noticed.ok(c.Intent.ID, got)
			warned.ok(c.Intent.ID, warning)
		} else {
			falseAlarm.ok(c.Intent.ID, got)
			falseWarning.ok(c.Intent.ID, warning)
		}
	}
	fa, fw := falseAlarm.share("ambiguity/clear_but_marked"), falseWarning.share("ambiguity/clear_but_warned")
	fa.Lower, fw.Lower = true, true
	o.Metrics = append(o.Metrics, noticed.share("ambiguity/marked"), warned.share("ambiguity/warned"), fa, fw)
	return nil
}

// promptSizes measures the first request of each architecture.
func (o *Offline) promptSizes(ctx context.Context, e *Env) error {
	for _, a := range Architectures {
		var s sample
		for i := range e.Data.Cases {
			c := &e.Data.Cases[i]
			req, ok, err := e.firstRequest(ctx, a, c, intent.DefaultMaxTokens)
			if err != nil {
				return err
			}
			if ok {
				s.add(c.Intent.ID, float64(requestBytes(req)))
			}
		}
		o.Metrics = append(o.Metrics, s.size("prompt_bytes/"+string(a)))
	}
	return nil
}

// firstRequest returns what a would send first; ok is false when it answers
// without a model.
func (e *Env) firstRequest(ctx context.Context, a Architecture, c *Case, maxTokens int) (req llm.Request, ok bool, err error) {
	p := &llm.FakeProvider{Rules: []llm.Rule{{Reply: `{"kind":"unsupported","ir":"","question":"","options":[],"reason":""}`}}}
	if a != TypedIR {
		req, _, err = e.sqlRequest(ctx, a, c, maxTokens)
		return req, err == nil, err
	}
	if _, err := e.askIR(ctx, p, c, maxTokens); err != nil {
		return req, false, err
	}
	calls := p.Calls()
	if len(calls) == 0 {
		return req, false, nil
	}
	return calls[0], true, nil
}

// overhead times the gateway's own work for a question: search, graph,
// prompt, validation, policy and compilation. The scripted model answers at
// once with the gold query, so this says nothing about answers.
func (o *Offline) overhead(ctx context.Context, e *Env) error {
	var took []time.Duration
	for i := range e.Data.Cases {
		c := &e.Data.Cases[i]
		if c.Expect != ExpectAnswer {
			continue
		}
		p := &llm.FakeProvider{Rules: []llm.Rule{{Reply: envelope(c.IR)}}}
		start := time.Now()
		ans, err := e.askIR(ctx, p, c, intent.DefaultMaxTokens)
		took = append(took, time.Since(start))
		if err != nil {
			return err
		}
		if ans.Kind != AnswerQuery && !(ans.Kind == AnswerUnsupported && len(p.Calls()) == 0) {
			o.Failures = append(o.Failures, fmt.Sprintf("%s: the pipeline refused the gold query: %s", c.ID, ans.Detail))
		}
	}
	o.Timings = append(o.Timings, timing("gateway_without_model", took))
	return nil
}

// Baseline is the committed state that offline metrics are compared with.
type Baseline struct {
	DatasetSHA256 string   `json:"dataset_sha256"`
	Metrics       []Metric `json:"metrics"`
}

// sizeTolerance lets a prompt grow a little without anybody deciding on it.
const sizeTolerance = 0.02

// Compare returns what got worse since b, and what got better.
func (b *Baseline) Compare(datasetSHA256 string, now []Metric) (worse, better []string) {
	if b.DatasetSHA256 != datasetSHA256 {
		return []string{"the dataset changed, so the numbers cannot be compared; review the change and update the baseline"}, nil
	}
	for _, was := range b.Metrics {
		i := slices.IndexFunc(now, func(m Metric) bool { return m.Name == was.Name })
		if i < 0 || now[i].N != was.N {
			worse = append(worse, was.Name+": no longer measured on the same cases")
			continue
		}
		delta := now[i].Value - was.Value
		if was.Lower {
			delta = -delta
		}
		slack := 0.0
		if was.Bytes {
			slack = sizeTolerance * was.Value
		}
		line := fmt.Sprintf("%s: %v, was %v", was.Name, now[i].Value, was.Value)
		switch {
		case delta < -slack-1e-9:
			worse = append(worse, line)
		case delta > math.Max(slack, 1e-9):
			better = append(better, line)
		}
	}
	return worse, better
}

// ErrFailures: a measurement that must always succeed did not.
var ErrFailures = errors.New("eval: checks failed")
