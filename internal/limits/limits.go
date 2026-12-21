// Package limits bounds how much of the gateway one tenant, and all tenants
// together, can use. Everything is counted in memory, so each gateway
// process has limits of its own.
package limits

import (
	"errors"
	"math"
	"sync"
	"time"
)

// Why Gate.Enter refused.
var (
	ErrFull       = errors.New("limits: all slots are in use")
	ErrTenantFull = errors.New("limits: all slots of the tenant are in use")
)

// Gate bounds work in progress, in total and per tenant. It refuses at once
// instead of queueing: requests that wait hold memory and connections, and
// their clients may have given up. A nil Gate lets everything in.
type Gate struct {
	total, perTenant int

	mu      sync.Mutex
	running int
	tenants map[string]int
}

// NewGate returns a Gate with total slots, of which a tenant gets perTenant.
func NewGate(total, perTenant int) *Gate {
	return &Gate{total: total, perTenant: perTenant, tenants: map[string]int{}}
}

// Enter takes a slot. leave gives it back and must be called once.
func (g *Gate) Enter(tenant string) (leave func(), err error) {
	if g == nil {
		return func() {}, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// The tenant's own limit first: it is the answer that helps the caller.
	if g.tenants[tenant] >= g.perTenant {
		return nil, ErrTenantFull
	}
	if g.running >= g.total {
		return nil, ErrFull
	}
	g.running++
	g.tenants[tenant]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.running--
		if g.tenants[tenant]--; g.tenants[tenant] == 0 {
			delete(g.tenants, tenant)
		}
	}, nil
}

// Usage returns the slots in use and their number.
func (g *Gate) Usage() (inUse, limit int) {
	if g == nil {
		return 0, 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running, g.total
}

// Rate is a token bucket per tenant that holds one minute's worth: a tenant
// may use its minute at once and then gets it back evenly. A nil Rate allows
// everything.
type Rate struct {
	perMinute float64
	now       func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket // tenants come from the key file, so there are few
}

type bucket struct {
	tokens float64
	at     time.Time
}

// NewRate returns a Rate, or nil (no limit) when perMinute is 0. now is the
// clock, time.Now when nil.
func NewRate(perMinute int, now func() time.Time) *Rate {
	if perMinute <= 0 {
		return nil
	}
	if now == nil {
		now = time.Now
	}
	return &Rate{perMinute: float64(perMinute), now: now, buckets: map[string]*bucket{}}
}

// Allow uses one request of the tenant's budget. When there is none left,
// retryAfter says when there will be.
func (r *Rate) Allow(tenant string) (ok bool, retryAfter time.Duration) {
	if r == nil {
		return true, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	b := r.buckets[tenant]
	if b == nil {
		b = &bucket{tokens: r.perMinute, at: now}
		r.buckets[tenant] = b
	}
	if d := now.Sub(b.at); d > 0 {
		b.tokens = math.Min(r.perMinute, b.tokens+d.Minutes()*r.perMinute)
		b.at = now
	}
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / r.perMinute * float64(time.Minute))
	}
	b.tokens--
	return true, 0
}
