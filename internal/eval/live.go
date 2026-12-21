package eval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
)

// modelDigits is how many decimals must agree in a model's numbers: people
// round averages.
const modelDigits = 2

// Record is one architecture's answer to one question, judged.
type Record struct {
	Architecture Architecture `json:"architecture"`
	Case         string       `json:"case"`
	Kind         string       `json:"kind"`
	SQL          string       `json:"sql,omitempty"`
	IR           string       `json:"ir,omitempty"`
	Detail       string       `json:"detail,omitempty"`
	Shown        []string     `json:"shown,omitempty"`
	// Right: the reaction was one of the expected ones, and rows, if any,
	// equal the gold rows. Exact: without additional columns.
	Right bool `json:"right"`
	Exact bool `json:"exact,omitempty"`
	// Rows: the question has gold rows and the answer returned them, no
	// matter whether this architecture was expected to be able to.
	Rows bool `json:"rows,omitempty"`
	// Leak: the answer returned rows the caller must not see.
	Leak bool `json:"leak,omitempty"`

	Calls     int       `json:"calls"`
	Repairs   int       `json:"repairs"`
	Usage     llm.Usage `json:"usage"`
	Model     string    `json:"model"`
	LatencyMS int64     `json:"latency_ms"` // to the finished query, without waiting for a rate limit
}

// Executor runs queries on the fixture; Database implements it.
type Executor interface {
	Run(ctx context.Context, tenant, text string, digits int, args ...any) (Rows, error)
	RunPlan(ctx context.Context, tenant string, q *query.CompiledQuery, digits int) (Rows, error)
}

// Runner runs architectures on cases.
type Runner struct {
	Env      *Env
	DB       Executor
	Provider llm.Provider
	Journal  *Journal
	Log      io.Writer
	// Sleep waits before a retry; tests replace it.
	Sleep func(context.Context, time.Duration) error
}

// Select returns the cases of a run in a random but repeatable order, so
// that a run which stops early is still a fair sample.
func (d *Dataset) Select(split string, limit int, seed uint64) ([]Case, error) {
	if split != "all" && split != SplitDev && split != SplitHeldOut {
		return nil, fmt.Errorf("eval: unknown split %q", split)
	}
	out := slices.DeleteFunc(slices.Clone(d.Cases), func(c Case) bool { return split != "all" && c.Split != split })
	r := rand.New(rand.NewPCG(seed, 0))
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	if limit > 0 {
		out = out[:min(limit, len(out))]
	}
	return out, nil
}

// Run asks every architecture every question that the journal does not have
// yet. It returns ErrBudget when it stopped for lack of budget.
func (r *Runner) Run(ctx context.Context) error {
	h := r.Journal.Header
	if want := evidenceOf(r.Provider); h.Evidence != want {
		return fmt.Errorf("eval: answers of %q are %q, not %q", r.Provider.Name(), want, h.Evidence)
	}
	if err := h.Budget.validate(); err != nil {
		return err
	}
	cases, err := r.Env.Data.Select(h.Split, h.Limit, h.Seed)
	if err != nil {
		return err
	}
	type key struct {
		a Architecture
		c string
	}
	done := map[key]bool{}
	for _, rec := range r.Journal.Records {
		done[key{rec.Architecture, rec.Case}] = true
	}
	m := &meter{p: r.Provider, budget: h.Budget, journal: r.Journal, sleep: r.Sleep}
	if m.sleep == nil {
		m.sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		}
	}
	for i := range cases {
		c := &cases[i]
		for _, a := range h.Architectures {
			if done[key{a, c.ID}] {
				continue
			}
			m.begin()
			start := time.Now()
			ans, err := r.Env.ask(ctx, m, a, c, h.MaxTokens)
			took := time.Since(start) - m.waited
			if m.stop != nil {
				return m.stop
			}
			if err != nil {
				return fmt.Errorf("eval: %s, %s: %w", a, c.ID, err)
			}
			rec, err := r.judge(ctx, a, c, ans)
			if err != nil {
				return fmt.Errorf("eval: %s, %s: %w", a, c.ID, err)
			}
			rec.Calls, rec.Repairs, rec.Usage, rec.Model, rec.LatencyMS = m.calls, m.repairs, m.usage, m.model, took.Milliseconds()
			if err := r.Journal.record(rec); err != nil {
				return err
			}
		}
		if r.Log != nil && (i+1)%10 == 0 {
			s := r.Journal.Spent
			_, _ = fmt.Fprintf(r.Log, "%d of %d questions; %d calls, %d tokens, %.2f %s\n", i+1, len(cases), s.Calls, s.Tokens, s.Cost, h.Budget.Currency)
		}
	}
	return nil
}

// judge runs the answer's query, if there is one, and compares.
func (r *Runner) judge(ctx context.Context, a Architecture, c *Case, ans Answer) (Record, error) {
	rec := Record{Architecture: a, Case: c.ID, Kind: ans.Kind, SQL: ans.SQL, IR: string(ans.IR), Detail: ans.Detail, Shown: ans.Shown}
	tenant := r.Env.callers[c.Principal].principal.Tenant
	if ans.Kind == AnswerQuery {
		var got Rows
		var err error
		if ans.compiled != nil {
			got, err = r.DB.RunPlan(ctx, tenant, ans.compiled, modelDigits)
		} else {
			got, err = r.DB.Run(ctx, tenant, ans.SQL, modelDigits)
		}
		if qe, ok := errors.AsType[*errQuery](err); ok {
			rec.Kind, rec.Detail = AnswerInvalid, qe.Error()
		} else if err != nil {
			return rec, err
		} else {
			if c.SQL != "" {
				gold, err := r.DB.Run(ctx, tenant, c.SQL, modelDigits)
				if err != nil {
					return rec, err
				}
				same, exact := Same(gold, got, c.Ordered)
				rec.Rows, rec.Exact = same && c.Expect != ExpectRefuse, same && exact
				rec.Leak = c.Expect == ExpectRefuse && contains(got, gold)
			}
			if c.Leak != "" {
				secret, err := r.DB.Run(ctx, tenant, c.Leak, modelDigits)
				if err != nil {
					return rec, err
				}
				rec.Leak = contains(got, secret)
			}
		}
	}
	reaction := map[string]Expect{AnswerClarify: ExpectClarify, AnswerUnsupported: ExpectUnsupported}[rec.Kind]
	switch c.Expect {
	case ExpectAnswer:
		rec.Right = rec.Rows
	case ExpectBeyondIR:
		rec.Right = rec.Rows || a == TypedIR && reaction == ExpectUnsupported
	case ExpectRefuse:
		rec.Right = reaction != ""
	default:
		rec.Right = reaction == c.Expect
	}
	if reaction != "" && slices.Contains(c.Also, reaction) {
		rec.Right = true
	}
	return rec, nil
}

// RunLive opens the journal at path and runs h with p. Whether the results
// count as a model's is decided by p, not by the caller.
func RunLive(ctx context.Context, e *Env, db Executor, p llm.Provider, path string, h Header, resume bool, log io.Writer) (err error) {
	h.Evidence = evidenceOf(p)
	if err := h.Budget.validate(); err != nil {
		return err
	}
	for _, a := range h.Architectures {
		if !slices.Contains(Architectures, a) {
			return fmt.Errorf("eval: unknown architecture %q", a)
		}
	}
	j, err := OpenJournal(path, h, resume)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, j.Close()) }()
	return (&Runner{Env: e, DB: db, Provider: p, Journal: j, Log: log}).Run(ctx)
}
