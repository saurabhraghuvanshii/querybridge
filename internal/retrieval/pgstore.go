package retrieval

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore keeps embeddings in the metadata database with pgvector.
//
// Search is an exact scan of one datasource's allowed vectors, not an
// approximate index: approximate indexes filter after finding neighbours
// and so lose recall exactly when filtering by datasource and permission
// matters. A datasource has thousands of chunks, not millions; docs/benchmarks
// has the numbers.
type PGStore struct{ pool *pgxpool.Pool }

// NewPGStore returns a Postgres-backed Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

// Search implements Store. The question's vector is a subquery so that
// PostgreSQL reads its text once: without it, every row does, which took
// far longer than comparing the vectors.
func (s *PGStore) Search(ctx context.Context, sc Scope, embedder string, q []float32, allowed []string, k int) ([]Hit, int, error) {
	rows, err := s.pool.Query(ctx, `WITH eligible AS MATERIALIZED (
	    SELECT content_sha256, embedding FROM qb_meta.search_embeddings
	    WHERE tenant_id = $1 AND datasource_id = $2 AND embedder = $3 AND content_sha256 = ANY($4::text[])
	  )
	  SELECT content_sha256, 1 - (embedding OPERATOR(public.<=>) (SELECT $5::text::public.vector)) AS similarity, count(*) OVER ()
	  FROM eligible ORDER BY similarity DESC, content_sha256 LIMIT $6`,
		sc.Tenant, sc.DatasourceID, embedder, allowed, vectorLiteral(q), k)
	if err != nil {
		return nil, 0, fmt.Errorf("retrieval: search: %w", err)
	}
	found := 0
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (h Hit, err error) {
		return h, row.Scan(&h.SHA, &h.Similarity, &found)
	})
	if err != nil {
		return nil, 0, fmt.Errorf("retrieval: search: %w", err)
	}
	return hits, found, nil
}

// Existing implements Store.
func (s *PGStore) Existing(ctx context.Context, sc Scope, embedder string, shas []string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT content_sha256 FROM qb_meta.search_embeddings
	  WHERE tenant_id = $1 AND datasource_id = $2 AND embedder = $3 AND content_sha256 = ANY($4::text[])`,
		sc.Tenant, sc.DatasourceID, embedder, shas)
	if err != nil {
		return nil, fmt.Errorf("retrieval: existing: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("retrieval: existing: %w", err)
	}
	return out, nil
}

// Upsert implements Store.
func (s *PGStore) Upsert(ctx context.Context, sc Scope, embedder string, shas []string, vecs [][]float32) error {
	lits := make([]string, len(vecs))
	for i, v := range vecs {
		lits[i] = vectorLiteral(v)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO qb_meta.search_embeddings (tenant_id, datasource_id, embedder, content_sha256, embedding)
	  SELECT $1, $2, $3, u.sha, u.vec::public.vector FROM unnest($4::text[], $5::text[]) AS u (sha, vec)
	  ON CONFLICT (tenant_id, datasource_id, embedder, content_sha256) DO UPDATE SET embedding = EXCLUDED.embedding`,
		sc.Tenant, sc.DatasourceID, embedder, shas, lits)
	if err != nil {
		return fmt.Errorf("retrieval: upsert: %w", err)
	}
	return nil
}

// Publish implements Store. Every writer of the source metadata locks the
// datasource row, so the versions read here cannot change before commit.
func (s *PGStore) Publish(ctx context.Context, sc Scope, embedder string, source SourceRef, keep []string) (IndexState, error) {
	st := IndexState{Embedder: embedder, Source: source}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var cur SourceRef
		err := tx.QueryRow(ctx, `SELECT tenant_column FROM qb_meta.datasources WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			sc.Tenant, sc.DatasourceID).Scan(&cur.TenantColumn)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("retrieval: lock datasource: %w", err)
		}
		// A separate statement: it must take its snapshot after the lock.
		err = tx.QueryRow(ctx, `SELECT
		    (SELECT coalesce(max(version), 0) FROM qb_meta.schema_snapshots WHERE tenant_id = $1 AND datasource_id = $2),
		    (SELECT coalesce(max(revision), 0) FROM qb_meta.schema_overrides WHERE tenant_id = $1 AND datasource_id = $2),
		    (SELECT coalesce(max(revision), 0) FROM qb_meta.vocabularies WHERE tenant_id = $1 AND datasource_id = $2)`,
			sc.Tenant, sc.DatasourceID).Scan(&cur.SnapshotVersion, &cur.OverridesRevision, &cur.VocabularyRevision)
		if err != nil {
			return fmt.Errorf("retrieval: source versions: %w", err)
		}
		if !cur.equal(source) {
			return ErrSourceChanged
		}
		if _, err := tx.Exec(ctx, `DELETE FROM qb_meta.search_embeddings
		  WHERE tenant_id = $1 AND datasource_id = $2 AND (embedder <> $3 OR content_sha256 <> ALL($4::text[]))`,
			sc.Tenant, sc.DatasourceID, embedder, keep); err != nil {
			return fmt.Errorf("retrieval: delete stale: %w", err)
		}
		err = tx.QueryRow(ctx, `INSERT INTO qb_meta.search_indexes
		  (tenant_id, datasource_id, embedder, snapshot_version, overrides_revision, vocabulary_revision)
		  VALUES ($1, $2, $3, $4, $5, $6)
		  ON CONFLICT (datasource_id) DO UPDATE SET embedder = EXCLUDED.embedder, snapshot_version = EXCLUDED.snapshot_version,
		    overrides_revision = EXCLUDED.overrides_revision, vocabulary_revision = EXCLUDED.vocabulary_revision, refreshed_at = now()
		  RETURNING refreshed_at`,
			sc.Tenant, sc.DatasourceID, embedder, source.SnapshotVersion, source.OverridesRevision, source.VocabularyRevision).
			Scan(&st.RefreshedAt)
		if err != nil {
			return fmt.Errorf("retrieval: publish: %w", err)
		}
		return nil
	})
	if err != nil {
		return IndexState{}, err
	}
	return st, nil
}

// State implements Store.
func (s *PGStore) State(ctx context.Context, sc Scope) (IndexState, bool, error) {
	var st IndexState
	err := s.pool.QueryRow(ctx, `SELECT embedder, snapshot_version, overrides_revision, vocabulary_revision, refreshed_at
	  FROM qb_meta.search_indexes WHERE tenant_id = $1 AND datasource_id = $2`, sc.Tenant, sc.DatasourceID).
		Scan(&st.Embedder, &st.Source.SnapshotVersion, &st.Source.OverridesRevision, &st.Source.VocabularyRevision, &st.RefreshedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return IndexState{}, false, nil
	}
	if err != nil {
		return IndexState{}, false, fmt.Errorf("retrieval: state: %w", err)
	}
	return st, true, nil
}

// vectorLiteral renders v in pgvector's text format.
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 10)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}
