package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// FakeProviderName is the Name of FakeProvider.
const FakeProviderName = "fake"

const maxCalls = 100

// Rule is one scripted reply. The first rule whose Match occurs in the last
// user message (the question, or the gateway's repair feedback) is used;
// an empty Match matches everything.
type Rule struct {
	Match string `json:"match"`
	// Reply is returned as the model's text.
	Reply string `json:"reply,omitempty"`
	// Error, when set, fails the call with this kind instead.
	Error Kind `json:"error,omitempty"`
	// DelayMS delays the answer (honouring cancellation), to simulate slow
	// models.
	DelayMS int `json:"delay_ms,omitempty"`
}

// Script is the fake provider's configuration file format.
type Script struct {
	Rules []Rule `json:"rules"`
}

// FakeProvider is a deterministic, offline stand-in for a model. It never
// makes network calls and sees only what the gateway sends it. It exists
// for tests, local development and the example integration; responses that
// use it are marked simulated.
type FakeProvider struct {
	Rules []Rule

	mu    sync.Mutex
	calls []Request
}

// LoadScript reads a Script from path. Unknown keys and unknown error kinds
// are rejected.
func LoadScript(path string) (*FakeProvider, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("llm: read fake script: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s Script
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("llm: parse fake script: %w", err)
	}
	if len(s.Rules) == 0 {
		return nil, errors.New("llm: fake script has no rules")
	}
	for i, r := range s.Rules {
		switch r.Error {
		case "", KindRateLimited, KindUnavailable, KindTimeout, KindRefused, KindTruncated, KindMisconfigured:
		default:
			return nil, fmt.Errorf("llm: fake script rule %d: unknown error kind %q", i, r.Error)
		}
		if r.DelayMS < 0 || r.DelayMS > 600_000 {
			return nil, fmt.Errorf("llm: fake script rule %d: delay_ms out of range", i)
		}
	}
	return &FakeProvider{Rules: s.Rules}, nil
}

// Name implements Provider.
func (*FakeProvider) Name() string { return FakeProviderName }

// Model implements Provider.
func (*FakeProvider) Model() string { return "scripted" }

// External implements Provider: the fake never leaves the process.
func (*FakeProvider) External() bool { return false }

// Complete implements Provider.
func (f *FakeProvider) Complete(ctx context.Context, req Request) (Response, error) {
	f.mu.Lock()
	if len(f.calls) == maxCalls { // a gateway may run for days with it
		f.calls = f.calls[1:]
	}
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	last := ""
	if n := len(req.Messages); n > 0 {
		last = req.Messages[n-1].Text
	}
	for _, r := range f.Rules {
		if !strings.Contains(last, r.Match) {
			continue
		}
		if r.DelayMS > 0 {
			t := time.NewTimer(time.Duration(r.DelayMS) * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return Response{}, AsError(ctx.Err())
			case <-t.C:
			}
		}
		if err := ctx.Err(); err != nil {
			return Response{}, AsError(err)
		}
		if r.Error != "" {
			return Response{}, &Error{Kind: r.Error, Err: errors.New("scripted failure")}
		}
		return Response{Text: r.Reply, Model: f.Model(), Usage: scriptedUsage(req, r.Reply)}, nil
	}
	return Response{}, &Error{Kind: KindMisconfigured, Err: errors.New("no fake script rule matched")}
}

// scriptedUsage makes the counts that a provider would report. It is no
// tokenizer: it takes one token for every four bytes.
func scriptedUsage(req Request, reply string) Usage {
	in := len(req.System)
	for _, m := range req.Messages {
		in += len(m.Text)
	}
	return Usage{InputTokens: int64(in+3) / 4, OutputTokens: int64(len(reply)+3) / 4}
}

// Calls returns a copy of the last requests received, at most maxCalls.
func (f *FakeProvider) Calls() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.calls...)
}
