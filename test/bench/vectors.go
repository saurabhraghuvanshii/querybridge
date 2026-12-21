package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
)

const (
	dims        = 768 // a common size of open embedding models
	benchTenant = "alpha_outfitters"
	embedderID  = "openai:synthetic:768"
	topK        = 40 // what retrieval asks for
)

// VectorResult is one way to search one datasource, in one run.
type VectorResult struct {
	Run    int    `json:"run"`
	Method string `json:"method"`
	// Chunks of the datasource that is searched, all of them allowed.
	Chunks int `json:"chunks"`
	// Total is the number of vectors in the table.
	Total    int                `json:"total_vectors"`
	RecallAt map[string]float64 `json:"recall"`
	// Short counts queries that returned fewer than 40 rows.
	Short   int     `json:"queries_with_too_few_results"`
	Plan    string  `json:"plan"`
	Latency Latency `json:"latency"`
	Load    string  `json:"loadavg"`
}

// IndexResult is what an approximate index costs.
type IndexResult struct {
	Index        string  `json:"index"`
	BuildSeconds float64 `json:"build_seconds"`
	Bytes        int64   `json:"bytes"`
}

type vectorResults struct {
	Dimensions int            `json:"dimensions"`
	TableBytes int64          `json:"table_bytes"`
	Indexes    []IndexResult  `json:"indexes"`
	Searches   []VectorResult `json:"searches"`
}

type corpus struct {
	centers [][]float32
	rng     *rand.Rand
}

// newCorpus makes vectors that lie in groups, as embeddings do: chunks about
// the same table are similar. Uniform random vectors would be a much harder
// and less realistic case for an approximate index.
func newCorpus(groups int) *corpus {
	c := &corpus{rng: rand.New(rand.NewPCG(16, 1))}
	for range groups {
		c.centers = append(c.centers, c.noise(nil, 1))
	}
	return c
}

func (c *corpus) noise(center []float32, scale float64) []float32 {
	v := make([]float32, dims)
	var norm float64
	for i := range v {
		x := c.rng.NormFloat64() * scale
		if center != nil {
			x += float64(center[i]) * math.Sqrt(dims)
		}
		v[i] = float32(x)
		norm += x * x
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / math.Sqrt(norm))
	}
	return v
}

func (c *corpus) near(group int) []float32 { return c.noise(c.centers[group%len(c.centers)], 1) }

