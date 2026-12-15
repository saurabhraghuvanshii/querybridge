package schema

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGRegistry stores the registry in the metadata database. All statements
// are parameterized and filter by tenant_id; composite foreign keys make a
// row of another tenant's datasource impossible.
type PGRegistry struct{ pool *pgxpool.Pool }

// NewPGRegistry returns a Postgres-backed Registry.
func NewPGRegistry(pool *pgxpool.Pool) *PGRegistry { return &PGRegistry{pool: pool} }

const metaColumns = `datasource_id, version, content_sha256, format, method, resource_count,
  relationship_count, warning_count, created_by_app, created_by_subject, created_at`

func scanMeta(row pgx.Row, extra ...any) (SnapshotMeta, error) {
	var m SnapshotMeta
	dest := append([]any{&m.DatasourceID, &m.Version, &m.ContentSHA256, &m.Format, &m.Method,
		&m.ResourceCount, &m.RelationshipCount, &m.WarningCount, &m.CreatedByApp, &m.CreatedBySubject,
		&m.CreatedAt}, extra...)
	return m, row.Scan(dest...)
}

// lockDatasource locks the tenant's datasource row for the rest of tx,
// serializing writers per datasource.
func lockDatasource(ctx context.Context, tx pgx.Tx, tenant, id string) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM qb_meta.datasources WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		tenant, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// PutSnapshot implements Registry.
func (r *PGRegistry) PutSnapshot(ctx context.Context, tenant, id, method string, doc Snapshot, by Actor) (SnapshotMeta, bool, error) {
	body, err := json.Marshal(doc)
	if err != nil {
		return SnapshotMeta{}, false, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return SnapshotMeta{}, false, fmt.Errorf("schema: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockDatasource(ctx, tx, tenant, id); err != nil {
		return SnapshotMeta{}, false, err
	}
	latest, err := scanMeta(tx.QueryRow(ctx, `SELECT `+metaColumns+` FROM qb_meta.schema_snapshots
	  WHERE tenant_id = $1 AND datasource_id = $2 ORDER BY version DESC LIMIT 1`, tenant, id))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		latest = SnapshotMeta{}
	case err != nil:
		return SnapshotMeta{}, false, fmt.Errorf("schema: latest: %w", err)
	}
	m := metaFor(id, latest.Version+1, method, doc, by)
	if latest.Version > 0 && latest.ContentSHA256 == m.ContentSHA256 {
		return latest, false, nil
	}
	out, err := scanMeta(tx.QueryRow(ctx, `INSERT INTO qb_meta.schema_snapshots
	  (tenant_id, datasource_id, version, content_sha256, format, method, resource_count,
	   relationship_count, warning_count, document, created_by_app, created_by_subject)
	  VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	  RETURNING `+metaColumns,
		tenant, id, m.Version, m.ContentSHA256, m.Format, m.Method, m.ResourceCount,
		m.RelationshipCount, m.WarningCount, body, m.CreatedByApp, m.CreatedBySubject))
	if err != nil {
		return SnapshotMeta{}, false, fmt.Errorf("schema: insert snapshot: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SnapshotMeta{}, false, fmt.Errorf("schema: commit: %w", err)
	}
	return out, true, nil
}

// GetSnapshot implements Registry. The stored document is re-hashed and
// must match content_sha256 (fails closed on tampering or corruption).
func (r *PGRegistry) GetSnapshot(ctx context.Context, tenant, id string, version int) (SnapshotRecord, error) {
	var body []byte
	q := `SELECT ` + metaColumns + `, document FROM qb_meta.schema_snapshots
	  WHERE tenant_id = $1 AND datasource_id = $2 AND ($3 = 0 OR version = $3)
	  ORDER BY version DESC LIMIT 1`
	m, err := scanMeta(r.pool.QueryRow(ctx, q, tenant, id, version), &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return SnapshotRecord{}, ErrNotFound
	}
	if err != nil {
		return SnapshotRecord{}, fmt.Errorf("schema: get snapshot: %w", err)
	}
	return decodeStored(m, body)
}

func decodeStored(m SnapshotMeta, body []byte) (SnapshotRecord, error) {
	var doc Snapshot
	if err := json.Unmarshal(body, &doc); err != nil {
		return SnapshotRecord{}, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if ContentHash(doc) != m.ContentSHA256 {
		return SnapshotRecord{}, ErrIntegrity
	}
	return SnapshotRecord{SnapshotMeta: m, Document: doc}, nil
}

// ListSnapshots implements Registry.
func (r *PGRegistry) ListSnapshots(ctx context.Context, tenant, id string, limit, before int) ([]SnapshotMeta, int, error) {
	if _, err := r.datasourceExists(ctx, tenant, id); err != nil {
		return nil, 0, err
	}
	rows, err := r.pool.Query(ctx, `SELECT `+metaColumns+` FROM qb_meta.schema_snapshots
	  WHERE tenant_id = $1 AND datasource_id = $2 AND ($3 = 0 OR version < $3)
	  ORDER BY version DESC LIMIT $4`, tenant, id, before, limit+1)
	if err != nil {
		return nil, 0, fmt.Errorf("schema: list snapshots: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SnapshotMeta, error) { return scanMeta(row) })
	if err != nil {
		return nil, 0, fmt.Errorf("schema: list snapshots: %w", err)
	}
	return pageMeta(items, limit)
}

func pageMeta(items []SnapshotMeta, limit int) ([]SnapshotMeta, int, error) {
	if len(items) > limit {
		items = items[:limit]
		return items, items[len(items)-1].Version, nil
	}
	return items, 0, nil
}

func (r *PGRegistry) datasourceExists(ctx context.Context, tenant, id string) (bool, error) {
	var one int
	err := r.pool.QueryRow(ctx, `SELECT 1 FROM qb_meta.datasources WHERE tenant_id = $1 AND id = $2`, tenant, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("schema: datasource lookup: %w", err)
	}
	return true, nil
}

// GetOverrides implements Registry.
func (r *PGRegistry) GetOverrides(ctx context.Context, tenant, id string) (OverridesRecord, error) {
	if _, err := r.datasourceExists(ctx, tenant, id); err != nil {
		return OverridesRecord{}, err
	}
	rec := OverridesRecord{DatasourceID: id}
	var body []byte
	err := r.pool.QueryRow(ctx, `SELECT revision, document, updated_by_app, updated_by_subject, updated_at
	  FROM qb_meta.schema_overrides WHERE tenant_id = $1 AND datasource_id = $2`, tenant, id).
		Scan(&rec.Revision, &body, &rec.UpdatedByApp, &rec.UpdatedBySubject, &rec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		rec.Overrides = Overrides{}
		_ = ValidateOverrides(&rec.Overrides)
		return rec, nil
	}
	if err != nil {
		return OverridesRecord{}, fmt.Errorf("schema: get overrides: %w", err)
	}
	if err := json.Unmarshal(body, &rec.Overrides); err != nil {
		return OverridesRecord{}, fmt.Errorf("%w: overrides: %v", ErrIntegrity, err)
	}
	if err := ValidateOverrides(&rec.Overrides); err != nil {
		return OverridesRecord{}, fmt.Errorf("%w: overrides: %v", ErrIntegrity, err)
	}
	return rec, nil
}

// PutOverrides implements Registry.
func (r *PGRegistry) PutOverrides(ctx context.Context, tenant, id string, expected int, o Overrides, by Actor) (OverridesRecord, error) {
	body, err := json.Marshal(o)
	if err != nil {
		return OverridesRecord{}, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return OverridesRecord{}, fmt.Errorf("schema: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockDatasource(ctx, tx, tenant, id); err != nil {
		return OverridesRecord{}, err
	}
	var current int
	err = tx.QueryRow(ctx, `SELECT revision FROM qb_meta.schema_overrides WHERE tenant_id = $1 AND datasource_id = $2`,
		tenant, id).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return OverridesRecord{}, fmt.Errorf("schema: overrides revision: %w", err)
	}
	if current != expected {
		return OverridesRecord{}, ErrRevisionConflict
	}
	rec := OverridesRecord{DatasourceID: id, Overrides: o}
	err = tx.QueryRow(ctx, `INSERT INTO qb_meta.schema_overrides
	  (tenant_id, datasource_id, revision, document, updated_by_app, updated_by_subject)
	  VALUES ($1, $2, $3, $4, $5, $6)
	  ON CONFLICT (datasource_id) DO UPDATE SET revision = EXCLUDED.revision, document = EXCLUDED.document,
	    updated_by_app = EXCLUDED.updated_by_app, updated_by_subject = EXCLUDED.updated_by_subject, updated_at = now()
	  RETURNING revision, updated_by_app, updated_by_subject, updated_at`,
		tenant, id, current+1, body, by.App, by.Subject).
		Scan(&rec.Revision, &rec.UpdatedByApp, &rec.UpdatedBySubject, &rec.UpdatedAt)
	if err != nil {
		return OverridesRecord{}, fmt.Errorf("schema: put overrides: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return OverridesRecord{}, fmt.Errorf("schema: commit: %w", err)
	}
	return rec, nil
}
