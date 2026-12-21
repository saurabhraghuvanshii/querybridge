package retrieval

import (
	"context"
	"errors"
	"slices"
	"time"
)

// Store errors.
var (
	// ErrNotFound: no such datasource for this tenant.
	ErrNotFound = errors.New("retrieval: datasource not found")
	// ErrSourceChanged: the schema, overrides, vocabulary or tenant column
	// changed while an index was being built from them.
	ErrSourceChanged = errors.New("retrieval: source changed during refresh")
)

// Scope is the tenant and datasource every store call is limited to.
type Scope struct{ Tenant, DatasourceID string }

// SourceRef identifies the metadata an index was built from.
type SourceRef struct {
	SnapshotVersion    int     `json:"snapshot_version"`
	OverridesRevision  int     `json:"overrides_revision"`
	VocabularyRevision int     `json:"vocabulary_revision"`
	TenantColumn       *string `json:"-"`
}

func (s SourceRef) equal(o SourceRef) bool {
	tc := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return s.SnapshotVersion == o.SnapshotVersion && s.OverridesRevision == o.OverridesRevision &&
		s.VocabularyRevision == o.VocabularyRevision && tc(s.TenantColumn) == tc(o.TenantColumn)
}

// IndexState records the last completed refresh.
type IndexState struct {
	Embedder    string
	Source      SourceRef
	RefreshedAt time.Time
}

// Hit is one vector search result.
type Hit struct {
	SHA        string
	Similarity float64 // cosine
}

// Store keeps embeddings, keyed by the hash of the embedded text. It never
// stores the text.
type Store interface {
	// Search ranks the stored vectors whose hash is in allowed by cosine
	// similarity. The restriction is applied before ranking: vectors of
	// anything not in allowed can neither be returned nor push allowed ones
	// out of the top k. found is how many of allowed have a vector.
	Search(ctx context.Context, sc Scope, embedder string, query []float32, allowed []string, k int) (hits []Hit, found int, err error)
	// Existing returns which of shas have a vector.
	Existing(ctx context.Context, sc Scope, embedder string, shas []string) ([]string, error)
	// Upsert stores vectors (vecs[i] for shas[i]).
	Upsert(ctx context.Context, sc Scope, embedder string, shas []string, vecs [][]float32) error
	// Publish atomically deletes every vector not in keep (or of another
	// embedder) and records the state. It fails with ErrSourceChanged, and
	// changes nothing, unless source is still the datasource's latest.
	Publish(ctx context.Context, sc Scope, embedder string, source SourceRef, keep []string) (IndexState, error)
	// State returns the last published state; ok is false when there is none.
	State(ctx context.Context, sc Scope) (st IndexState, ok bool, err error)
}

func without(all, remove []string) []string {
	m := make(map[string]bool, len(remove))
	for _, s := range remove {
		m[s] = true
	}
	return slices.DeleteFunc(slices.Clone(all), func(s string) bool { return m[s] })
}
