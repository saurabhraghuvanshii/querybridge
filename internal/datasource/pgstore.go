package datasource

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore stores datasources in the metadata database (qb_meta.datasources).
// All statements are parameterized and filter by tenant_id.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore returns a Postgres-backed Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

const columns = `id, tenant_id, name, kind, mode, credential_ref, introspection_credential_ref, tenant_column,
  description, created_by_app, created_by_subject, created_at, updated_at`

func scan(row pgx.Row) (Datasource, error) {
	var d Datasource
	err := row.Scan(&d.ID, &d.TenantID, &d.Name, &d.Kind, &d.Mode, &d.CredentialRef, &d.IntrospectionCredentialRef, &d.TenantColumn, &d.Description,
		&d.CreatedByApp, &d.CreatedBySubject, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}

// Create inserts ds. created_at/updated_at are assigned by the database.
func (s *PGStore) Create(ctx context.Context, ds Datasource) (Datasource, error) {
	row := s.pool.QueryRow(ctx, `INSERT INTO qb_meta.datasources
	  (id, tenant_id, name, kind, mode, credential_ref, introspection_credential_ref, tenant_column,
	   description, created_by_app, created_by_subject)
	  VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	  RETURNING `+columns,
		ds.ID, ds.TenantID, ds.Name, ds.Kind, ds.Mode, ds.CredentialRef, ds.IntrospectionCredentialRef,
		ds.TenantColumn, ds.Description, ds.CreatedByApp, ds.CreatedBySubject)
	out, err := scan(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Datasource{}, ErrConflict
		}
		return Datasource{}, fmt.Errorf("datasource: insert: %w", err)
	}
	return out, nil
}

// Get returns one datasource of tenantID. Another tenant's ID is ErrNotFound.
func (s *PGStore) Get(ctx context.Context, tenantID, id string) (Datasource, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+columns+` FROM qb_meta.datasources WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	d, err := scan(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Datasource{}, ErrNotFound
	}
	if err != nil {
		return Datasource{}, fmt.Errorf("datasource: get: %w", err)
	}
	return d, nil
}

// List returns up to opts.Limit datasources ordered by ID after opts.After.
func (s *PGStore) List(ctx context.Context, tenantID string, opts ListOptions) ([]Datasource, string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+columns+` FROM qb_meta.datasources
		 WHERE tenant_id = $1 AND id > $2 ORDER BY id LIMIT $3`,
		tenantID, opts.After, opts.Limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("datasource: list: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Datasource, error) { return scan(r) })
	if err != nil {
		return nil, "", fmt.Errorf("datasource: list: %w", err)
	}
	return page(items, opts.Limit)
}

// Update applies u to one datasource of tenantID.
func (s *PGStore) Update(ctx context.Context, tenantID, id string, u Update) (Datasource, error) {
	row := s.pool.QueryRow(ctx, `UPDATE qb_meta.datasources SET
	    description = coalesce($3, description),
	    introspection_credential_ref = CASE WHEN $4 THEN $5 ELSE introspection_credential_ref END,
	    tenant_column = CASE WHEN $6 THEN $7 ELSE tenant_column END,
	    updated_at = now()
	  WHERE tenant_id = $1 AND id = $2
	  RETURNING `+columns, tenantID, id, u.Description, u.SetIntrospectionRef, u.IntrospectionRef,
		u.SetTenantColumn, u.TenantColumn)
	d, err := scan(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Datasource{}, ErrNotFound
	}
	if err != nil {
		return Datasource{}, fmt.Errorf("datasource: update: %w", err)
	}
	return d, nil
}

func page(items []Datasource, limit int) ([]Datasource, string, error) {
	if len(items) > limit {
		items = items[:limit]
		return items, items[len(items)-1].ID, nil
	}
	return items, "", nil
}
