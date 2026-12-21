package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// CostResult is one step that every request repeats and a cache could save.
type CostResult struct {
	Run       int     `json:"run"`
	Step      string  `json:"step"`
	Resources int     `json:"resources,omitempty"`
	Columns   int     `json:"columns,omitempty"`
	Bytes     int     `json:"document_bytes,omitempty"`
	Latency   Latency `json:"latency"`
	Load      string  `json:"loadavg"`
}

// syntheticSchema has n tables of 12 columns, each referring to the one before.
func syntheticSchema(n int) schema.Snapshot {
	s := schema.Snapshot{Format: schema.FormatV1}
	for i := range n {
		name := fmt.Sprintf("table_%04d", i)
		r := schema.Resource{Schema: "app", Name: name, Kind: schema.KindTable, Description: "Synthetic table number " + fmt.Sprint(i) + " with a description of ordinary length.",
			PrimaryKey: &schema.Key{Name: name + "_pkey", Columns: []string{"id"}}}
		r.Columns = append(r.Columns, schema.Column{Name: "id", Type: "bigint", Category: schema.CategoryInteger},
			schema.Column{Name: "tenant_id", Type: "text", Category: schema.CategoryText},
			schema.Column{Name: "parent_id", Type: "bigint", Category: schema.CategoryInteger, Nullable: true})
		for c := range 9 {
			r.Columns = append(r.Columns, schema.Column{Name: fmt.Sprintf("attribute_%d", c), Type: "text", Category: schema.CategoryText, Nullable: true,
				Description: "Something about the row that people ask for."})
		}
		s.Resources = append(s.Resources, r)
		if i > 0 {
			s.Relationships = append(s.Relationships, schema.Relationship{Name: name + "_parent_fkey", Source: schema.SourceForeignKey,
				From: schema.Endpoint{Resource: "app." + name, Columns: []string{"parent_id"}},
				To:   schema.Endpoint{Resource: fmt.Sprintf("app.table_%04d", i-1), Columns: []string{"id"}}})
		}
	}
	return s
}

func shopSchema() (schema.Snapshot, error) {
	var s schema.Snapshot
	raw, err := os.ReadFile("test/integration/testdata/shop_schema.golden.json")
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	return s, err
}

