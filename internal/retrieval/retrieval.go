// Package retrieval selects the part of a datasource's schema and
// vocabulary that is relevant to a question, so large schemas fit a prompt.
//
// Metadata is embedded ahead of time (Indexer) and searched per question
// (Retriever). Three rankings are merged with reciprocal rank fusion:
// exact phrase matches of names, synonyms, values and aliases; BM25 over
// the same metadata; and cosine similarity of embeddings in pgvector.
//
// Permissions and freshness come from the same mechanism. Every request
// renders the chunks of its own current effective schema and only searches
// among those: a stored vector is addressed by the hash of the text it was
// computed from. Metadata that is hidden, deleted, renamed or edited after
// the last refresh therefore cannot match, whatever the index contains,
// and new metadata is found lexically until the next refresh.
//
// Expand then adds the tables that connect what was found (package graph).
//
// Retrieval is a relevance aid, not a security boundary: generated IR is
// still validated against the full effective schema.
package retrieval

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

const (
	candidates     = 40 // per ranking
	rrfK           = 60 // reciprocal rank fusion constant (Cormack et al., 2009)
	chunksPerScore = 3  // best chunks that count towards a resource's score
	maxVocabulary  = 12

	// DefaultQueryTimeout bounds embedding the question and vector search.
	DefaultQueryTimeout = 3 * time.Second
)

// Search methods, for provenance.
const (
	MethodLexical = "lexical" // exact and BM25 only
	MethodHybrid  = "hybrid"  // plus embeddings
)

// Warning codes.
const (
	// WarnDegraded: the embedding provider or index failed; the result is
	// lexical only.
	WarnDegraded = "retrieval_degraded"
	// WarnStale: some current metadata has no embedding yet; it was only
	// searched lexically. Refresh the search index.
	WarnStale = "search_index_stale"
)

// Request is one retrieval. Schema must be the caller's authorized
// effective schema; Entries must be resolved against it.
type Request struct {
	Scope        Scope
	Schema       *schema.Effective
	Entries      []vocab.Entry
	TenantColumn *string
	Question     string
	// Restricted: Schema is a part of what the index was built from. The
	// lists of a table's columns then differ from the indexed ones, which
	// does not mean that the index is stale; they are searched by words only.
	Restricted bool
}

// Result ranks schema resources and vocabulary for a question.
type Result struct {
	Method     string
	Resources  []Resource // best first
	Vocabulary []VocabularyHit
	Warnings   []string // Warn* codes
	// Names: the question contains what looks like the name of a person or
	// thing that the schema does not know, such as "Ben Okafor".
	Names bool
}

// Resource is one ranked resource and its matching columns, best first.
type Resource struct {
	ID      string
	Score   float64
	Columns []string
	// Exact: the question contains the resource's name, a synonym, one of
	// its column names or one of its values.
	Exact bool
	// Joined: added by Expand to connect other resources, not found by
	// searching.
	Joined bool
}

// VocabularyHit is a stored value the question may refer to.
type VocabularyHit struct {
	vocab.Entry
	Match string // MatchValue, MatchAlias or MatchSimilar
}

// Retriever answers Requests. A nil Embedder or Store means lexical only.
type Retriever struct {
	Embedder     embed.Embedder
	Store        Store
	QueryTimeout time.Duration // DefaultQueryTimeout when 0
	Logger       *slog.Logger
}

// Retrieve ranks req's schema and vocabulary. Embedding failures never fail
// it: the result falls back to lexical ranking and says so in Warnings. The
// only error is the caller's own cancellation or deadline.
func (r *Retriever) Retrieve(ctx context.Context, req Request) (_ Result, err error) {
	ctx, span := telemetry.Start(ctx, telemetry.StageRetrieval)
	defer func() { span.End(err) }()
	chunks := buildChunks(req.Schema, req.Entries, req.TenantColumn)
	res := Result{Method: MethodLexical, Names: namesSomething(req.Question, chunks)}
	if len(chunks) == 0 {
		return res, ctx.Err()
	}
	exact := exactMatches(chunks, req.Question)
	scores := make([]float64, len(chunks))
	matches := make(map[int]string, len(exact))
	rank, words := 0, 0
	for _, m := range exact { // equally long phrases share a rank
		if m.words != words {
			rank, words = rank+1, m.words
		}
		scores[m.i] += rrf(rank)
		matches[m.i] = m.match
	}
	for i, c := range lexicalRank(chunks, tokens(req.Question), candidates) {
		scores[c] += rrf(i + 1)
	}
	if r.Embedder != nil && r.Store != nil {
		hits, complete, err := r.vectorSearch(ctx, req, chunks)
		switch {
		case ctx.Err() != nil:
			return Result{}, ctx.Err()
		case err != nil:
			res.Warnings = append(res.Warnings, WarnDegraded)
			r.log().WarnContext(ctx, "vector search failed; using lexical retrieval only",
				"datasource_id", req.Scope.DatasourceID, "embedder", r.Embedder.ID(), "error", telemetry.ErrText(err))
		default:
			if len(hits) > 0 {
				res.Method = MethodHybrid
			}
			if !complete {
				res.Warnings = append(res.Warnings, WarnStale)
			}
			ranks := make(map[string]int, len(hits))
			for i, h := range hits {
				ranks[h.SHA] = i + 1
			}
			for i := range chunks {
				if n := ranks[chunks[i].sha]; n > 0 {
					scores[i] += rrf(n)
				}
			}
		}
	}
	res.merge(chunks, scores, matches)
	return res, ctx.Err()
}

