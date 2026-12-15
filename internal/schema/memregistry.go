package schema

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// MemoryRegistry is an in-memory Registry for tests. Exists reports whether
// a datasource belongs to a tenant (wire it to the datasource store).
type MemoryRegistry struct {
	Exists func(ctx context.Context, tenant, id string) bool

	mu        sync.Mutex
	snapshots map[string][]storedSnapshot // datasource ID -> versions in order
	overrides map[string]OverridesRecord
}

type storedSnapshot struct {
	meta SnapshotMeta
	body []byte // stored encoded, like the database, so callers cannot mutate it
}

// NewMemoryRegistry returns an empty registry.
func NewMemoryRegistry(exists func(ctx context.Context, tenant, id string) bool) *MemoryRegistry {
	return &MemoryRegistry{Exists: exists, snapshots: map[string][]storedSnapshot{}, overrides: map[string]OverridesRecord{}}
}

func (m *MemoryRegistry) check(ctx context.Context, tenant, id string) error {
	if m.Exists == nil || !m.Exists(ctx, tenant, id) {
		return ErrNotFound
	}
	return nil
}

// PutSnapshot implements Registry.
func (m *MemoryRegistry) PutSnapshot(ctx context.Context, tenant, id, method string, doc Snapshot, by Actor) (SnapshotMeta, bool, error) {
	if err := m.check(ctx, tenant, id); err != nil {
		return SnapshotMeta{}, false, err
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return SnapshotMeta{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	versions := m.snapshots[id]
	meta := metaFor(id, len(versions)+1, method, doc, by)
	if n := len(versions); n > 0 && versions[n-1].meta.ContentSHA256 == meta.ContentSHA256 {
		return versions[n-1].meta, false, nil
	}
	meta.CreatedAt = time.Now().UTC()
	m.snapshots[id] = append(versions, storedSnapshot{meta: meta, body: body})
	return meta, true, nil
}

// GetSnapshot implements Registry.
func (m *MemoryRegistry) GetSnapshot(ctx context.Context, tenant, id string, version int) (SnapshotRecord, error) {
	if err := m.check(ctx, tenant, id); err != nil {
		return SnapshotRecord{}, err
	}
	m.mu.Lock()
	versions := m.snapshots[id]
	m.mu.Unlock()
	if len(versions) == 0 || version < 0 || version > len(versions) {
		return SnapshotRecord{}, ErrNotFound
	}
	if version == 0 {
		version = len(versions)
	}
	s := versions[version-1]
	return decodeStored(s.meta, s.body)
}

// ListSnapshots implements Registry.
func (m *MemoryRegistry) ListSnapshots(ctx context.Context, tenant, id string, limit, before int) ([]SnapshotMeta, int, error) {
	if err := m.check(ctx, tenant, id); err != nil {
		return nil, 0, err
	}
	m.mu.Lock()
	versions := m.snapshots[id]
	m.mu.Unlock()
	var out []SnapshotMeta
	for i := len(versions) - 1; i >= 0 && len(out) <= limit; i-- {
		if before == 0 || versions[i].meta.Version < before {
			out = append(out, versions[i].meta)
		}
	}
	return pageMeta(out, limit)
}

// GetOverrides implements Registry.
func (m *MemoryRegistry) GetOverrides(ctx context.Context, tenant, id string) (OverridesRecord, error) {
	if err := m.check(ctx, tenant, id); err != nil {
		return OverridesRecord{}, err
	}
	m.mu.Lock()
	rec, ok := m.overrides[id]
	m.mu.Unlock()
	if !ok {
		rec = OverridesRecord{DatasourceID: id}
		_ = ValidateOverrides(&rec.Overrides)
		return rec, nil
	}
	return copyOverrides(rec)
}

// PutOverrides implements Registry.
func (m *MemoryRegistry) PutOverrides(ctx context.Context, tenant, id string, expected int, o Overrides, by Actor) (OverridesRecord, error) {
	if err := m.check(ctx, tenant, id); err != nil {
		return OverridesRecord{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.overrides[id].Revision != expected {
		return OverridesRecord{}, ErrRevisionConflict
	}
	now := time.Now().UTC()
	app, subject := by.App, by.Subject
	rec := OverridesRecord{DatasourceID: id, Revision: expected + 1, Overrides: o,
		UpdatedByApp: &app, UpdatedBySubject: &subject, UpdatedAt: &now}
	cp, err := copyOverrides(rec)
	if err != nil {
		return OverridesRecord{}, err
	}
	m.overrides[id] = cp
	return copyOverrides(cp)
}

func copyOverrides(rec OverridesRecord) (OverridesRecord, error) {
	b, err := json.Marshal(rec.Overrides)
	if err != nil {
		return OverridesRecord{}, err
	}
	rec.Overrides = Overrides{}
	if err := json.Unmarshal(b, &rec.Overrides); err != nil {
		return OverridesRecord{}, err
	}
	_ = ValidateOverrides(&rec.Overrides)
	return rec, nil
}
