package llm

import (
	"context"
	"errors"
	"sync"
)

// Meter counts the tokens of all calls made with its context and refuses
// calls beyond Limit. It is safe for concurrent use.
type Meter struct {
	Limit int64

	mu        sync.Mutex
	used      int64
	exhausted bool
}

// Used returns the tokens counted so far.
func (m *Meter) Used() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.used
}

// Exhausted reports whether a call was refused or cut off for lack of tokens.
func (m *Meter) Exhausted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.exhausted
}

type meterKey struct{}

// WithMeter makes a Metered provider count the calls made with the context.
func WithMeter(ctx context.Context, m *Meter) context.Context {
	return context.WithValue(ctx, meterKey{}, m)
}

// Metered returns p with support for WithMeter. Calls without a Meter are
// passed on unchanged.
func Metered(p Provider) Provider { return metered{p} }

type metered struct{ Provider }

// Complete implements Provider. A call is refused when its prompt alone,
// estimated at four bytes per token, would use up what is left, and its
// answer is limited to the rest. So the limit can only be passed by what the
// estimate is off.
func (p metered) Complete(ctx context.Context, req Request) (Response, error) {
	m, _ := ctx.Value(meterKey{}).(*Meter)
	if m == nil {
		return p.Provider.Complete(ctx, req)
	}
	prompt := int64(len(req.System)+len(req.OutputSchema)) / 4
	for _, msg := range req.Messages {
		prompt += int64(len(msg.Text)) / 4
	}
	m.mu.Lock()
	left := m.Limit - m.used - prompt
	if left <= 0 {
		m.exhausted = true
	}
	m.mu.Unlock()
	if left <= 0 {
		return Response{}, &Error{Kind: KindBudget, Err: errors.New("no tokens left")}
	}
	limited := left < int64(req.MaxTokens)
	if limited {
		req.MaxTokens = int(left)
	}
	resp, err := p.Provider.Complete(ctx, req)
	u := resp.Usage
	used := u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err != nil && AsError(err).Kind == KindTruncated:
		// Cut off: the whole allowance was used.
		used = prompt + int64(req.MaxTokens)
		m.exhausted = m.exhausted || limited
	case used == 0: // failed, or a provider that does not report it
		used = prompt + int64(len(resp.Text))/4
	}
	m.used += used
	return resp, err
}
