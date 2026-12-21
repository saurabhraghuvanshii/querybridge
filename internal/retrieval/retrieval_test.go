package retrieval_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// stub is an Embedder with scripted failures that counts what it embeds.
type stub struct {
	embed.Local
	id    string
	batch int
	fail  func(call int, texts []string) error
	calls int
	texts []string
}

func (s *stub) ID() string {
	if s.id != "" {
		return s.id
	}
	return s.Local.ID()
}

func (s *stub) BatchSize() int {
	if s.batch > 0 {
		return s.batch
	}
	return s.Local.BatchSize()
}

func (s *stub) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	s.calls++
	if s.fail != nil {
		if err := s.fail(s.calls, texts); err != nil {
			return nil, err
		}
	}
	s.texts = append(s.texts, texts...)
	return s.Local.Embed(ctx, texts)
}

// shop is a small source that tests edit and re-merge.
type shop struct {
	snap      schema.Snapshot
	overrides schema.Overrides
	terms     []vocab.Term
	tenantCol *string
	ref       retrieval.SourceRef
}

func newShop() *shop {
	text := func(n string) schema.Column {
		return schema.Column{Name: n, Type: "text", Category: schema.CategoryText}
	}
	id := schema.Column{Name: "id", Type: "bigint", Category: schema.CategoryInteger}
	table := func(name, desc string, cols ...schema.Column) schema.Resource {
		return schema.Resource{Schema: "shop", Name: name, Kind: schema.KindTable, Description: desc,
			Columns: append([]schema.Column{id}, cols...), PrimaryKey: &schema.Key{Name: name + "_pkey", Columns: []string{"id"}}}
	}
	return &shop{
		snap: schema.Snapshot{Format: schema.FormatV1,
			Enums: []schema.Enum{{Schema: "shop", Name: "status", Values: []string{"paid", "cancelled", "refunded"}}},
			Resources: []schema.Resource{
				table("customers", "People who buy.", text("tenant_id"), text("country"), text("credit_rating")),
				table("orders", "Purchases.", text("tenant_id"), schema.Column{Name: "customer_id", Type: "bigint", Category: schema.CategoryInteger},
					schema.Column{Name: "status", Type: "shop.status", Category: schema.CategoryEnum, Enum: "shop.status"}),
				table("suppliers", "Vendors.", text("lead_time")),
			},
			Relationships: []schema.Relationship{{Name: "orders_customer_fkey", Source: schema.SourceForeignKey,
				From: schema.Endpoint{Resource: "shop.orders", Columns: []string{"customer_id"}},
				To:   schema.Endpoint{Resource: "shop.customers", Columns: []string{"id"}}}}},
		terms: []vocab.Term{
			{Resource: "shop.orders", Column: "status", Value: "cancelled", Aliases: []string{"called off"}},
			{Resource: "shop.customers", Column: "country", Value: "US", Aliases: []string{"America"}},
		},
		ref: retrieval.SourceRef{SnapshotVersion: 1},
	}
}

func (s *shop) source(t *testing.T) retrieval.Source {
	t.Helper()
	snap := s.snap
	snap.Resources = slices.Clone(snap.Resources)
	if err := schema.Normalize(&snap); err != nil {
		t.Fatalf("%v", err.(*schema.ValidationError).Problems)
	}
	if err := schema.ValidateOverrides(&s.overrides); err != nil {
		t.Fatal(err)
	}
	terms, err := vocab.Normalize(s.terms)
	if err != nil {
		t.Fatal(err)
	}
	eff := schema.Merge(snap, s.overrides, s.ref.SnapshotVersion, s.ref.OverridesRevision)
	entries, _ := vocab.Resolve(&eff, terms, s.tenantCol)
	s.ref.TenantColumn = s.tenantCol
	return retrieval.Source{Ref: s.ref, Schema: &eff, Entries: entries}
}

