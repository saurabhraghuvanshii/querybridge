package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Store errors.
var (
	// ErrNotFound: the tenant has no such datasource.
	ErrNotFound = errors.New("policy: datasource not found")
	// ErrRevisionConflict: the policy changed since the caller read it.
	ErrRevisionConflict = errors.New("policy: revision conflict")
	// ErrIntegrity: a stored policy is not what was stored.
	ErrIntegrity = errors.New("policy: stored policy failed its integrity check")
)

// Record is a datasource's current policy. Revision 0 means that it has
// none; Policy is then nil.
type Record struct {
	DatasourceID     string     `json:"datasource_id"`
	Revision         int        `json:"revision"`
	SHA256           string     `json:"sha256,omitempty"`
	Policy           *Document  `json:"policy"`
	UpdatedByApp     *string    `json:"updated_by_application"`
	UpdatedBySubject *string    `json:"updated_by_subject"`
	UpdatedAt        *time.Time `json:"updated_at"`
}

// Store keeps policies. Every method is scoped by tenant. A policy cannot
// be deleted, only replaced: an API that removes one would silently turn
// protection off. Replaced revisions are kept.
type Store interface {
	Get(ctx context.Context, tenant, datasourceID string) (Record, error)
	// Put stores d, which must come from Decode, if expected is the current
	// revision.
	Put(ctx context.Context, tenant, datasourceID string, expected int, d Document, by schema.Actor) (Record, error)
}

// decodeStored checks a stored policy like a new one, so that a damaged row
// cannot be read as an empty or different policy.
func decodeStored(body []byte, sha string) (*Document, error) {
	d, err := Decode(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if d.Hash() != sha {
		return nil, ErrIntegrity
	}
	return &d, nil
}

// MemoryStore is a Store for tests.
type MemoryStore struct {
	exists func(ctx context.Context, tenant, id string) bool
	mu     sync.Mutex
	recs   map[string]Record
}

// NewMemoryStore returns an empty store. exists reports whether a
// datasource belongs to a tenant.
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
		return rec, nil
	}
	return Record{DatasourceID: id}, nil
}

// Put implements Store.
func (m *MemoryStore) Put(ctx context.Context, tenant, id string, expected int, d Document, by schema.Actor) (Record, error) {
	if !m.exists(ctx, tenant, id) {
		return Record{}, ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.recs[id].Revision != expected {
		return Record{}, ErrRevisionConflict
	}
	now := time.Now().UTC()
	rec := Record{DatasourceID: id, Revision: expected + 1, SHA256: d.Hash(), Policy: &d,
		UpdatedByApp: &by.App, UpdatedBySubject: &by.Subject, UpdatedAt: &now}
	m.recs[id] = rec
	return rec, nil
}

// PGStore keeps policies in the metadata database, one row per revision.
type PGStore struct{ pool *pgxpool.Pool }

// NewPGStore returns a Postgres-backed Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

// Get implements Store.
func (s *PGStore) Get(ctx context.Context, tenant, id string) (Record, error) {
	rec := Record{DatasourceID: id}
	var body []byte
	var sha *string
	err := s.pool.QueryRow(ctx, `SELECT coalesce(p.revision, 0), p.sha256, p.document, p.created_by_app, p.created_by_subject, p.created_at
	  FROM qb_meta.datasources d
	  LEFT JOIN LATERAL (SELECT * FROM qb_meta.policies p
	    WHERE p.tenant_id = d.tenant_id AND p.datasource_id = d.id ORDER BY p.revision DESC LIMIT 1) p ON true
	  WHERE d.tenant_id = $1 AND d.id = $2`, tenant, id).
		Scan(&rec.Revision, &sha, &body, &rec.UpdatedByApp, &rec.UpdatedBySubject, &rec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("policy: get: %w", err)
	}
	if rec.Revision == 0 {
		return rec, nil
	}
	if sha == nil {
		return Record{}, ErrIntegrity
	}
	if rec.Policy, err = decodeStored(body, *sha); err != nil {
		return Record{}, err
	}
	rec.SHA256 = *sha
	return rec, nil
}

// Put implements Store. It locks the datasource row, which serializes it
// with other metadata writers.
func (s *PGStore) Put(ctx context.Context, tenant, id string, expected int, d Document, by schema.Actor) (Record, error) {
	body, err := json.Marshal(d)
	if err != nil {
		return Record{}, err
	}
	rec := Record{DatasourceID: id, Revision: expected + 1, SHA256: d.Hash(), Policy: &d}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM qb_meta.datasources WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenant, id).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("policy: lock datasource: %w", err)
		}
		var current int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(revision), 0) FROM qb_meta.policies WHERE tenant_id = $1 AND datasource_id = $2`,
			tenant, id).Scan(&current); err != nil {
			return fmt.Errorf("policy: revision: %w", err)
		}
		if current != expected {
			return ErrRevisionConflict
		}
		if err := tx.QueryRow(ctx, `INSERT INTO qb_meta.policies
		  (tenant_id, datasource_id, revision, sha256, document, created_by_app, created_by_subject)
		  VALUES ($1, $2, $3, $4, $5, $6, $7)
		  RETURNING created_by_app, created_by_subject, created_at`,
			tenant, id, rec.Revision, rec.SHA256, string(body), by.App, by.Subject).
			Scan(&rec.UpdatedByApp, &rec.UpdatedBySubject, &rec.UpdatedAt); err != nil {
			return fmt.Errorf("policy: put: %w", err)
		}
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	return rec, nil
}
