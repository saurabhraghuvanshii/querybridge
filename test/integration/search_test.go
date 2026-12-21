//go:build integration

package integration

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// searchEnv is one datasource with the live shop schema in the metadata
// store, and the stores the gateway uses.
type searchEnv struct {
	t      *testing.T
	meta   *metastore.Store
	ds     datasource.Datasource
	scope  retrieval.Scope
	schema *schema.PGRegistry
	vocab  *vocab.PGStore
	index  *retrieval.PGStore
	dss    *datasource.PGStore
}

var actor = schema.Actor{App: "it_app", Subject: "it-user"}

func newSearchEnv(t *testing.T) *searchEnv {
	t.Helper()
	s := openMeta(t)
	if _, err := s.Migrate(ctx(t)); err != nil {
		t.Fatal(err)
	}
	e := &searchEnv{t: t, meta: s, schema: schema.NewPGRegistry(s.Pool()), vocab: vocab.NewPGStore(s.Pool()),
		index: retrieval.NewPGStore(s.Pool()), dss: datasource.NewPGStore(s.Pool())}
	d := newDS(t, "alpha_outfitters", uniqueName("search"))
	col := "tenant_id"
	d.TenantColumn = &col
	var err error
	if e.ds, err = e.dss.Create(ctx(t), d); err != nil {
		t.Fatal(err)
	}
	e.scope = retrieval.Scope{Tenant: "alpha_outfitters", DatasourceID: e.ds.ID}
	if _, _, err := e.schema.PutSnapshot(ctx(t), e.scope.Tenant, e.ds.ID, schema.MethodIntrospection,
		discover(t, mustEnv(t, envReadonlyDSN), "shop"), actor); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *searchEnv) load(c context.Context) (retrieval.Source, error) {
	ds, err := e.dss.Get(c, e.scope.Tenant, e.ds.ID)
	if err != nil {
		return retrieval.Source{}, err
	}
	snap, err := e.schema.GetSnapshot(c, e.scope.Tenant, e.ds.ID, 0)
	if err != nil {
		return retrieval.Source{}, err
	}
	ov, err := e.schema.GetOverrides(c, e.scope.Tenant, e.ds.ID)
	if err != nil {
		return retrieval.Source{}, err
	}
	voc, err := e.vocab.Get(c, e.scope.Tenant, e.ds.ID)
	if err != nil {
		return retrieval.Source{}, err
	}
	eff := schema.Merge(snap.Document, ov.Overrides, snap.Version, ov.Revision)
	entries, _ := vocab.Resolve(&eff, voc.Terms, ds.TenantColumn)
	return retrieval.Source{Schema: &eff, Entries: entries, Ref: retrieval.SourceRef{SnapshotVersion: snap.Version,
		OverridesRevision: ov.Revision, VocabularyRevision: voc.Revision, TenantColumn: ds.TenantColumn}}, nil
}

