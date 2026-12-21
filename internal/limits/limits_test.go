package limits

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestGate(t *testing.T) {
	g := NewGate(3, 2)
	enter := func(tenant string, want error) func() {
		t.Helper()
		leave, err := g.Enter(tenant)
		if !errors.Is(err, want) {
			t.Fatalf("Enter(%s) = %v, want %v", tenant, err, want)
		}
		return leave
	}
	a := enter("a", nil)
	enter("a", nil)
	enter("a", ErrTenantFull)
	b := enter("b", nil)
	enter("b", ErrFull)
	enter("a", ErrTenantFull) // the tenant's own limit is named first
	if n, limit := g.Usage(); n != 3 || limit != 3 {
		t.Fatalf("usage %d of %d", n, limit)
	}
	a()
	enter("b", nil)
	b()
	enter("a", nil)
}

func TestGateNeverExceedsItsLimits(t *testing.T) {
	g := NewGate(8, 3)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			for range 200 {
				if leave, err := g.Enter(string(rune('a' + i%5))); err == nil {
					if n, _ := g.Usage(); n < 1 || n > 8 {
						t.Errorf("%d in use", n)
					}
					leave()
				}
			}
		})
	}
	wg.Wait()
	if n, _ := g.Usage(); n != 0 || len(g.tenants) != 0 {
		t.Errorf("%d slots and %d tenants left", n, len(g.tenants))
	}
}

func TestRate(t *testing.T) {
	now := time.Unix(1000, 0)
	r := NewRate(60, func() time.Time { return now })
	allowed := func(tenant string) (n int) {
		for range 100 {
			if ok, _ := r.Allow(tenant); ok {
				n++
			}
		}
		return n
	}
	if n := allowed("a"); n != 60 {
		t.Fatalf("%d at once, want a minute's worth", n)
	}
	if ok, wait := r.Allow("a"); ok || wait <= 0 || wait > time.Second {
		t.Fatalf("empty: %v, retry after %v", ok, wait)
	}
	if n := allowed("b"); n != 60 {
		t.Errorf("another tenant got %d", n)
	}
	now = now.Add(10 * time.Second)
	if n := allowed("a"); n != 10 {
		t.Errorf("%d after ten seconds, want 10", n)
	}
	now = now.Add(time.Hour)
	if n := allowed("a"); n != 60 {
		t.Errorf("%d after an hour, want no more than a minute's worth", n)
	}
	now = now.Add(-time.Hour) // a clock set back must not lock anyone out for long
	if _, wait := r.Allow("a"); wait > time.Second {
		t.Errorf("clock set back: wait %v", wait)
	}
}

func TestNoLimit(t *testing.T) {
	var g *Gate
	leave, err := g.Enter("a")
	if err != nil {
		t.Fatal(err)
	}
	leave()
	if NewRate(0, nil) != nil {
		t.Error("0 is not unlimited")
	}
	if ok, _ := NewRate(0, nil).Allow("a"); !ok {
		t.Error("refused without a limit")
	}
}