func rrf(rank int) float64 { return 1 / float64(rrfK+rank) }

func (r *Retriever) vectorSearch(ctx context.Context, req Request, chunks []chunk) (hits []Hit, complete bool, err error) {
	timeout := r.QueryTimeout
	if timeout <= 0 {
		timeout = DefaultQueryTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ectx, span := telemetry.Start(ctx, telemetry.StageEmbedding)
	vecs, err := r.Embedder.Embed(ectx, []string{req.Question})
	span.End(err)
	if err != nil {
		return nil, false, err
	}
	if len(vecs) != 1 {
		return nil, false, &llm.Error{Kind: llm.KindMisconfigured}
	}
	if req.Restricted {
		chunks = slices.DeleteFunc(slices.Clone(chunks), func(c chunk) bool { return c.columnList })
	}
	allowed := distinctSHAs(chunks)
	ctx, span = telemetry.Start(ctx, telemetry.StageVectorSearch)
	defer func() { span.End(err) }()
	span.Int("chunks", int64(len(allowed)))
	hits, found, err := r.Store.Search(ctx, req.Scope, r.Embedder.ID(), vecs[0], allowed, candidates)
	return hits, found == len(allowed), err
}

func (r *Retriever) log() *slog.Logger {
	if r.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Logger
}

// merge deduplicates scored chunks into resources, columns and vocabulary
// entries. Overlapping windows and several chunks of one object collapse
// into that object.
func (res *Result) merge(chunks []chunk, scores []float64, matches map[int]string) {
	order := make([]int, 0, len(chunks))
	for i, s := range scores {
		if s > 0 {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	index := map[string]int{}
	used := map[string]int{}
	for _, i := range order { // best chunk first
		c := &chunks[i]
		n, ok := index[c.resource]
		if !ok {
			n = len(res.Resources)
			index[c.resource] = n
			res.Resources = append(res.Resources, Resource{ID: c.resource})
		}
		rs := &res.Resources[n]
		if used[c.resource] < chunksPerScore { // cap: wide tables must not win by volume
			used[c.resource]++
			rs.Score += scores[i]
		}
		if matches[i] != "" {
			rs.Exact = true
		}
		if c.column != "" && !slices.Contains(rs.Columns, c.column) {
			rs.Columns = append(rs.Columns, c.column)
		}
		if c.kind == chunkValue {
			m := matches[i]
			if m == "" {
				m = MatchSimilar
			}
			res.Vocabulary = append(res.Vocabulary, VocabularyHit{Entry: *c.entry, Match: m})
		}
	}
	slices.SortStableFunc(res.Resources, func(a, b Resource) int { return cmp.Compare(b.Score, a.Score) })
	// Matched values come before merely similar ones.
	slices.SortStableFunc(res.Vocabulary, func(a, b VocabularyHit) int {
		return cmp.Compare(btoi(a.Match == MatchSimilar), btoi(b.Match == MatchSimilar))
	})
	res.Vocabulary = res.Vocabulary[:min(len(res.Vocabulary), maxVocabulary)]
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Subset returns the part of eff made of the best n resources of res:
// their columns, the relationships between them and the enums they use.
// Resources with more than maxColumns columns keep their keys and
// relationship columns, then matching columns, then the first others up to
// maxColumns. The result shares memory with eff and must not be modified.
func Subset(eff *schema.Effective, res Result, n, maxColumns int) *schema.Effective {
	chosen := map[string][]string{}
	for _, r := range res.Resources[:min(n, len(res.Resources))] {
		chosen[r.ID] = r.Columns
	}
	out := *eff
	out.Resources, out.Relationships, out.Enums = nil, nil, nil
	need := map[string]map[string]bool{}
	for _, rel := range eff.Relationships {
		_, from := chosen[rel.From.Resource]
		_, to := chosen[rel.To.Resource]
		if !from || !to {
			continue
		}
		out.Relationships = append(out.Relationships, rel)
		for _, ep := range []schema.Endpoint{rel.From, rel.To} {
			for _, c := range ep.Columns {
				if need[ep.Resource] == nil {
					need[ep.Resource] = map[string]bool{}
				}
				need[ep.Resource][c] = true
			}
		}
	}
	enums := map[string]bool{}
	for _, r := range eff.Resources {
		matched, ok := chosen[r.ID]
		if !ok {
			continue
		}
		if len(r.Columns) > maxColumns {
			keep := map[string]bool{}
			for c := range need[r.ID] {
				keep[c] = true
			}
			if r.PrimaryKey != nil {
				for _, c := range r.PrimaryKey.Columns {
					keep[c] = true
				}
			}
			for _, c := range matched {
				if len(keep) < maxColumns {
					keep[c] = true
				}
			}
			for _, c := range r.Columns {
				if len(keep) < maxColumns {
					keep[c.Name] = true
				}
			}
			r.Columns = slices.DeleteFunc(slices.Clone(r.Columns), func(c schema.EffectiveColumn) bool { return !keep[c.Name] })
		}
		for _, c := range r.Columns {
			enums[c.Enum] = true
		}
		out.Resources = append(out.Resources, r)
	}
	for _, e := range eff.Enums {
		if enums[e.ID] {
			out.Enums = append(out.Enums, e)
		}
	}
	return &out
}
