package vocab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// PGStore stores vocabularies in the metadata database.
type PGStore struct{ pool *pgxpool.Pool }

// NewPGStore returns a Postgres-backed Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

// Get implements Store.
func (s *PGStore) Get(ctx context.Context, tenant, id string) (Record, error) {
	rec := Record{DatasourceID: id, Terms: []Term{}}
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT coalesce(v.revision, 0), v.document, v.updated_by_app, v.updated_by_subject, v.updated_at
	  FROM qb_meta.datasources d
	  LEFT JOIN qb_meta.vocabularies v ON v.tenant_id = d.tenant_id AND v.datasource_id = d.id
	  WHERE d.tenant_id = $1 AND d.id = $2`, tenant, id).
		Scan(&rec.Revision, &body, &rec.UpdatedByApp, &rec.UpdatedBySubject, &rec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("vocab: get: %w", err)
	}
	if body == nil {
		return rec, nil
	}
	if err := json.Unmarshal(body, &rec.Terms); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if rec.Terms, err = Normalize(rec.Terms); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	return rec, nil
}

// Put implements Store. It locks the datasource row, which serializes it
// with other metadata writers and with search index publication.
func (s *PGStore) Put(ctx context.Context, tenant, id string, expected int, terms []Term, by schema.Actor) (Record, error) {
	body, err := json.Marshal(terms)
	if err != nil {
		return Record{}, err
	}
	rec := Record{DatasourceID: id, Terms: terms}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM qb_meta.datasources WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenant, id).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("vocab: lock datasource: %w", err)
		}
		current := 0
		err = tx.QueryRow(ctx, `SELECT revision FROM qb_meta.vocabularies WHERE tenant_id = $1 AND datasource_id = $2`,
			tenant, id).Scan(&current)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("vocab: revision: %w", err)
		}
		if current != expected {
			return ErrRevisionConflict
		}
		err = tx.QueryRow(ctx, `INSERT INTO qb_meta.vocabularies
		  (tenant_id, datasource_id, revision, document, updated_by_app, updated_by_subject)
		  VALUES ($1, $2, $3, $4, $5, $6)
		  ON CONFLICT (datasource_id) DO UPDATE SET revision = EXCLUDED.revision, document = EXCLUDED.document,
		    updated_by_app = EXCLUDED.updated_by_app, updated_by_subject = EXCLUDED.updated_by_subject, updated_at = now()
		  RETURNING revision, updated_by_app, updated_by_subject, updated_at`,
			tenant, id, current+1, body, by.App, by.Subject).
			Scan(&rec.Revision, &rec.UpdatedByApp, &rec.UpdatedBySubject, &rec.UpdatedAt)
		if err != nil {
			return fmt.Errorf("vocab: put: %w", err)
		}
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	return rec, nil
}