func (b *bench) cost() (any, []string, error) {
	pool, err := pgxpool.New(b.ctx, b.meta)
	if err != nil {
		return nil, nil, err
	}
	defer pool.Close()
	registry, policies, sources := schema.NewPGRegistry(pool), policy.NewPGStore(pool), datasource.NewPGStore(pool)
	adapters, err := builtin.New(nil, nil)
	if err != nil {
		return nil, nil, err
	}
	planner := &query.Planner{Registry: registry, Policies: policies, Adapters: adapters}
	who := auth.Principal{ApplicationID: "bench", Tenant: benchTenant, Subject: "ann", Roles: []string{"analyst"}}
	by := schema.Actor{App: "bench", Subject: "bench"}

	shop, err := shopSchema()
	if err != nil {
		return nil, nil, err
	}
	docs := []schema.Snapshot{shop, syntheticSchema(200), syntheticSchema(1000), syntheticSchema(2000)}
	n := 100
	if b.quick {
		docs, n = docs[:2], 10
	}
	var out []CostResult
	add := func(r CostResult, d []time.Duration) {
		r.Latency, r.Load = summarize(d), loadavg()
		out = append(out, r)
		fmt.Printf("run %d %-34s %5d resources: p50 %7.2f p95 %7.2f p99 %7.2f ms\n", r.Run, r.Step, r.Resources, r.Latency.P50, r.Latency.P95, r.Latency.P99)
	}
	for _, doc := range docs {
		if err := schema.Normalize(&doc); err != nil {
			return nil, nil, err
		}
		raw, _ := json.Marshal(doc)
		id, err := datasource.NewID()
		if err != nil {
			return nil, nil, err
		}
		column := "tenant_id"
		ds, err := sources.Create(b.ctx, datasource.Datasource{ID: id, TenantID: benchTenant, Name: "bench-" + id[:12], Kind: "postgresql",
			Mode: datasource.ModeGenerationOnly, TenantColumn: &column, CreatedByApp: "bench", CreatedBySubject: "bench"})
		if err != nil {
			return nil, nil, err
		}
		if _, _, err := registry.PutSnapshot(b.ctx, benchTenant, id, schema.MethodUpload, doc, by); err != nil {
			return nil, nil, err
		}
		pol, err := policy.Decode([]byte(`{"format":"qb.policy/v1","rules":[{"id":"analysts","roles":["analyst"],"resources":{"` +
			doc.Resources[0].ID + `":{"columns":["*"]},"*":{"columns":["*"]}}}]}`))
		if err != nil {
			// No wildcard for resources: name them.
			rules := map[string]any{}
			for _, r := range doc.Resources {
				rules[r.ID] = map[string]any{"columns": []string{"*"}}
			}
			p, _ := json.Marshal(map[string]any{"format": "qb.policy/v1", "rules": []any{map[string]any{"id": "analysts", "roles": []string{"analyst"}, "resources": rules}}})
			if pol, err = policy.Decode(p); err != nil {
				return nil, nil, err
			}
		}
		if _, err := policies.Put(b.ctx, benchTenant, id, 0, pol, by); err != nil {
			return nil, nil, err
		}
		columns := 0
		for _, r := range doc.Resources {
			columns += len(r.Columns)
		}
		for run := 1; run <= b.runs; run++ {
			base := CostResult{Run: run, Resources: len(doc.Resources), Columns: columns, Bytes: len(raw)}
			for _, step := range []struct {
				name string
				f    func(int) error
			}{
				{"read policy", func(int) error { _, err := policies.Get(b.ctx, benchTenant, id); return err }},
				{"read snapshot", func(int) error { _, err := registry.GetSnapshot(b.ctx, benchTenant, id, 0); return err }},
				{"load schema and policy (all of it)", func(int) error { _, err := planner.Load(b.ctx, who, ds); return err }},
			} {
				d, err := timed(n, step.f)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: %w", step.name, err)
				}
				r := base
				r.Step = step.name
				add(r, d)
			}
		}
	}
	if err := b.embeddingCost(n*5, add); err != nil {
		return nil, nil, err
	}
	return out, []string{
		"one client, one call at a time, database on the same machine",
		"generate loads schema and policy twice: before the model and after it, to notice changes",
		"the embedding server is a stub on loopback that answers at once with 768 numbers: this is the gateway's own overhead. " +
			"What a real embedding model takes was not measured",
	}, nil
}

func (b *bench) embeddingCost(n int, add func(CostResult, []time.Duration)) error {
	vec := newCorpus(1).centers[0]
	answer, _ := json.Marshal(map[string]any{"data": []any{map[string]any{"index": 0, "embedding": vec}}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(answer) })}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Shutdown(context.Background()) }()
	remote := embed.NewOpenAI(embed.OpenAIConfig{BaseURL: "http://" + ln.Addr().String() + "/v1", Model: "stub", Dimensions: dims})
	shop, err := shopSchema()
	if err != nil {
		return err
	}
	large := syntheticSchema(200)
	if err := schema.Normalize(&large); err != nil {
		return err
	}
	for run := 1; run <= b.runs; run++ {
		for name, e := range map[string]embed.Embedder{"embed question (built-in)": embed.Local{}, "embed question (stub server)": remote} {
			d, err := timed(n, func(i int) error {
				_, err := e.Embed(b.ctx, []string{fmt.Sprintf("how many shipped orders did customer %d place last month", i)})
				return err
			})
			if err != nil {
				return err
			}
			add(CostResult{Run: run, Step: name}, d)
		}
		for _, doc := range []schema.Snapshot{shop, large} {
			eff := schema.Merge(doc, schema.Overrides{}, 1, 0)
			rt := retrieval.Retriever{}
			d, err := timed(n/5, func(i int) error {
				_, err := rt.Retrieve(b.ctx, retrieval.Request{Schema: &eff, Question: fmt.Sprintf("orders of customer %d", i)})
				return err
			})
			if err != nil {
				return err
			}
			add(CostResult{Run: run, Step: "retrieval by words", Resources: len(doc.Resources)}, d)
		}
	}
	return nil
}
