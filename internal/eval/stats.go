package eval

import (
	"math"
	"slices"
	"time"
)

// Metric is one measured number with its sample size. For a share, Value is
// the mean over N cases and the interval is a 95% Wilson interval. The
// wordings of one intent are not independent, so the interval is computed
// for Intents, not for N. For values between 0 and 1 that are not just 0
// or 1 it is wider than necessary.
type Metric struct {
	Name    string  `json:"name"`
	Value   float64 `json:"value"`
	N       int     `json:"n"`
	Intents int     `json:"intents,omitempty"`
	Low     float64 `json:"ci95_low,omitempty"`
	High    float64 `json:"ci95_high,omitempty"`
	// Lower: smaller is better. Otherwise larger is.
	Lower bool `json:"lower_is_better,omitempty"`
	// Bytes: Value is a mean size, not a share.
	Bytes bool `json:"bytes,omitempty"`
}

// sample collects one value per case.
type sample struct {
	sum     float64
	n       int
	intents map[string]bool
}

func (s *sample) add(intent string, v float64) {
	if s.intents == nil {
		s.intents = map[string]bool{}
	}
	s.sum += v
	s.n++
	s.intents[intent] = true
}

func (s *sample) ok(intent string, v bool) {
	if v {
		s.add(intent, 1)
	} else {
		s.add(intent, 0)
	}
}

func (s *sample) share(name string) Metric {
	m := Metric{Name: name, N: s.n, Intents: len(s.intents)}
	if s.n > 0 {
		m.Value = round(s.sum / float64(s.n))
		m.Low, m.High = wilson(m.Value, len(s.intents))
	}
	return m
}

func (s *sample) size(name string) Metric {
	m := Metric{Name: name, N: s.n, Intents: len(s.intents), Lower: true, Bytes: true}
	if s.n > 0 {
		m.Value = math.Round(s.sum / float64(s.n))
	}
	return m
}

func round(v float64) float64 { return math.Round(v*1e4) / 1e4 }

const z95 = 1.959964

// wilson returns the 95% score interval of a share p of n observations.
func wilson(p float64, n int) (low, high float64) {
	if n == 0 {
		return 0, 1
	}
	f := float64(n)
	mid := (p + z95*z95/(2*f)) / (1 + z95*z95/f)
	half := z95 / (1 + z95*z95/f) * math.Sqrt(p*(1-p)/f+z95*z95/(4*f*f))
	return round(max(0, mid-half)), round(min(1, mid+half))
}

// Quantile is a percentile of measured durations. Its interval comes from
// the ranks a binomial distribution allows; it is missing when the sample
// is too small to have one.
type Quantile struct {
	P      int      `json:"p"`
	MS     float64  `json:"ms"`
	LowMS  *float64 `json:"ci95_low_ms"`
	HighMS *float64 `json:"ci95_high_ms"`
}

// Timing summarizes durations.
type Timing struct {
	Name      string     `json:"name"`
	N         int        `json:"n"`
	Quantiles []Quantile `json:"quantiles"`
}

func timing(name string, ds []time.Duration) Timing {
	t := Timing{Name: name, N: len(ds)}
	if len(ds) == 0 {
		return t
	}
	ds = slices.Sorted(slices.Values(ds))
	at := func(rank int) float64 { return math.Round(ds[rank-1].Seconds()*1e6) / 1e3 } // rank from 1
	n := float64(len(ds))
	for _, p := range []int{50, 95, 99} {
		q := float64(p) / 100
		o := Quantile{P: p, MS: at(max(1, int(math.Ceil(q*n))))}
		spread := z95 * math.Sqrt(n*q*(1-q))
		if lo, hi := int(math.Floor(n*q-spread)), int(math.Ceil(n*q+spread))+1; lo >= 1 && hi <= len(ds) {
			l, h := at(lo), at(hi)
			o.LowMS, o.HighMS = &l, &h
		}
		t.Quantiles = append(t.Quantiles, o)
	}
	return t
}
