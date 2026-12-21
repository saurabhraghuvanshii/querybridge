// Package breaker stops calling a provider that does not answer. While its
// circuit is open, callers fail at once instead of each waiting for a
// timeout, and the provider gets time to recover.
//
// The state is in memory: each gateway process learns of an outage itself.
package breaker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// State of a circuit.
type State int

// States, with the values that metrics report.
const (
	Closed   State = iota // calls go through
	HalfOpen              // one call goes through to find out
	Open                  // no call goes through
)

func (s State) String() string { return [...]string{"closed", "half_open", "open"}[s] }

// Breaker is one circuit. Create it with New.
type Breaker struct {
	name     string
	failures int
	cooldown time.Duration
	logger   *slog.Logger
	now      func() time.Time

	mu    sync.Mutex
	state State
	// failed counts failures since the last success.
	failed   int
	openedAt time.Time
	// epoch changes with every state change. A call that was let in before
	// says nothing about the present state.
	epoch int
}

// New returns a closed circuit that opens after failures consecutive failed
// calls and tries again after cooldown. It returns nil, which lets every call
// through, when failures is 0.
func New(name string, failures int, cooldown time.Duration, logger *slog.Logger) *Breaker {
	if failures <= 0 {
		return nil
	}
	return &Breaker{name: name, failures: failures, cooldown: cooldown, logger: logger, now: time.Now}
}

// State returns the present state. An open circuit stays open until the
// first call after the cooldown.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

var errOpen = errors.New("not called: too many calls failed before")

// allow reports whether a call may be made. Its outcome must be given to
// done with the returned epoch.
func (b *Breaker) allow() (epoch int, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case Open:
		if wait := b.cooldown - b.now().Sub(b.openedAt); wait > 0 {
			return 0, &llm.Error{Kind: llm.KindCircuitOpen, RetryAfter: wait, Err: errOpen}
		}
		b.to(HalfOpen)
	case HalfOpen: // someone else is finding out
		return 0, &llm.Error{Kind: llm.KindCircuitOpen, RetryAfter: time.Second, Err: errOpen}
	}
	return b.epoch, nil
}

func (b *Breaker) done(epoch int, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if epoch != b.epoch {
		return
	}
	switch outcome(err) {
	case unknown:
		if b.state == HalfOpen {
			// The caller gave up on the probe. The next call is a new one.
			b.openedAt = b.now().Add(-b.cooldown)
			b.to(Open)
		}
	case down:
		if b.failed++; b.failed >= b.failures { // so a failed probe opens it again
			b.openedAt = b.now()
			b.to(Open)
		}
	case up:
		b.failed = 0
		if b.state == HalfOpen {
			b.to(Closed)
		}
	}
}

func (b *Breaker) to(s State) {
	b.state = s
	b.epoch++
	if b.logger != nil {
		b.logger.Warn("circuit changed", "circuit", b.name, "state", s.String(), "failures", b.failed)
	}
}

type health int

const (
	up health = iota
	down
	unknown
)

// outcome says what a call tells about the provider. Any answer, even a
// refusal or a rejected request, shows that it works. Being throttled counts
// as down, because more calls make it worse.
func outcome(err error) health {
	if err == nil {
		return up
	}
	switch llm.AsError(err).Kind {
	case llm.KindUnavailable, llm.KindTimeout, llm.KindRateLimited:
		return down
	case llm.KindCanceled:
		return unknown
	}
	return up
}

func call[T any](b *Breaker, f func() (T, error)) (out T, err error) {
	epoch, err := b.allow()
	if err != nil {
		return out, err
	}
	// A panic must not leave the circuit half open for good.
	err = &llm.Error{Kind: llm.KindCanceled}
	defer func() { b.done(epoch, err) }()
	out, err = f()
	return out, err
}

type provider struct {
	llm.Provider
	b *Breaker
}

// Provider puts b in front of p.
func Provider(p llm.Provider, b *Breaker) llm.Provider {
	if b == nil {
		return p
	}
	return provider{p, b}
}

func (p provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	return call(p.b, func() (llm.Response, error) { return p.Provider.Complete(ctx, req) })
}

type embedder struct {
	embed.Embedder
	b *Breaker
}

// Embedder puts b in front of e.
func Embedder(e embed.Embedder, b *Breaker) embed.Embedder {
	if b == nil {
		return e
	}
	return embedder{e, b}
}

func (e embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return call(e.b, func() ([][]float32, error) { return e.Embedder.Embed(ctx, texts) })
}
