package retrieval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

const (
	// MaxChunks bounds one datasource's index.
	MaxChunks = 50_000

	// DefaultRefreshTimeout bounds one refresh.
	DefaultRefreshTimeout = 2 * time.Minute

	refreshRetries       = 2 // per batch, transient failures only
	refreshBackoff       = time.Second
	refreshMaxReloads    = 3
	maxConcurrentRefresh = 2
)

// Indexer errors.
var (
	ErrBusy     = errors.New("retrieval: too many refreshes in progress")
	ErrTooLarge = fmt.Errorf("retrieval: more than %d chunks to index", MaxChunks)
)

// Source is the metadata an index is built from.
type Source struct {
	Ref     SourceRef
	Schema  *schema.Effective
	Entries []vocab.Entry
}

// Index status values.
const (
	StatusMissing = "missing" // never refreshed, or for another embedding model
	StatusStale   = "stale"   // metadata changed since the last refresh
	StatusReady   = "ready"
)

// Status compares the index with current metadata.
type Status struct {
	Status   string `json:"status"`
	Embedder string `json:"embedder"`
	// Chunks is how many texts the current metadata produces; Embedded is
	// how many of them have an embedding.
	Chunks      int        `json:"chunks"`
	Embedded    int        `json:"embedded"`
	Source      *SourceRef `json:"source"` // of the last refresh
	RefreshedAt *time.Time `json:"refreshed_at"`
}

// RefreshResult is the outcome of a refresh.
type RefreshResult struct {
	Status
	// Computed is how many embeddings this refresh requested; the others
	// were unchanged and reused.
	Computed int `json:"computed"`
}

// Indexer builds and maintains embeddings. Refreshing is explicit, never a
// side effect of a question: it can be slow and, with an external
// provider, sends schema metadata out.
type Indexer struct {
	Embedder embed.Embedder
	Store    Store
	Timeout  time.Duration // DefaultRefreshTimeout when 0
	Logger   *slog.Logger
	// Sleep waits between retries; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error

	slots chan struct{}
}

// NewIndexer returns an Indexer.
func NewIndexer(e embed.Embedder, s Store, timeout time.Duration, logger *slog.Logger) *Indexer {
	if timeout <= 0 {
		timeout = DefaultRefreshTimeout
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Indexer{Embedder: e, Store: s, Timeout: timeout, Logger: logger, Sleep: sleep,
		slots: make(chan struct{}, maxConcurrentRefresh)}
}

// Status reports how current the index is for src.
func (x *Indexer) Status(ctx context.Context, sc Scope, src Source) (Status, error) {
	shas := distinctSHAs(buildChunks(src.Schema, src.Entries, src.Ref.TenantColumn))
	have, err := x.Store.Existing(ctx, sc, x.Embedder.ID(), shas)
	if err != nil {
		return Status{}, err
	}
	st, ok, err := x.Store.State(ctx, sc)
	if err != nil {
		return Status{}, err
	}
	out := Status{Status: StatusMissing, Embedder: x.Embedder.ID(), Chunks: len(shas), Embedded: len(have)}
	if !ok || st.Embedder != x.Embedder.ID() {
		return out, nil
	}
	out.Source, out.RefreshedAt, out.Status = &st.Source, &st.RefreshedAt, StatusReady
	if len(have) < len(shas) {
		out.Status = StatusStale
	}
	return out, nil
}

// Refresh embeds whatever current metadata has no embedding yet, then
// publishes: embeddings of metadata that no longer exists are deleted and
// the source versions are recorded, atomically. load returns the current
// source; if it changes during the refresh the work is repeated for the
// new one.
//
// Batches are stored as they complete, which is safe because a vector is
// only used for exactly the text it was computed from. A failed refresh
// leaves the previous index usable and the next one continues from there.
func (x *Indexer) Refresh(ctx context.Context, sc Scope, load func(context.Context) (Source, error)) (RefreshResult, error) {
	select {
	case x.slots <- struct{}{}:
		defer func() { <-x.slots }()
	default:
		return RefreshResult{}, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, x.Timeout)
	defer cancel()
	started, computed := time.Now(), 0
	for attempt := 1; ; attempt++ {
		src, err := load(ctx)
		if err != nil {
			return RefreshResult{}, err
		}
		chunks := buildChunks(src.Schema, src.Entries, src.Ref.TenantColumn)
		if len(chunks) > MaxChunks {
			return RefreshResult{}, ErrTooLarge
		}
		shas := distinctSHAs(chunks)
		n, err := x.embedMissing(ctx, sc, chunks, shas)
		computed += n
		if err != nil {
			return RefreshResult{}, err
		}
		st, err := x.Store.Publish(ctx, sc, x.Embedder.ID(), src.Ref, shas)
		if errors.Is(err, ErrSourceChanged) && attempt < refreshMaxReloads {
			continue
		}
		if err != nil {
			return RefreshResult{}, err
		}
		x.Logger.InfoContext(ctx, "search index refreshed", "datasource_id", sc.DatasourceID,
			"embedder", x.Embedder.ID(), "chunks", len(shas), "computed", computed,
			"duration_ms", time.Since(started).Milliseconds())
		return RefreshResult{Computed: computed, Status: Status{Status: StatusReady, Embedder: st.Embedder,
			Chunks: len(shas), Embedded: len(shas), Source: &st.Source, RefreshedAt: &st.RefreshedAt}}, nil
	}
}

func (x *Indexer) embedMissing(ctx context.Context, sc Scope, chunks []chunk, shas []string) (int, error) {
	have, err := x.Store.Existing(ctx, sc, x.Embedder.ID(), shas)
	if err != nil {
		return 0, err
	}
	missing := without(shas, have)
	text := make(map[string]string, len(chunks))
	for i := range chunks {
		text[chunks[i].sha] = chunks[i].text
	}
	size := max(x.Embedder.BatchSize(), 1)
	done := 0
	for done < len(missing) {
		batch := missing[done:min(done+size, len(missing))]
		texts := make([]string, len(batch))
		for i, sha := range batch {
			texts[i] = text[sha]
		}
		vecs, err := x.embed(ctx, texts)
		if err != nil {
			return done, err
		}
		if err := x.Store.Upsert(ctx, sc, x.Embedder.ID(), batch, vecs); err != nil {
			return done, err
		}
		done += len(batch)
	}
	return done, nil
}

// embed calls the embedder, retrying transient failures.
func (x *Indexer) embed(ctx context.Context, texts []string) ([][]float32, error) {
	for attempt := 0; ; attempt++ {
		ectx, span := telemetry.Start(ctx, telemetry.StageEmbedding)
		vecs, err := x.Embedder.Embed(ectx, texts)
		span.End(err)
		if err == nil {
			return vecs, nil
		}
		le := llm.AsError(err)
		if ctx.Err() != nil || !le.Retryable() || attempt >= refreshRetries {
			return nil, le
		}
		wait := refreshBackoff << attempt
		if le.RetryAfter > 0 {
			wait = le.RetryAfter
		}
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
			return nil, le
		}
		if err := x.Sleep(ctx, wait); err != nil {
			return nil, llm.AsError(err)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
