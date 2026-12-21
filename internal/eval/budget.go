package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// Budget limits what a live run may use, over all its sessions. All three
// limits are required. Prices are per million tokens, in the currency that
// MaxCost is in.
type Budget struct {
	MaxCalls  int     `json:"max_calls"`
	MaxTokens int64   `json:"max_tokens"`
	MaxCost   float64 `json:"max_cost"`
	Currency  string  `json:"currency"`
	Price     Price   `json:"price_per_million"`
}

// Price is what a million tokens cost.
type Price struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

func (b Budget) validate() error {
	p := b.Price
	if b.MaxCalls <= 0 || b.MaxTokens <= 0 || b.MaxCost <= 0 || b.Currency == "" ||
		p.Input <= 0 || p.Output <= 0 || p.CacheRead <= 0 || p.CacheWrite <= 0 {
		return errors.New("eval: a live run needs limits for calls, tokens and cost, a currency and all four prices")
	}
	return nil
}

// Spend is what calls have used, or could have.
type Spend struct {
	Calls  int     `json:"calls"`
	Tokens int64   `json:"tokens"`
	Cost   float64 `json:"cost"`
}

func (s *Spend) add(o Spend) { s.Calls += o.Calls; s.Tokens += o.Tokens; s.Cost += o.Cost }

func (p Price) of(u llm.Usage) float64 {
	return (float64(u.InputTokens)*p.Input + float64(u.OutputTokens)*p.Output +
		float64(u.CacheReadTokens)*p.CacheRead + float64(u.CacheWriteTokens)*p.CacheWrite) / 1e6
}

// worst is the most a request can cost: a token is at least one byte, and
// the provider adds some of its own for the output format.
func (b Budget) worst(req llm.Request) Spend {
	in := int64(requestBytes(req) + len(req.OutputSchema) + 1000)
	return Spend{Calls: 1, Tokens: in + int64(req.MaxTokens),
		Cost: (float64(in)*max(b.Price.Input, b.Price.CacheWrite) + float64(req.MaxTokens)*b.Price.Output) / 1e6}
}

func requestBytes(req llm.Request) int {
	n := len(req.System)
	for _, m := range req.Messages {
		n += len(m.Text)
	}
	return n
}

// ErrBudget: the next call could exceed the budget, so it was not made.
var ErrBudget = errors.New("eval: the budget is used up")

// errStop ends the run: going on would fail or spend in vain.
var errStop = errors.New("eval: the provider failed")

const (
	callTimeout = 60 * time.Second
	callRetries = 2 // of transient failures
)

// meter is the provider that every architecture calls in a run. It keeps
// the budget, retries transient failures and measures one question.
type meter struct {
	p       llm.Provider
	budget  Budget
	journal *Journal
	sleep   func(context.Context, time.Duration) error

	// Of the current question; see begin.
	calls, repairs int
	usage          llm.Usage
	model          string
	waited         time.Duration
	stop           error
}

func (m *meter) begin() { m.calls, m.repairs, m.usage, m.model, m.waited = 0, 0, llm.Usage{}, "", 0 }

func (m *meter) Name() string   { return m.p.Name() }
func (m *meter) Model() string  { return m.p.Model() }
func (m *meter) External() bool { return m.p.External() }

// Complete implements llm.Provider.
func (m *meter) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	m.repairs = len(req.Messages) / 2 // question, answer, feedback, answer, feedback
	for attempt := 0; ; attempt++ {
		// The reservation is on disk before the call, so that a crash
		// cannot make a later session forget what was spent.
		most := m.budget.worst(req)
		after := m.journal.Spent
		after.add(most)
		if after.Calls > m.budget.MaxCalls || after.Tokens > m.budget.MaxTokens || after.Cost > m.budget.MaxCost {
			m.stop = ErrBudget
			return llm.Response{}, &llm.Error{Kind: llm.KindMisconfigured, Err: ErrBudget}
		}
		if err := m.journal.reserve(most); err != nil {
			m.stop = err
			return llm.Response{}, err
		}
		m.calls++
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		resp, err := m.p.Complete(cctx, req)
		cancel()
		if err == nil {
			u := resp.Usage
			m.model = resp.Model
			m.usage.InputTokens += u.InputTokens
			m.usage.OutputTokens += u.OutputTokens
			m.usage.CacheReadTokens += u.CacheReadTokens
			m.usage.CacheWriteTokens += u.CacheWriteTokens
			used := Spend{Calls: 1, Tokens: u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens, Cost: m.budget.Price.of(u)}
			if used.Tokens == 0 { // unknown usage counts as the worst case
				used = most
			}
			if err := m.journal.settle(most, used); err != nil {
				m.stop = err
				return llm.Response{}, err
			}
			return resp, nil
		}
		// A failed call may have been billed and does not say how much: its
		// reservation stays.
		le := llm.AsError(err)
		switch {
		case ctx.Err() != nil:
			m.stop = ctx.Err()
			return llm.Response{}, le
		case le.Kind == llm.KindRefused || le.Kind == llm.KindTruncated:
			return llm.Response{}, le
		case !le.Retryable() || attempt == callRetries:
			if le.Kind != llm.KindTimeout { // a slow answer is the model's; the rest is an outage
				m.stop = fmt.Errorf("%w: %w", errStop, le)
			}
			return llm.Response{}, le
		}
		wait := max(le.RetryAfter, time.Duration(2<<attempt)*time.Second)
		m.waited += wait
		if err := m.sleep(ctx, wait); err != nil {
			m.stop = err
			return llm.Response{}, llm.AsError(err)
		}
	}
}