func (e *searchEnv) refresh() retrieval.RefreshResult {
	e.t.Helper()
	r, err := retrieval.NewIndexer(embed.Local{}, e.index, 0, nil).Refresh(ctx(e.t), e.scope, e.load)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *searchEnv) ask(q string) retrieval.Result {
	e.t.Helper()
	src, err := e.load(ctx(e.t))
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := (&retrieval.Retriever{Embedder: embed.Local{}, Store: e.index}).Retrieve(ctx(e.t), retrieval.Request{Scope: e.scope,
		Schema: src.Schema, Entries: src.Entries, TenantColumn: src.Ref.TenantColumn, Question: q})
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

func (e *searchEnv) stored() int {
	e.t.Helper()
	var n int
	if err := e.meta.Pool().QueryRow(ctx(e.t), `SELECT count(*) FROM qb_meta.search_embeddings WHERE datasource_id = $1`, e.ds.ID).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestVocabularyStore(t *testing.T) {
	e := newSearchEnv(t)
	terms, err := vocab.Normalize([]vocab.Term{{Resource: "shop.orders", Column: "status", Value: "cancelled", Aliases: []string{"called off", "Größe'); DROP TABLE x;--"}}})
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := e.vocab.Get(ctx(t), e.scope.Tenant, e.ds.ID); err != nil || rec.Revision != 0 || rec.Terms == nil {
		t.Fatalf("%+v %v", rec, err)
	}
	put, err := e.vocab.Put(ctx(t), e.scope.Tenant, e.ds.ID, 0, terms, actor)
	if err != nil || put.Revision != 1 || put.UpdatedAt == nil {
		t.Fatalf("%+v %v", put, err)
	}
	got, err := e.vocab.Get(ctx(t), e.scope.Tenant, e.ds.ID)
	if err != nil || got.Revision != 1 || got.Terms[0].ID != terms[0].ID || !slices.Equal(got.Terms[0].Aliases, terms[0].Aliases) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := e.vocab.Put(ctx(t), e.scope.Tenant, e.ds.ID, 0, nil, actor); !errors.Is(err, vocab.ErrRevisionConflict) {
		t.Fatalf("old revision: %v", err)
	}
	if _, err := e.vocab.Get(ctx(t), "beta_books", e.ds.ID); !errors.Is(err, vocab.ErrNotFound) {
		t.Fatalf("other tenant get: %v", err)
	}
	if _, err := e.vocab.Put(ctx(t), "beta_books", e.ds.ID, 1, terms, actor); !errors.Is(err, vocab.ErrNotFound) {
		t.Fatalf("other tenant put: %v", err)
	}
}

// TestSearchIndexRefreshAndStaleness runs the full cycle on pgvector:
// refresh, reuse, a schema change that deletes an enum value and hides a
// column, retrieval before and after the next refresh.
func TestSearchIndexRefreshAndStaleness(t *testing.T) {
	e := newSearchEnv(t)
	first := e.refresh()
	if first.Computed != first.Chunks || e.stored() != first.Chunks {
		t.Fatalf("%+v, %d stored", first, e.stored())
	}
	if again := e.refresh(); again.Computed != 0 {
		t.Fatalf("unchanged metadata embedded again: %+v", again)
	}
	res := e.ask("refunded orders")
	if res.Method != retrieval.MethodHybrid || len(res.Warnings) != 0 || res.Vocabulary[0].Value != "refunded" {
		t.Fatalf("%+v", res)
	}

	snap, err := e.schema.GetSnapshot(ctx(t), e.scope.Tenant, e.ds.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	doc := snap.Document
	for i := range doc.Enums {
		doc.Enums[i].Values = slices.DeleteFunc(doc.Enums[i].Values, func(v string) bool { return v == "refunded" })
	}
	if err := schema.Normalize(&doc); err != nil {
		t.Fatal(err)
	}
	if _, created, err := e.schema.PutSnapshot(ctx(t), e.scope.Tenant, e.ds.ID, schema.MethodUpload, doc, actor); err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	o := schema.Overrides{Resources: map[string]schema.ResourceOverride{"shop.customers": {Columns: map[string]schema.ColumnOverride{"email": {Hidden: true}}}}}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	if _, err := e.schema.PutOverrides(ctx(t), e.scope.Tenant, e.ds.ID, 0, o, actor); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"stale index", "refreshed index"} {
		for _, q := range []string{"refunded orders", "customer email"} {
			res := e.ask(q)
			for _, v := range res.Vocabulary {
				if v.Value == "refunded" {
					t.Fatalf("%s: deleted value returned for %q", when, q)
				}
			}
			for _, r := range res.Resources {
				if slices.Contains(r.Columns, "email") {
					t.Fatalf("%s: hidden column returned for %q", when, q)
				}
			}
		}
		if when == "stale index" {
			r := e.refresh()
			if r.Computed == 0 || e.stored() != r.Chunks || r.Source.SnapshotVersion != 2 || r.Source.OverridesRevision != 1 {
				t.Fatalf("%+v, %d stored", r, e.stored())
			}
		}
	}
}

// TestVectorSearchFiltersBeforeRanking stores a perfect match that the
// caller may not see and checks it neither appears nor takes a slot.
func TestVectorSearchFiltersBeforeRanking(t *testing.T) {
	e := newSearchEnv(t)
	sha := func(c string) string { return strings.Repeat(c, 64) }
	q := []float32{1, 0, 0}
	vecs := [][]float32{{1, 0, 0}, {0.9, 0.1, 0}, {0, 1, 0}}
	shas := []string{sha("a"), sha("b"), sha("c")}
	if err := e.index.Upsert(ctx(t), e.scope, "test:v:3", shas, vecs); err != nil {
		t.Fatal(err)
	}
	if err := e.index.Upsert(ctx(t), e.scope, "test:v:2", shas[:1], [][]float32{{1, 0}}); err != nil {
		t.Fatalf("another model's dimensions: %v", err)
	}
	hits, found, err := e.index.Search(ctx(t), e.scope, "test:v:3", q, []string{sha("b"), sha("c"), sha("d")}, 1)
	if err != nil || found != 2 || len(hits) != 1 || hits[0].SHA != sha("b") || math.Abs(hits[0].Similarity-0.9939) > 0.001 {
		t.Fatalf("%+v found %d: %v", hits, found, err)
	}
	for _, other := range []retrieval.Scope{{Tenant: "beta_books", DatasourceID: e.ds.ID}, {Tenant: e.scope.Tenant, DatasourceID: "ds_00000000000000000000000000000000"}} {
		if hits, found, err := e.index.Search(ctx(t), other, "test:v:3", q, shas, 5); err != nil || found != 0 || len(hits) != 0 {
			t.Fatalf("%v: %v %d %v", other, hits, found, err)
		}
	}
	// The composite foreign key stops a row from claiming another tenant.
	if err := e.index.Upsert(ctx(t), retrieval.Scope{Tenant: "beta_books", DatasourceID: e.ds.ID}, "test:v:3", shas[:1], vecs[:1]); err == nil {
		t.Fatal("stored a vector for another tenant's datasource")
	}
}

func TestPublishRejectsAnOutdatedSource(t *testing.T) {
	e := newSearchEnv(t)
	e.refresh()
	before := e.stored()
	src, err := e.load(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	publish := func() error {
		_, err := e.index.Publish(ctx(t), e.scope, embed.Local{}.ID(), src.Ref, []string{})
		return err
	}
	// Each kind of change alone must be noticed, and nothing deleted.
	if _, err := e.vocab.Put(ctx(t), e.scope.Tenant, e.ds.ID, 0, []vocab.Term{}, actor); err != nil {
		t.Fatal(err)
	}
	if err := publish(); !errors.Is(err, retrieval.ErrSourceChanged) || e.stored() != before {
		t.Fatalf("vocabulary change: %v, %d of %d stored", err, e.stored(), before)
	}
	if src, err = e.load(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dss.Update(ctx(t), e.scope.Tenant, e.ds.ID, datasource.Update{SetTenantColumn: true}); err != nil {
		t.Fatal(err)
	}
	if err := publish(); !errors.Is(err, retrieval.ErrSourceChanged) || e.stored() != before {
		t.Fatalf("tenant column change: %v", err)
	}
	if src, err = e.load(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if err := publish(); err != nil || e.stored() != 0 {
		t.Fatalf("current source: %v, %d stored", err, e.stored())
	}
	if _, err := e.index.Publish(ctx(t), retrieval.Scope{Tenant: "beta_books", DatasourceID: e.ds.ID}, "x", src.Ref, nil); !errors.Is(err, retrieval.ErrNotFound) {
		t.Fatalf("other tenant: %v", err)
	}
}
