package breaker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// stub is a provider whose answer the test sets.
type stub struct {
	*llm.FakeProvider
	calls atomic.Int32
	do    func() error
}

func (s *stub) Complete(context.Context, llm.Request) (llm.Response, error) {
	s.calls.Add(1)
	return llm.Response{Text: "answer"}, s.do()
}

type clock struct{ t time.Time }

func setup(failures int) (*stub, llm.Provider, *Breaker, *clock, *strings.Builder) {
	c, log := &clock{time.Unix(1000, 0)}, &strings.Builder{}
	b := New("model", failures, time.Minute, slog.New(slog.NewTextHandler(log, nil)))
	b.now = func() time.Time { return c.t }
	s := &stub{do: func() error { return nil }}
	return s, Provider(s, b), b, c, log
}

func ask(p llm.Provider) error {
	_, err := p.Complete(context.Background(), llm.Request{})
	return err
}

func fails(k llm.Kind) func() error { return func() error { return &llm.Error{Kind: k} } }

func kindOf(err error) llm.Kind { return llm.AsError(err).Kind }

func TestOpensAndRecovers(t *testing.T) {
	s, p, b, c, log := setup(3)
	s.do = fails(llm.KindUnavailable)
	_, _ = ask(p), ask(p)
	s.do = func() error { return nil }
	if err := ask(p); err != nil || b.State() != Closed { // a success starts the count again
		t.Fatal(err, b.State())
	}
	s.do = fails(llm.KindTimeout)
	for range 3 {
		if k := kindOf(ask(p)); k != llm.KindTimeout {
			t.Fatalf("closed circuit changed the error to %s", k)
		}
	}
	if b.State() != Open {
		t.Fatal("not open after 3 failures")
	}
	before := s.calls.Load()
	c.t = c.t.Add(20 * time.Second)
	err := llm.AsError(ask(p))
	if err.Kind != llm.KindCircuitOpen || err.RetryAfter != 40*time.Second || err.Retryable() || s.calls.Load() != before {
		t.Fatalf("open: %+v, %d calls", err, s.calls.Load()-before)
	}

	c.t = c.t.Add(40 * time.Second)
	if k := kindOf(ask(p)); k != llm.KindTimeout || b.State() != Open { // one failed probe is enough
		t.Fatal(k, b.State())
	}
	if k := kindOf(ask(p)); k != llm.KindCircuitOpen {
		t.Fatal("a failed probe did not start a new cooldown:", k)
	}
	c.t = c.t.Add(time.Minute)
	s.do = func() error { return nil }
	if err := ask(p); err != nil || b.State() != Closed {
		t.Fatal(err, b.State())
	}
	for _, want := range []string{"circuit=model state=open", "state=half_open", "state=closed"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("not logged: %s", want)
		}
	}
}

func TestWhatCountsAsDown(t *testing.T) {
	for k, down := range map[llm.Kind]bool{
		llm.KindUnavailable: true, llm.KindTimeout: true, llm.KindRateLimited: true,
		llm.KindRefused: false, llm.KindTruncated: false, llm.KindMisconfigured: false, llm.KindCanceled: false,
	} {
		s, p, b, _, _ := setup(2)
		s.do = fails(k)
		_, _ = ask(p), ask(p)
		if got := b.State() == Open; got != down {
			t.Errorf("%s: open %v, want %v", k, got, down)
		}
	}
	// A caller that gives up says nothing: it neither counts nor resets.
	s, p, b, _, _ := setup(2)
	for _, k := range []llm.Kind{llm.KindUnavailable, llm.KindCanceled, llm.KindUnavailable} {
		s.do = fails(k)
		_ = ask(p)
	}
	if b.State() != Open {
		t.Error("a canceled call reset the count")
	}
}

func TestOneProbe(t *testing.T) {
	s, p, b, c, _ := setup(1)
	s.do = fails(llm.KindUnavailable)
	_ = ask(p)
	c.t = c.t.Add(time.Minute)
	started, release := make(chan struct{}), make(chan struct{})
	s.do = func() error { close(started); <-release; return nil }
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := ask(p); err != nil {
			t.Error("probe:", err)
		}
	})
	<-started
	if b.State() != HalfOpen {
		t.Error(b.State())
	}
	for range 10 {
		if k := kindOf(ask(p)); k != llm.KindCircuitOpen {
			t.Errorf("a second call went through: %s", k)
		}
	}
	close(release)
	wg.Wait()
	if b.State() != Closed || s.calls.Load() != 2 {
		t.Error(b.State(), s.calls.Load())
	}
}

// TestLostProbe: a probe that ends without a result must not leave the
// circuit half open, where nothing gets through.
func TestLostProbe(t *testing.T) {
	for name, do := range map[string]func() error{
		"canceled": fails(llm.KindCanceled),
		"panic":    func() error { panic("boom") },
	} {
		s, p, b, c, _ := setup(1)
		s.do = fails(llm.KindUnavailable)
		_ = ask(p)
		c.t = c.t.Add(time.Minute)
		s.do = do
		func() {
			defer func() { _ = recover() }()
			_ = ask(p)
		}()
		if b.State() != Open {
			t.Errorf("%s: %s after the probe", name, b.State())
		}
		s.do = func() error { return nil }
		if err := ask(p); err != nil || b.State() != Closed {
			t.Errorf("%s: %v, %s", name, err, b.State())
		}
	}
}

// TestLateAnswers: calls from before the outage must not change the state.
func TestLateAnswers(t *testing.T) {
	_, _, b, c, _ := setup(1)
	early, _ := b.allow()
	b.done(early, &llm.Error{Kind: llm.KindUnavailable})
	c.t = c.t.Add(time.Minute)
	if _, err := b.allow(); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{nil, &llm.Error{Kind: llm.KindUnavailable}} {
		if b.done(early, err); b.State() != HalfOpen {
			t.Fatalf("an old answer (%v) decided instead of the probe: %s", err, b.State())
		}
	}
}

func TestConcurrent(t *testing.T) {
	_, _, b, _, _ := setup(3)
	b.cooldown = time.Microsecond
	b.now = time.Now
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			for n := range 200 {
				_, _ = call(b, func() (int, error) {
					if (i+n)%3 == 0 {
						return 0, errors.Join(&llm.Error{Kind: llm.KindUnavailable})
					}
					return 1, nil
				})
			}
		})
	}
	wg.Wait()
	time.Sleep(time.Millisecond)
	if _, err := call(b, func() (int, error) { return 1, nil }); err != nil {
		t.Error("stuck:", err)
	}
}

func TestOff(t *testing.T) {
	s := &stub{}
	if b := New("model", 0, time.Minute, nil); b != nil || Provider(s, b) != llm.Provider(s) || Embedder(embed.Local{}, b) != embed.Embedder(embed.Local{}) {
		t.Error("0 failures is not off")
	}
}

type failingEmbedder struct{ embed.Local }

func (failingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, &llm.Error{Kind: llm.KindUnavailable}
}

func TestEmbedder(t *testing.T) {
	b := New("embedder", 1, time.Minute, nil)
	e := Embedder(failingEmbedder{}, b)
	_, _ = e.Embed(context.Background(), []string{"a"})
	if _, err := e.Embed(context.Background(), []string{"a"}); kindOf(err) != llm.KindCircuitOpen {
		t.Error(err)
	}
	if e.ID() != (embed.Local{}).ID() {
		t.Error("the breaker hides the embedder's ID")
	}
}
