package vocab

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// MemoryStore is an in-memory Store for tests. exists reports whether a
// datasource belongs to a tenant.
type MemoryStore struct {
	exists func(ctx context.Context, tenant, id string) bool
	mu     sync.Mutex
	recs   map[string]Record
}

// NewMemoryStore returns an empty store.
func NewMemoryStore(exists func(ctx context.Context, tenant, id string) bool) *MemoryStore {
	return &MemoryStore{exists: exists, recs: map[string]Record{}}
}

// Get implements Store.
func (m *MemoryStore) Get(ctx context.Context, tenant, id string) (Record, error) {
	if !m.exists(ctx, tenant, id) {
		return Record{}, ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec, ok := m.recs[id]; ok {
		rec.Terms = slices.Clone(rec.Terms)
		return rec, nil
	}
	return Record{DatasourceID: id, Terms: []Term{}}, nil
}

// Put implements Store.
func (m *MemoryStore) Put(ctx context.Context, tenant, id string, expected int, terms []Term, by schema.Actor) (Record, error) {
	if !m.exists(ctx, tenant, id) {
		return Record{}, ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.recs[id].Revision != expected {
		return Record{}, ErrRevisionConflict
	}
	now := time.Now().UTC()
	rec := Record{DatasourceID: id, Revision: expected + 1, Terms: slices.Clone(terms),
		UpdatedByApp: &by.App, UpdatedBySubject: &by.Subject, UpdatedAt: &now}
	m.recs[id] = rec
	return rec, nil
}
