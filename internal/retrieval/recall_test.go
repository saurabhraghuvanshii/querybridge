package retrieval_test

import (
	"context"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

type tally struct{ hit, total int }

func (t *tally) add(ok bool) {
	t.total++
	if ok {
		t.hit++
	}
}

func (t tally) rate() float64 {
	if t.total == 0 {
		return 1
	}
	return float64(t.hit) / float64(t.total)
}

type recall struct {
	resources, columns, vocab tally
	complete                  tally // questions with every needed resource
	byKind                    map[string]*tally
	missed                    []string
}

const (
	recallK          = 8
	recallMaxColumns = 40
)

func measure(t testing.TB, r *retrieval.Retriever, src retrieval.Source, qs []question, split string, k int) recall {
	t.Helper()
	out := recall{byKind: map[string]*tally{}}
	for _, q := range qs {
		if q.Split != split {
			continue
		}
		res, err := r.Retrieve(context.Background(), retrieval.Request{Scope: testScope, Schema: src.Schema, Entries: src.Entries, Question: q.Q})
		if err != nil || slices.Contains(res.Warnings, retrieval.WarnDegraded) || slices.Contains(res.Warnings, retrieval.WarnStale) {
			t.Fatalf("%q: %v %v", q.Q, err, res.Warnings)
		}
		sub := retrieval.Subset(src.Schema, res, k, recallMaxColumns)
		have := map[string]bool{}
		for _, sr := range sub.Resources {
			have[sr.ID] = true
			for _, c := range sr.Columns {
				have[sr.ID+"."+c.Name] = true
			}
		}
		for _, v := range res.Vocabulary {
			have[v.Resource+"."+v.Column+"="+v.Value] = true
		}
		var miss []string
		for _, l := range q.Resources {
			out.resources.add(have[l])
			if !have[l] {
				miss = append(miss, l)
			}
		}
		for _, l := range q.Columns {
			out.columns.add(have[l])
		}
		for _, l := range q.Vocab {
			out.vocab.add(have[l])
			if !have[l] {
				miss = append(miss, l)
			}
		}
		ok := !slices.ContainsFunc(q.Resources, func(l string) bool { return !have[l] })
		out.complete.add(ok)
		if out.byKind[q.Kind] == nil {
			out.byKind[q.Kind] = &tally{}
		}
		out.byKind[q.Kind].add(ok)
		if len(miss) > 0 {
			out.missed = append(out.missed, q.Kind+": "+q.Q+" -> "+strings.Join(miss, ", "))
		}
	}
	return out
}

// TestRecall is the retrieval quality gate. The numbers are for this small
// synthetic fixture and the offline spelling-based embedder; they say
// nothing about real schemas or real embedding models. Run with -v to see
// the full comparison.
func TestRecall(t *testing.T) {
	src, qs := corpus(t, 180)
	full, err := intent.RenderSchema(src.Schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("schema: %d resources, full rendering %d bytes", len(src.Schema.Resources), len(full))
	type method struct {
		name string
		r    *retrieval.Retriever
		min  float64 // resource recall floor at recallK, held-out questions
	}
	index := func(e embed.Embedder) *retrieval.Retriever {
		st := retrieval.NewMemoryStore()
		if _, err := retrieval.NewIndexer(e, st, 0, nil).Refresh(context.Background(), testScope,
			func(context.Context) (retrieval.Source, error) { return src, nil }); err != nil {
			t.Fatal(err)
		}
		return &retrieval.Retriever{Embedder: e, Store: st, QueryTimeout: time.Minute}
	}
	// Floors sit just below the first measured values; they catch
	// regressions and are not quality targets.
	methods := []method{{"lexical", &retrieval.Retriever{}, 0.75}, {"hybrid", index(embed.Local{}), 0.75}}
	if model := os.Getenv("QB_TEST_EMBED_MODEL"); model != "" { // opt-in: a real model on this machine
		dims, _ := strconv.Atoi(os.Getenv("QB_TEST_EMBED_DIMENSIONS"))
		base := os.Getenv("QB_TEST_EMBED_BASE_URL")
		if u, err := url.Parse(base); err != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
			t.Fatal("QB_TEST_EMBED_BASE_URL must be a loopback IP address")
		}
		methods = append(methods, method{model, index(embed.NewOpenAI(embed.OpenAIConfig{BaseURL: base, Model: model, Dimensions: dims})), 0})
	}
	for _, m := range methods {
		for _, split := range []string{"dev", "heldout"} {
			for _, k := range []int{4, recallK, 16} {
				got := measure(t, m.r, src, qs, split, k)
				t.Logf("%-8s %-8s k=%-2d resource recall %.2f (%d/%d), column recall %.2f (%d/%d), vocabulary recall %.2f (%d/%d), all resources found %d/%d",
					m.name, split, k, got.resources.rate(), got.resources.hit, got.resources.total, got.columns.rate(), got.columns.hit, got.columns.total,
					got.vocab.rate(), got.vocab.hit, got.vocab.total, got.complete.hit, got.complete.total)
				if k != recallK {
					continue
				}
				if split == "heldout" && got.resources.rate() < m.min {
					t.Errorf("%s: held-out resource recall@%d fell to %.2f, floor %.2f", m.name, k, got.resources.rate(), m.min)
				}
				if got.vocab.hit != got.vocab.total && m.min > 0 {
					t.Errorf("%s %s: vocabulary recall %d/%d; registered aliases must always resolve", m.name, split, got.vocab.hit, got.vocab.total)
				}
				for _, kind := range []string{"direct", "alias", "typo", "paraphrase", "join"} {
					if b := got.byKind[kind]; b != nil {
						t.Logf("    %-10s all resources found %d/%d", kind, b.hit, b.total)
					}
				}
				for _, s := range got.missed {
					t.Logf("    missed %s", s)
				}
			}
		}
		var bytes, n int
		var worst time.Duration
		for _, q := range qs {
			start := time.Now()
			res, err := m.r.Retrieve(context.Background(), retrieval.Request{Scope: testScope, Schema: src.Schema, Entries: src.Entries, Question: q.Q})
			worst = max(worst, time.Since(start))
			if err != nil {
				t.Fatal(err)
			}
			s, err := intent.RenderSchema(retrieval.Subset(src.Schema, res, recallK, recallMaxColumns), nil)
			if err != nil {
				t.Fatal(err)
			}
			bytes, n = bytes+len(s), n+1
		}
		if bytes/n > len(full)/10 {
			t.Errorf("%s: mean retrieved schema is %d of %d bytes", m.name, bytes/n, len(full))
		}
		t.Logf("%-8s mean retrieved schema %d bytes (%.1f%% of full); slowest retrieval %s", m.name, bytes/n, 100*float64(bytes/n)/float64(len(full)), worst.Round(time.Millisecond))
	}
}

// BenchmarkRetrieve measures lexical retrieval over a schema of the
// registry's maximum size, the worst case per request.
func BenchmarkRetrieve(b *testing.B) {
	for _, distractors := range []int{180, 1949} {
		src, qs := corpus(b, distractors)
		b.Run(strconv.Itoa(len(src.Schema.Resources))+"_resources", func(b *testing.B) {
			for i := 0; b.Loop(); i++ {
				if _, err := (&retrieval.Retriever{}).Retrieve(context.Background(), retrieval.Request{Scope: testScope,
					Schema: src.Schema, Entries: src.Entries, Question: qs[i%len(qs)].Q}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
