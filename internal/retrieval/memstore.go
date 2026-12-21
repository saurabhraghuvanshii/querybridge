package retrieval

import (
	"cmp"
	"context"
	"math"
	"slices"
	"sync"
	"time"
)

// MemoryStore is an in-memory Store for tests. Latest, when set, returns
// the datasource's current source for Publish's staleness check.
type MemoryStore struct {
	Latest func(ctx context.Context, sc Scope) (SourceRef, error)

	mu     sync.Mutex
	vecs   map[memKey][]float32
	states map[Scope]IndexState
}

type memKey struct {
	Scope
	embedder, sha string
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{vecs: map[memKey][]float32{}, states: map[Scope]IndexState{}}
}

// Search implements Store.
func (m *MemoryStore) Search(_ context.Context, sc Scope, embedder string, q []float32, allowed []string, k int) ([]Hit, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var hits []Hit
	for _, sha := range allowed {
		if v, ok := m.vecs[memKey{sc, embedder, sha}]; ok {
			hits = append(hits, Hit{sha, cosine(q, v)})
		}
	}
	found := len(hits)
	slices.SortFunc(hits, func(a, b Hit) int {
		return cmp.Or(cmp.Compare(b.Similarity, a.Similarity), cmp.Compare(a.SHA, b.SHA))
	})
	return hits[:min(k, found)], found, nil
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot, na, nb = dot+x*y, na+x*x, nb+y*y
	}
	return dot / math.Sqrt(na*nb)
}

// Existing implements Store.
func (m *MemoryStore) Existing(_ context.Context, sc Scope, embedder string, shas []string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, sha := range shas {
		if _, ok := m.vecs[memKey{sc, embedder, sha}]; ok {
			out = append(out, sha)
		}
	}
	return out, nil
}

// Upsert implements Store.
func (m *MemoryStore) Upsert(_ context.Context, sc Scope, embedder string, shas []string, vecs [][]float32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, sha := range shas {
		m.vecs[memKey{sc, embedder, sha}] = slices.Clone(vecs[i])
	}
	return nil
}

// Publish implements Store.
func (m *MemoryStore) Publish(ctx context.Context, sc Scope, embedder string, source SourceRef, keep []string) (IndexState, error) {
	if m.Latest != nil {
		cur, err := m.Latest(ctx, sc)
		if err != nil {
			return IndexState{}, err
		}
		if !cur.equal(source) {
			return IndexState{}, ErrSourceChanged
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := make(map[string]bool, len(keep))
	for _, s := range keep {
		kept[s] = true
	}
	for k := range m.vecs {
		if k.Scope == sc && (k.embedder != embedder || !kept[k.sha]) {
			delete(m.vecs, k)
		}
	}
	st := IndexState{Embedder: embedder, Source: source, RefreshedAt: time.Now().UTC()}
	m.states[sc] = st
	return st, nil
}

// State implements Store.
func (m *MemoryStore) State(_ context.Context, sc Scope) (IndexState, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.states[sc]
	return st, ok, nil
}
