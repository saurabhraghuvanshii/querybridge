package datasource

import (
	"context"
	"sort"
	"sync"
	"time"
)

// MemoryStore is an in-memory Store with the same tenant-scoping semantics
// as PGStore. It is intended for tests and the contract test suite; it is
// not used by the gateway binary.
type MemoryStore struct {
	mu    sync.Mutex
	items map[string]Datasource
	now   func() time.Time
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{items: map[string]Datasource{}, now: func() time.Time { return time.Now().UTC() }}
}

// Create implements Store.
func (m *MemoryStore) Create(_ context.Context, ds Datasource) (Datasource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.items {
		if d.TenantID == ds.TenantID && d.Name == ds.Name {
			return Datasource{}, ErrConflict
		}
	}
	ds.CreatedAt = m.now()
	ds.UpdatedAt = ds.CreatedAt
	m.items[ds.ID] = ds
	return ds, nil
}

// Get implements Store.
func (m *MemoryStore) Get(_ context.Context, tenantID, id string) (Datasource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.items[id]
	if !ok || d.TenantID != tenantID {
		return Datasource{}, ErrNotFound
	}
	return d, nil
}

// List implements Store.
func (m *MemoryStore) List(_ context.Context, tenantID string, opts ListOptions) ([]Datasource, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var items []Datasource
	for _, d := range m.items {
		if d.TenantID == tenantID && d.ID > opts.After {
			items = append(items, d)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return page(items, opts.Limit)
}

// Update implements Store.
func (m *MemoryStore) Update(_ context.Context, tenantID, id string, u Update) (Datasource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.items[id]
	if !ok || d.TenantID != tenantID {
		return Datasource{}, ErrNotFound
	}
	if u.Description != nil {
		d.Description = *u.Description
	}
	if u.SetTenantColumn {
		d.TenantColumn = u.TenantColumn
	}
	if u.SetIntrospectionRef {
		d.IntrospectionCredentialRef = u.IntrospectionRef
	}
	d.UpdatedAt = m.now()
	m.items[id] = d
	return d, nil
}