func literal(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', 6, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// dsID makes a valid datasource ID out of a short name.
func dsID(name string) string {
	s := sha256.Sum256([]byte(name))
	return "ds_" + hex.EncodeToString(s[:16])
}

// groupOf puts about 20 chunks in a group: a table with its columns. The
// datasources overlap, as those of tenants with the same application do.
func groupOf(ds string, i int) int { return i/20 + int(ds[3]) }

func shaOf(ds string, i int) string {
	s := sha256.Sum256([]byte(ds + "/" + strconv.Itoa(i)))
	return hex.EncodeToString(s[:])
}

func (b *bench) vectors() (any, []string, error) {
	// One large table with many datasources, as the metadata store has, and
	// datasources of different sizes in it. 50,000 is the indexer's limit.
	sizes := map[string]int{"ds_a": 500, "ds_b": 2_000, "ds_c": 10_000, "ds_d": 50_000, "ds_e": 10_000, "ds_f": 10_000, "ds_g": 10_000, "ds_h": 7_500}
	measured, queries := []string{"ds_a", "ds_b", "ds_c", "ds_d"}, 200
	if b.quick {
		sizes = map[string]int{"ds_a": 200, "ds_b": 1_000, "ds_c": 1_000}
		measured, queries = []string{"ds_a", "ds_b"}, 20
	}
	total := 0
	for _, n := range sizes {
		total += n
	}
	res := vectorResults{Dimensions: dims}
	c := newCorpus(2_000)
	if err := b.loadVectors(c, sizes); err != nil {
		return nil, nil, err
	}
	if err := b.admin.QueryRow(b.ctx, `SELECT pg_table_size('qb_meta.search_embeddings')`).Scan(&res.TableBytes); err != nil {
		return nil, nil, err
	}
	fmt.Printf("loaded %d vectors of %d dimensions\n", total, dims)

	meta, err := pgxpool.New(b.ctx, b.meta)
	if err != nil {
		return nil, nil, err
	}
	defer meta.Close()
	store := retrieval.NewPGStore(meta)

	// Questions about something the datasource has. The exact answers are the
	// reference.
	questions := map[string][][]float32{}
	allowed := map[string][]string{}
	truth := map[string][][]string{}
	for _, ds := range measured {
		for i := range sizes[ds] {
			allowed[ds] = append(allowed[ds], shaOf(ds, i))
		}
		for range queries {
			questions[ds] = append(questions[ds], c.near(groupOf(ds, c.rng.IntN(sizes[ds]))))
		}
		for _, q := range questions[ds] {
			hits, _, err := store.Search(b.ctx, retrieval.Scope{Tenant: benchTenant, DatasourceID: dsID(ds)}, embedderID, q, allowed[ds], topK)
			if err != nil {
				return nil, nil, err
			}
			ids := make([]string, len(hits))
			for i, h := range hits {
				ids[i] = h.SHA
			}
			truth[ds] = append(truth[ds], ids)
		}
	}

	run := func(method, ds string, n int, search func(q []float32) ([]string, error), plan string) error {
		var got [][]string
		d, err := timed(queries, func(i int) error {
			ids, err := search(questions[ds][i])
			got = append(got, ids)
			return err
		})
		if err != nil {
			return fmt.Errorf("%s on %s: %w", method, ds, err)
		}
		r := VectorResult{Run: n, Method: method, Chunks: sizes[ds], Total: total, Latency: summarize(d), Plan: plan, Load: loadavg(),
			RecallAt: map[string]float64{"10": recall(got, truth[ds], 10), "40": recall(got, truth[ds], 40)}}
		for _, g := range got {
			if len(g) < topK {
				r.Short++
			}
		}
		res.Searches = append(res.Searches, r)
		fmt.Printf("run %d %-34s %6d chunks: p50 %8.2f p95 %8.2f p99 %8.2f ms, recall@10 %.3f @40 %.3f, short %d, %s\n",
			n, method, r.Chunks, r.Latency.P50, r.Latency.P95, r.Latency.P99, r.RecallAt["10"], r.RecallAt["40"], r.Short, plan)
		return nil
	}

	admin, err := b.admin.Acquire(b.ctx)
	if err != nil {
		return nil, nil, err
	}
	defer admin.Release()
	type config struct{ method, index, settings string }
	for n := 1; n <= b.runs; n++ {
		for _, ds := range measured {
			scope := retrieval.Scope{Tenant: benchTenant, DatasourceID: dsID(ds)}
			err := run("exact (what the gateway does)", ds, n, func(q []float32) ([]string, error) {
				hits, _, err := store.Search(b.ctx, scope, embedderID, q, allowed[ds], topK)
				ids := make([]string, len(hits))
				for i, h := range hits {
					ids[i] = h.SHA
				}
				return ids, err
			}, "exact scan of the allowed chunks")
			if err != nil {
				return nil, nil, err
			}
			// Before phase 16, and without the list of allowed chunks.
			for _, v := range []struct{ method, sql string }{
				{"exact as of phase 07", perRowQuery},
				{"exact without the allowed list", noListQuery},
			} {
				if v.sql == perRowQuery && (sizes[ds] > 10_000 || sizes[ds] == 10_000 && n > 1) {
					continue // half a second and more per question
				}
				if err := run(v.method, ds, n, func(q []float32) ([]string, error) {
					args := []any{benchTenant, dsID(ds), embedderID, literal(q)}
					if v.sql == perRowQuery {
						args = append(args, allowed[ds])
					}
					rows, err := admin.Query(b.ctx, v.sql, args...)
					if err != nil {
						return nil, err
					}
					return pgx.CollectRows(rows, pgx.RowTo[string])
				}, "exact scan"); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	// Approximate indexes need a column with a fixed size, so they are
	// measured on a copy of the table. Each is the only one while it is used.
	if _, err := b.admin.Exec(b.ctx, `DROP SCHEMA IF EXISTS qb_bench CASCADE; CREATE SCHEMA qb_bench;
	  CREATE TABLE qb_bench.vectors (datasource_id text NOT NULL, content_sha256 text NOT NULL, embedding public.vector(768) NOT NULL);
	  INSERT INTO qb_bench.vectors SELECT datasource_id, content_sha256, embedding FROM qb_meta.search_embeddings WHERE embedder = '`+embedderID+`';
	  ALTER TABLE qb_bench.vectors ADD PRIMARY KEY (datasource_id, content_sha256); ANALYZE qb_bench.vectors`); err != nil {
		return nil, nil, err
	}
	lists := max(total/1000, 10)
	indexes := []struct {
		name, ddl string
		only      string // datasource, for a partial index
		configs   []config
	}{
		{"hnsw m=16 ef_construction=64", `USING hnsw (embedding public.vector_cosine_ops) WITH (m = 16, ef_construction = 64)`, "", []config{
			{"hnsw ef=100", "hnsw", `SET hnsw.ef_search = 100; SET hnsw.iterative_scan = off`},
			{"hnsw ef=100 iterative", "hnsw", `SET hnsw.ef_search = 100; SET hnsw.iterative_scan = strict_order`}}},
		{fmt.Sprintf("ivfflat lists=%d", lists), fmt.Sprintf(`USING ivfflat (embedding public.vector_cosine_ops) WITH (lists = %d)`, lists), "", []config{
			{"ivfflat probes=10", "ivfflat", `SET ivfflat.probes = 10; SET ivfflat.iterative_scan = off`},
			{"ivfflat probes=10 iterative", "ivfflat", `SET ivfflat.probes = 10; SET ivfflat.iterative_scan = relaxed_order`}}},
		{"hnsw for the largest datasource only", `USING hnsw (embedding public.vector_cosine_ops) WITH (m = 16, ef_construction = 64) WHERE datasource_id = '` + dsID(measured[len(measured)-1]) + `'`,
			measured[len(measured)-1], []config{{"hnsw of its own ef=100", "hnsw", `SET hnsw.ef_search = 100; SET hnsw.iterative_scan = off`}}},
	}
	for _, ix := range indexes {
		start := time.Now()
		if _, err := b.admin.Exec(b.ctx, `SET maintenance_work_mem = '1GB'; SET max_parallel_maintenance_workers = 0;
		  CREATE INDEX ann ON qb_bench.vectors `+ix.ddl); err != nil {
			return nil, nil, err
		}
		r := IndexResult{Index: ix.name, BuildSeconds: math.Round(time.Since(start).Seconds()*10) / 10}
		if err := b.admin.QueryRow(b.ctx, `SELECT pg_relation_size('qb_bench.ann')`).Scan(&r.Bytes); err != nil {
			return nil, nil, err
		}
		res.Indexes = append(res.Indexes, r)
		fmt.Printf("built %s in %.1f s, %d MiB\n", r.Index, r.BuildSeconds, r.Bytes>>20)
		for n := 1; n <= b.runs; n++ {
			for _, cfg := range ix.configs {
				for _, ds := range measured {
					if ix.only != "" && ds != ix.only {
						continue
					}
					if err := b.ann(cfg.settings, dsID(ds), questions[ds][0], allowed[ds], func(search func([]float32) ([]string, error), plan string) error {
						return run(cfg.method, ds, n, search, plan)
					}); err != nil {
						return nil, nil, err
					}
				}
			}
		}
		if _, err := b.admin.Exec(b.ctx, `DROP INDEX qb_bench.ann`); err != nil {
			return nil, nil, err
		}
	}
	if _, err := b.admin.Exec(b.ctx, `DROP SCHEMA qb_bench CASCADE; DELETE FROM qb_meta.datasources WHERE created_by_app = 'bench'`); err != nil {
		return nil, nil, err
	}
	return res, []string{
		"vectors are synthetic: 2000 random directions, 20 chunks near each, and every question is near one that its datasource has. Recall on real embeddings can differ",
		"one client, one query at a time; latency is measured at the client and includes sending the parameters",
		"every method gets the same list of allowed chunks, which the gateway needs for permissions and freshness",
		"approximate methods were forced to use their index (sorting switched off); plan names the scan that was used",
		"indexes were built by one process: the container has too little shared memory for parallel builds",
		"recall compares with the exact result for the same question",
	}, nil
}

func (b *bench) loadVectors(c *corpus, sizes map[string]int) error {
	if _, err := b.admin.Exec(b.ctx, `DELETE FROM qb_meta.datasources WHERE created_by_app = 'bench'`); err != nil {
		return err
	}
	conn, err := b.admin.Acquire(b.ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	names := make([]string, 0, len(sizes))
	for ds := range sizes {
		names = append(names, ds)
	}
	slices.Sort(names)
	for _, ds := range names {
		if _, err := conn.Exec(b.ctx, `INSERT INTO qb_meta.datasources (id, tenant_id, name, kind, mode, description, created_by_app, created_by_subject)
		  VALUES ($1, $2, $3, 'postgresql', 'generation_only', '', 'bench', 'bench')`, dsID(ds), benchTenant, "bench-"+strings.ReplaceAll(ds, "_", "-")); err != nil {
			return err
		}
		r, w := io.Pipe()
		go func() {
			for i := range sizes[ds] {
				if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", benchTenant, dsID(ds), embedderID, shaOf(ds, i), literal(c.near(groupOf(ds, i)))); err != nil {
					return
				}
			}
			_ = w.Close()
		}()
		if _, err := conn.Conn().PgConn().CopyFrom(b.ctx, r, `COPY qb_meta.search_embeddings (tenant_id, datasource_id, embedder, content_sha256, embedding) FROM STDIN`); err != nil {
			return err
		}
	}
	_, err = conn.Exec(b.ctx, `VACUUM ANALYZE qb_meta.search_embeddings`)
	return err
}

const (
	eligible = `WITH eligible AS MATERIALIZED (SELECT content_sha256, embedding FROM qb_meta.search_embeddings
  WHERE tenant_id = $1 AND datasource_id = $2 AND embedder = $3`
	// perRowQuery parses the question's vector again for every row.
	perRowQuery = eligible + ` AND content_sha256 = ANY($5::text[])) SELECT content_sha256 FROM eligible
  ORDER BY 1 - (embedding OPERATOR(public.<=>) $4::text::public.vector) DESC, content_sha256 LIMIT 40`
	noListQuery = eligible + `) SELECT content_sha256 FROM eligible
  ORDER BY 1 - (embedding OPERATOR(public.<=>) (SELECT $4::text::public.vector)) DESC, content_sha256 LIMIT 40`
)

const annQuery = `SELECT content_sha256 FROM qb_bench.vectors
  WHERE datasource_id = $1 AND content_sha256 = ANY($2::text[]) ORDER BY embedding OPERATOR(public.<=>) (SELECT $3::text::public.vector) LIMIT 40`

func (b *bench) ann(settings, ds string, sample []float32, allowed []string, run func(func([]float32) ([]string, error), string) error) error {
	conn, err := b.admin.Acquire(b.ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = conn.Exec(b.ctx, `RESET ALL`)
		conn.Release()
	}()
	if _, err := conn.Exec(b.ctx, settings+`; SET enable_sort = off; SET enable_seqscan = off; SET enable_bitmapscan = off; SET jit = off`); err != nil {
		return err
	}
	rows, err := conn.Query(b.ctx, `EXPLAIN `+annQuery, ds, allowed, literal(sample))
	if err != nil {
		return err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	plan := "no index"
	for _, l := range lines {
		if strings.Contains(l, "Scan using") {
			plan, _, _ = strings.Cut(strings.TrimSpace(strings.TrimLeft(l, " ->")), "  (")
		}
	}
	return run(func(q []float32) ([]string, error) {
		return queryIDs(b.ctx, conn, ds, allowed, literal(q))
	}, plan)
}

func queryIDs(ctx context.Context, conn *pgxpool.Conn, ds string, allowed []string, q string) ([]string, error) {
	rows, err := conn.Query(ctx, annQuery, ds, allowed, q)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// recall is the share of the exact top k that was found, over all queries.
func recall(got, truth [][]string, k int) float64 {
	found, want := 0, 0
	for i, t := range truth {
		t = t[:min(k, len(t))]
		want += len(t)
		for _, id := range got[i][:min(k, len(got[i]))] {
			if slices.Contains(t, id) {
				found++
			}
		}
	}
	return math.Round(float64(found)/float64(want)*1000) / 1000
}