// Journal is the append-only file of a live run. It holds the settings, the
// spending and one record per answered question, so a run can go on later.
type Journal struct {
	Header  Header
	Records []Record
	Spent   Spend

	w io.WriteCloser
}

// Evidence says what a results file is worth.
type Evidence string

const (
	// EvidenceModel: a live model answered.
	EvidenceModel Evidence = "model"
	// EvidenceSimulated: scripted answers. They test the harness and say
	// nothing about any model.
	EvidenceSimulated Evidence = "simulated"
)

// evidenceOf decides what answers of p may be called. It is the only place
// that hands out EvidenceModel.
func evidenceOf(p llm.Provider) Evidence {
	if p.External() && p.Name() != llm.FakeProviderName {
		return EvidenceModel
	}
	return EvidenceSimulated
}

// Header is everything that must be the same for two sessions to belong to
// one run.
type Header struct {
	Evidence      Evidence       `json:"evidence"`
	Provider      string         `json:"provider"`
	Model         string         `json:"model"`
	Effort        string         `json:"effort,omitempty"`
	MaxTokens     int            `json:"max_tokens_per_call"`
	Architectures []Architecture `json:"architectures"`
	Split         string         `json:"split"`
	Limit         int            `json:"limit,omitempty"`
	Seed          uint64         `json:"seed"`
	DatasetSHA256 string         `json:"dataset_sha256"`
	IRPrompt      string         `json:"ir_prompt"`
	SQLPrompt     string         `json:"sql_prompt"`
	Commit        string         `json:"commit"`
	Budget        Budget         `json:"budget"`
}

type journalLine struct {
	Header  *Header `json:"header,omitempty"`
	Reserve *Spend  `json:"reserve,omitempty"`
	Settle  *settle `json:"settle,omitempty"`
	Record  *Record `json:"record,omitempty"`
}

type settle struct {
	Reserved Spend `json:"reserved"`
	Used     Spend `json:"used"`
}

// OpenJournal starts a run at path, or continues it when resume is set.
// Only the budget may differ from the earlier sessions.
func OpenJournal(path string, h Header, resume bool) (*Journal, error) {
	j := &Journal{Header: h}
	flags := os.O_WRONLY | os.O_APPEND
	if resume {
		old, end, err := readJournal(path)
		if err != nil {
			return nil, err
		}
		was, now := old.Header, h
		was.Budget, now.Budget = Budget{}, Budget{}
		a, _ := json.Marshal(was)
		b, _ := json.Marshal(now)
		if !bytes.Equal(a, b) {
			return nil, fmt.Errorf("eval: %s belongs to a run with other settings:\n%s\n%s", path, a, b)
		}
		if h.Budget.Currency != old.Header.Budget.Currency {
			return nil, errors.New("eval: the currency cannot change within a run")
		}
		// A crash can leave half a line behind.
		if err := os.Truncate(path, end); err != nil {
			return nil, err
		}
		j.Records, j.Spent = old.Records, old.Spent
	} else {
		flags |= os.O_CREATE | os.O_EXCL // never overwrite answers that were paid for
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("eval: %s exists; continue it with -resume or choose another -journal", path)
	}
	if err != nil {
		return nil, err
	}
	j.w = f
	if !resume {
		return j, j.write(journalLine{Header: &h})
	}
	return j, nil
}

// ReadJournal reads a finished or interrupted run.
func ReadJournal(path string) (*Journal, error) {
	j, _, err := readJournal(path)
	return j, err
}

// readJournal also returns where the last complete line ends.
func readJournal(path string) (*Journal, int64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	end := bytes.LastIndexByte(raw, '\n') + 1
	lines, err := readLines[journalLine](raw[:end])
	if err != nil {
		return nil, 0, fmt.Errorf("eval: %s: %w", path, err)
	}
	if len(lines) == 0 || lines[0].Header == nil {
		return nil, 0, fmt.Errorf("eval: %s is not a journal", path)
	}
	j := &Journal{Header: *lines[0].Header}
	for _, l := range lines[1:] {
		switch {
		case l.Reserve != nil:
			j.Spent.add(*l.Reserve)
		case l.Settle != nil:
			j.Spent.settle(l.Settle.Reserved, l.Settle.Used)
		case l.Record != nil:
			j.Records = append(j.Records, *l.Record)
		}
	}
	return j, int64(end), nil
}

func (s *Spend) settle(reserved, used Spend) {
	s.add(Spend{Calls: used.Calls - reserved.Calls, Tokens: used.Tokens - reserved.Tokens, Cost: used.Cost - reserved.Cost})
}

func (j *Journal) write(l journalLine) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = j.w.Write(append(b, '\n'))
	return err
}

func (j *Journal) reserve(s Spend) error {
	j.Spent.add(s)
	return j.write(journalLine{Reserve: &s})
}

func (j *Journal) settle(reserved, used Spend) error {
	j.Spent.settle(reserved, used)
	return j.write(journalLine{Settle: &settle{reserved, used}})
}

func (j *Journal) record(r Record) error {
	j.Records = append(j.Records, r)
	return j.write(journalLine{Record: &r})
}

// Close closes the file.
func (j *Journal) Close() error { return j.w.Close() }
