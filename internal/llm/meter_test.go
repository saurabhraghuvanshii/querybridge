package llm

import (
	"context"
	"strings"
	"testing"
)

// usageProvider reports fixed usage and records the last request.
type usageProvider struct {
	FakeProvider
	usage Usage
	last  Request
	err   error
	calls int
}

func (p *usageProvider) Complete(_ context.Context, req Request) (Response, error) {
	p.last, p.calls = req, p.calls+1
	return Response{Text: "12345678", Usage: p.usage}, p.err
}

func TestMeter(t *testing.T) {
	inner := &usageProvider{usage: Usage{InputTokens: 10, OutputTokens: 20, CacheReadTokens: 30, CacheWriteTokens: 40}}
	p := Metered(inner)
	req := Request{System: strings.Repeat("s", 40), Messages: []Message{{RoleUser, strings.Repeat("m", 40)}}, MaxTokens: 100}

	// Without a meter nothing changes.
	if _, err := p.Complete(context.Background(), req); err != nil || inner.last.MaxTokens != 100 {
		t.Fatal(err, inner.last.MaxTokens)
	}
	m := &Meter{Limit: 150}
	ctx := WithMeter(context.Background(), m)
	if _, err := p.Complete(ctx, req); err != nil || m.Used() != 100 || inner.last.MaxTokens != 100 {
		t.Fatal(err, m.Used())
	}
	// 50 are left, 20 of them for the prompt.
	if _, err := p.Complete(ctx, req); err != nil || inner.last.MaxTokens != 30 || m.Exhausted() {
		t.Fatal(err, inner.last.MaxTokens)
	}
	n := inner.calls
	if _, err := p.Complete(ctx, req); err == nil || AsError(err).Kind != KindBudget || AsError(err).Retryable() || inner.calls != n || !m.Exhausted() {
		t.Fatalf("called beyond the limit: %v", err)
	}

	// Without reported usage the length counts: 80 bytes and 8.
	inner.usage = Usage{}
	m = &Meter{Limit: 1000}
	if _, err := p.Complete(WithMeter(context.Background(), m), req); err != nil || m.Used() != 22 {
		t.Error(err, m.Used())
	}
	// An answer cut off by what was left means that the limit is reached;
	// one cut off by the caller's own limit does not.
	inner.err = &Error{Kind: KindTruncated}
	for limit, exhausted := range map[int64]bool{50: true, 1000: false} {
		m = &Meter{Limit: limit}
		if _, err := p.Complete(WithMeter(context.Background(), m), req); err == nil || m.Exhausted() != exhausted || m.Used() != min(limit, 120) {
			t.Errorf("limit %d: %v, used %d", limit, m.Exhausted(), m.Used())
		}
	}
}