func (s *shop) hide(resource, column string) {
	if s.overrides.Resources == nil {
		s.overrides.Resources = map[string]schema.ResourceOverride{}
	}
	ro := s.overrides.Resources[resource]
	if column == "" {
		ro.Hidden = true
	} else {
		ro.Columns = map[string]schema.ColumnOverride{column: {Hidden: true}}
	}
	s.overrides.Resources[resource] = ro
	s.ref.OverridesRevision++
}

func ask(t *testing.T, r *retrieval.Retriever, src retrieval.Source, q string) retrieval.Result {
	t.Helper()
	res, err := r.Retrieve(context.Background(), retrieval.Request{Scope: testScope, Schema: src.Schema, Entries: src.Entries,
		TenantColumn: src.Ref.TenantColumn, Question: q})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func refresh(t *testing.T, e embed.Embedder, st retrieval.Store, s *shop) retrieval.RefreshResult {
	t.Helper()
	res, err := retrieval.NewIndexer(e, st, 0, nil).Refresh(context.Background(), testScope,
		func(context.Context) (retrieval.Source, error) { return s.source(t), nil })
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func vocabulary(res retrieval.Result) string {
	var out []string
	for _, v := range res.Vocabulary {
		out = append(out, v.Column+"="+v.Value+"/"+v.Match)
	}
	return strings.Join(out, " ")
}

func mentions(res retrieval.Result, s string) bool {
	return strings.Contains(fmt.Sprintf("%+v", res), s)
}

func TestAliasesResolveToCanonicalValues(t *testing.T) {
	src := newShop().source(t)
	r := &retrieval.Retriever{}
	for q, want := range map[string]string{
		"purchases that were called off":  "status=cancelled/alias",
		"Called-Off purchases":            "status=cancelled/alias",
		"cancelled orders":                "status=cancelled/value",
		"shoppers in america":             "country=US/alias",
		"customers in US":                 "country=US/value",
		"show us the customers":           "", // the pronoun is not the country code
		"the call was switched off today": "", // the words of an alias, but not the phrase
	} {
		res := ask(t, r, src, q)
		got := vocabulary(res)
		if want == "" && (strings.Contains(got, "/alias") || strings.Contains(got, "/value")) || !strings.HasPrefix(got, want) {
			t.Errorf("%q: got %q, want %q", q, got, want)
		}
		if want != "" && res.Vocabulary[0].ID != vocab.ID(res.Vocabulary[0].Resource, res.Vocabulary[0].Column, res.Vocabulary[0].Value) {
			t.Errorf("%q: not a canonical ID: %+v", q, res.Vocabulary[0])
		}
	}
}

func TestAmbiguousAliasReturnsEveryCandidate(t *testing.T) {
	s := newShop()
	s.terms = append(s.terms, vocab.Term{Resource: "shop.orders", Column: "status", Value: "refunded", Aliases: []string{"called off"}})
	got := vocabulary(ask(t, &retrieval.Retriever{}, s.source(t), "called off orders"))
	if !strings.Contains(got, "status=cancelled/alias") || !strings.Contains(got, "status=refunded/alias") {
		t.Fatal(got)
	}
}

func TestResultsAreMergedAndDeduplicated(t *testing.T) {
	st := retrieval.NewMemoryStore()
	s := newShop()
	s.snap.Resources[1].Description = strings.Repeat("Purchases and orders placed by customers in the shop. ", 30) // several windows
	refresh(t, embed.Local{}, st, s)
	r := &retrieval.Retriever{Embedder: embed.Local{}, Store: st}
	src := s.source(t)
	res := ask(t, r, src, "cancelled orders by status")
	if res.Method != retrieval.MethodHybrid || len(res.Warnings) != 0 {
		t.Fatalf("%+v", res)
	}
	seen := map[string]bool{}
	for i, rs := range res.Resources {
		if seen[rs.ID] {
			t.Fatalf("%s appears twice", rs.ID)
		}
		seen[rs.ID] = true
		if cols := slices.Clone(rs.Columns); len(slices.Compact(slices.Sorted(slices.Values(cols)))) != len(rs.Columns) {
			t.Fatalf("duplicate columns: %v", rs.Columns)
		}
		if i > 0 && rs.Score > res.Resources[i-1].Score {
			t.Fatal("not sorted by score")
		}
	}
	ids := map[string]bool{}
	for _, v := range res.Vocabulary {
		if ids[v.ID] {
			t.Fatalf("vocabulary ID %s twice", v.ID)
		}
		ids[v.ID] = true
	}
	if res.Resources[0].ID != "shop.orders" || !reflect.DeepEqual(res, ask(t, r, src, "cancelled orders by status")) {
		t.Fatalf("wrong or unstable ranking: %+v", res.Resources)
	}
}

// TestStaleIndexCannotReturnWhatIsGone is the core freshness and permission
// property: the index is never refreshed after the change, and still holds
// vectors of the removed metadata.
func TestStaleIndexCannotReturnWhatIsGone(t *testing.T) {
	cases := []struct {
		name, question, secret string
		change                 func(*shop)
	}{
		{"hidden column", "credit rating", "credit_rating", func(s *shop) { s.hide("shop.customers", "credit_rating") }},
		{"hidden resource", "suppliers lead time", "suppliers", func(s *shop) { s.hide("shop.suppliers", "") }},
		{"deleted enum label", "refunded orders", "refunded", func(s *shop) {
			s.snap.Enums = []schema.Enum{{Schema: "shop", Name: "status", Values: []string{"paid", "cancelled"}}}
		}},
		{"deleted term", "america", "America", func(s *shop) { s.terms = s.terms[:1] }},
		{"dropped table", "suppliers lead time", "suppliers", func(s *shop) { s.snap.Resources = s.snap.Resources[:2] }},
		{"new tenant column", "tenant id", "tenant_id", func(s *shop) { c := "tenant_id"; s.tenantCol = &c }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, st := newShop(), retrieval.NewMemoryStore()
			refresh(t, embed.Local{}, st, s)
			r := &retrieval.Retriever{Embedder: embed.Local{}, Store: st}
			if !mentions(ask(t, r, s.source(t), tc.question), tc.secret) {
				t.Fatalf("%q should be found before the change", tc.secret)
			}
			tc.change(s)
			if res := ask(t, r, s.source(t), tc.question); mentions(res, tc.secret) {
				t.Fatalf("%q still found: %+v", tc.secret, res)
			}
		})
	}
}

// TestRestrictedSchemaIsNotStale: a caller who sees part of the schema has
// other column lists than the index, but nothing needs a refresh.
func TestRestrictedSchemaIsNotStale(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	refresh(t, embed.Local{}, st, s)
	r := &retrieval.Retriever{Embedder: embed.Local{}, Store: st}
	retrieve := func(restricted bool) retrieval.Result {
		src := s.source(t)
		res, err := r.Retrieve(t.Context(), retrieval.Request{Scope: testScope, Schema: src.Schema, Entries: src.Entries,
			TenantColumn: src.Ref.TenantColumn, Question: "credit rating of customers", Restricted: restricted})
		if err != nil || res.Method != retrieval.MethodHybrid {
			t.Fatalf("%+v, %v", res, err)
		}
		return res
	}
	s.hide("shop.customers", "credit_rating")
	if res := retrieve(true); len(res.Warnings) != 0 || mentions(res, "credit_rating") {
		t.Errorf("restricted: %+v", res)
	}
	if res := retrieve(false); !slices.Equal(res.Warnings, []string{retrieval.WarnStale}) {
		t.Errorf("a changed schema must still be reported: %+v", res.Warnings)
	}
	s.snap.Resources[0].Description = "Rewritten since."
	if res := retrieve(true); !slices.Equal(res.Warnings, []string{retrieval.WarnStale}) {
		t.Errorf("restricted and changed: %+v", res.Warnings)
	}
}

func TestNewMetadataIsFoundBeforeTheNextRefresh(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	refresh(t, embed.Local{}, st, s)
	s.terms = append(s.terms, vocab.Term{Resource: "shop.customers", Column: "country", Value: "FR", Aliases: []string{"France"}})
	r := &retrieval.Retriever{Embedder: embed.Local{}, Store: st}
	res := ask(t, r, s.source(t), "customers in France")
	if !strings.HasPrefix(vocabulary(res), "country=FR/alias") || !slices.Contains(res.Warnings, retrieval.WarnStale) {
		t.Fatalf("%+v", res)
	}
	refresh(t, embed.Local{}, st, s)
	if res := ask(t, r, s.source(t), "customers in France"); len(res.Warnings) != 0 {
		t.Fatalf("warnings after refresh: %v", res.Warnings)
	}
}

func TestIndexesAreIsolatedByTenantAndDatasource(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	refresh(t, embed.Local{}, st, s)
	src := s.source(t)
	for _, sc := range []retrieval.Scope{{Tenant: "beta", DatasourceID: "ds_1"}, {Tenant: "alpha", DatasourceID: "ds_2"}} {
		res, err := (&retrieval.Retriever{Embedder: embed.Local{}, Store: st}).Retrieve(context.Background(),
			retrieval.Request{Scope: sc, Schema: src.Schema, Entries: src.Entries, Question: "orders"})
		if err != nil || res.Method != retrieval.MethodLexical || !slices.Contains(res.Warnings, retrieval.WarnStale) {
			t.Fatalf("%v: used another scope's vectors: %+v %v", sc, res, err)
		}
	}
}

type brokenStore struct{ retrieval.Store }

func (brokenStore) Search(context.Context, retrieval.Scope, string, []float32, []string, int) ([]retrieval.Hit, int, error) {
	return nil, 0, errors.New("connection reset")
}

type hungEmbedder struct{ embed.Local }

func (hungEmbedder) Embed(ctx context.Context, _ []string) ([][]float32, error) {
	<-ctx.Done()
	return nil, llm.AsError(ctx.Err())
}

type emptyEmbedder struct{ embed.Local }

func (emptyEmbedder) Embed(context.Context, []string) ([][]float32, error) { return nil, nil }

func TestEmbeddingFailuresFallBackToLexical(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	refresh(t, embed.Local{}, st, s)
	src := s.source(t)
	outage := &stub{fail: func(int, []string) error { return &llm.Error{Kind: llm.KindUnavailable} }}
	want := ask(t, &retrieval.Retriever{}, src, "called off orders")
	for name, r := range map[string]*retrieval.Retriever{
		"outage":       {Embedder: outage, Store: st},
		"hung":         {Embedder: hungEmbedder{}, Store: st, QueryTimeout: 10 * time.Millisecond},
		"no vector":    {Embedder: emptyEmbedder{}, Store: st},
		"broken index": {Embedder: embed.Local{}, Store: brokenStore{st}},
	} {
		got := ask(t, r, src, "called off orders")
		if !slices.Equal(got.Warnings, []string{retrieval.WarnDegraded}) {
			t.Errorf("%s: warnings %v", name, got.Warnings)
		}
		got.Warnings = nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: result differs from lexical retrieval", name)
		}
	}
	if outage.calls != 1 {
		t.Errorf("a question must not wait for retries: %d calls", outage.calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&retrieval.Retriever{Embedder: embed.Local{}, Store: st}).Retrieve(ctx, retrieval.Request{Scope: testScope,
		Schema: src.Schema, Question: "orders"}); !errors.Is(err, context.Canceled) {
		t.Errorf("caller cancellation: %v", err)
	}
}

func TestNoMatch(t *testing.T) {
	res := ask(t, &retrieval.Retriever{}, newShop().source(t), "zzz qqq?")
	if len(res.Resources) != 0 || len(res.Vocabulary) != 0 {
		t.Fatalf("%+v", res)
	}
	empty := retrieval.Source{Schema: &schema.Effective{}}
	if res := ask(t, &retrieval.Retriever{}, empty, "orders"); len(res.Resources) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestRefreshIsIncremental(t *testing.T) {
	s, st, e := newShop(), retrieval.NewMemoryStore(), &stub{}
	first := refresh(t, e, st, s)
	if first.Computed != first.Chunks || first.Status.Status != retrieval.StatusReady {
		t.Fatalf("%+v", first)
	}
	if again := refresh(t, e, st, s); again.Computed != 0 {
		t.Fatalf("unchanged metadata was embedded again: %+v", again)
	}
	s.terms[1].Aliases = append(s.terms[1].Aliases, "States")
	s.ref.VocabularyRevision++
	x := retrieval.NewIndexer(e, st, 0, nil)
	if got, err := x.Status(context.Background(), testScope, s.source(t)); err != nil || got.Status != retrieval.StatusStale || got.Embedded != got.Chunks-1 {
		t.Fatalf("%+v %v", got, err)
	}
	e.texts = nil
	if third := refresh(t, e, st, s); third.Computed != 1 || len(e.texts) != 1 || !strings.Contains(e.texts[0], "States") {
		t.Fatalf("%+v %q", third, e.texts)
	}
}

func TestModelChangeInvalidatesTheIndex(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	refresh(t, embed.Local{}, st, s)
	next := &stub{id: "other:model:256"}
	x := retrieval.NewIndexer(next, st, 0, nil)
	if got, _ := x.Status(context.Background(), testScope, s.source(t)); got.Status != retrieval.StatusMissing || got.Embedded != 0 {
		t.Fatalf("%+v", got)
	}
	if res := ask(t, &retrieval.Retriever{Embedder: next, Store: st}, s.source(t), "orders"); res.Method != retrieval.MethodLexical {
		t.Fatal("vectors of another model were used")
	}
	if got := refresh(t, next, st, s); got.Computed != got.Chunks {
		t.Fatalf("%+v", got)
	}
	if got, _ := retrieval.NewIndexer(embed.Local{}, st, 0, nil).Status(context.Background(), testScope, s.source(t)); got.Embedded != 0 {
		t.Fatalf("old model's vectors were kept: %+v", got)
	}
}

func TestRefreshRetriesAndResumes(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	load := func(context.Context) (retrieval.Source, error) { return s.source(t), nil }
	flaky := &stub{batch: 4, fail: func(n int, _ []string) error {
		if n == 2 {
			return &llm.Error{Kind: llm.KindRateLimited, RetryAfter: 7 * time.Second}
		}
		return nil
	}}
	x := retrieval.NewIndexer(flaky, st, 0, nil)
	var waits []time.Duration
	x.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	if _, err := x.Refresh(context.Background(), testScope, load); err != nil || !slices.Equal(waits, []time.Duration{7 * time.Second}) {
		t.Fatalf("%v waits %v", err, waits)
	}

	// A permanent failure half way: not retried, nothing published, and the
	// finished batch is not embedded again next time.
	st2 := retrieval.NewMemoryStore()
	down := &stub{batch: 4, fail: func(n int, _ []string) error {
		if n >= 2 {
			return &llm.Error{Kind: llm.KindMisconfigured}
		}
		return nil
	}}
	_, err := retrieval.NewIndexer(down, st2, 0, nil).Refresh(context.Background(), testScope, load)
	if llm.AsError(err).Kind != llm.KindMisconfigured || down.calls != 2 {
		t.Fatalf("%v after %d calls", err, down.calls)
	}
	if _, ok, _ := st2.State(context.Background(), testScope); ok {
		t.Fatal("a failed refresh was published")
	}
	if got := refresh(t, &stub{}, st2, s); got.Computed != got.Chunks-4 {
		t.Fatalf("%+v", got)
	}
}

func TestRefreshFollowsAConcurrentChange(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	st.Latest = func(context.Context, retrieval.Scope) (retrieval.SourceRef, error) { return s.ref, nil }
	changed := false
	e := &stub{fail: func(int, []string) error {
		if !changed { // someone hides a column while embeddings are computed
			changed = true
			s.hide("shop.customers", "credit_rating")
		}
		return nil
	}}
	loads := 0
	x := retrieval.NewIndexer(e, st, 0, nil)
	res, err := x.Refresh(context.Background(), testScope, func(context.Context) (retrieval.Source, error) { loads++; return s.source(t), nil })
	if err != nil || loads != 2 || res.Source.OverridesRevision != 1 || res.Chunks != res.Embedded {
		t.Fatalf("loads %d %+v %v", loads, res, err)
	}
	// Changes that never stop end in an error, not a loop.
	loads = 0
	_, err = x.Refresh(context.Background(), testScope, func(context.Context) (retrieval.Source, error) {
		loads++
		src := s.source(t)
		s.ref.VocabularyRevision++
		return src, nil
	})
	if !errors.Is(err, retrieval.ErrSourceChanged) || loads != 3 {
		t.Fatalf("%v after %d loads", err, loads)
	}
}

func TestRefreshIsBounded(t *testing.T) {
	s, st := newShop(), retrieval.NewMemoryStore()
	src := s.source(t)
	load := func(context.Context) (retrieval.Source, error) { return src, nil }
	x := retrieval.NewIndexer(hungEmbedder{}, st, 20*time.Millisecond, nil)
	if _, err := x.Refresh(context.Background(), testScope, load); llm.AsError(err).Kind != llm.KindTimeout {
		t.Fatalf("timeout: %v", err)
	}
	x = retrieval.NewIndexer(hungEmbedder{}, st, time.Minute, nil)
	ctx, cancel := context.WithCancel(context.Background())
	started, done := make(chan struct{}, 2), make(chan struct{}, 2)
	for range 2 {
		go func() {
			_, _ = x.Refresh(ctx, testScope, func(context.Context) (retrieval.Source, error) { started <- struct{}{}; return src, nil })
			done <- struct{}{}
		}()
	}
	<-started
	<-started
	if _, err := x.Refresh(ctx, testScope, load); !errors.Is(err, retrieval.ErrBusy) {
		t.Fatalf("third refresh: %v", err)
	}
	cancel()
	<-done
	<-done
	entries := make([]vocab.Entry, retrieval.MaxChunks+1)
	big := retrieval.Source{Schema: &schema.Effective{}, Entries: entries}
	if _, err := x.Refresh(context.Background(), testScope, func(context.Context) (retrieval.Source, error) { return big, nil }); !errors.Is(err, retrieval.ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
}

func TestSubset(t *testing.T) {
	src := newShop().source(t)
	res := retrieval.Result{Resources: []retrieval.Resource{{ID: "shop.orders"}, {ID: "shop.customers"}, {ID: "shop.suppliers"}}}
	two := retrieval.Subset(src.Schema, res, 2, 40)
	if len(two.Resources) != 2 || len(two.Relationships) != 1 || len(two.Enums) != 1 {
		t.Fatalf("%+v", two)
	}
	if one := retrieval.Subset(src.Schema, res, 1, 40); len(one.Resources) != 1 || len(one.Relationships) != 0 {
		t.Fatal("a relationship to a resource that is not shown was kept")
	}
	if len(src.Schema.Resources) != 3 || len(src.Schema.Relationships) != 1 {
		t.Fatal("the source schema was modified")
	}
	last := retrieval.Subset(src.Schema, retrieval.Result{Resources: []retrieval.Resource{{ID: "shop.suppliers"}}}, 5, 40)
	if len(last.Enums) != 0 {
		t.Fatal("enum of a resource that is not shown was kept")
	}

	wide := &schema.Effective{Resources: []schema.EffectiveResource{{Resource: schema.Resource{ID: "a.w", PrimaryKey: &schema.Key{Columns: []string{"c99"}}}}}}
	for i := range 100 {
		wide.Resources[0].Columns = append(wide.Resources[0].Columns, schema.EffectiveColumn{Column: schema.Column{Name: fmt.Sprintf("c%d", i)}})
	}
	w := retrieval.Subset(wide, retrieval.Result{Resources: []retrieval.Resource{{ID: "a.w", Columns: []string{"c50", "c60"}}}}, 1, 5)
	var names []string
	for _, c := range w.Resources[0].Columns {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"c0", "c1", "c50", "c60", "c99"}) || len(wide.Resources[0].Columns) != 100 {
		t.Fatalf("wide table columns %v", names)
	}
}
