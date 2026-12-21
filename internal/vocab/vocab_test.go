package vocab

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func effective(t *testing.T, statuses []string, o schema.Overrides) *schema.Effective {
	t.Helper()
	s := schema.Snapshot{Format: schema.FormatV1,
		Enums: []schema.Enum{{Schema: "shop", Name: "status", Values: statuses}},
		Resources: []schema.Resource{{Schema: "shop", Name: "orders", Kind: schema.KindTable, Columns: []schema.Column{
			{Name: "id", Type: "bigint", Category: schema.CategoryInteger},
			{Name: "tenant_id", Type: "text", Category: schema.CategoryText},
			{Name: "status", Type: "shop.status", Category: schema.CategoryEnum, Enum: "shop.status"},
			{Name: "country", Type: "text", Category: schema.CategoryText},
		}}}}
	if err := schema.Normalize(&s); err != nil {
		t.Fatal(err)
	}
	if err := schema.ValidateOverrides(&o); err != nil {
		t.Fatal(err)
	}
	e := schema.Merge(s, o, 1, 0)
	return &e
}

func normalized(t *testing.T, terms ...Term) []Term {
	t.Helper()
	out, err := Normalize(terms)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func values(es []Entry) string {
	var out []string
	for _, e := range es {
		out = append(out, e.Column+"="+e.Value)
	}
	return strings.Join(out, " ")
}

func TestNormalize(t *testing.T) {
	got := normalized(t,
		Term{Resource: "shop.orders", Column: "status", Value: "paid"},
		Term{Resource: "shop.orders", Column: "country", Value: "DE", Aliases: []string{" Germany ", "Deutschland", "Germany"}})
	if got[0].Value != "DE" || !reflect.DeepEqual(got[0].Aliases, []string{"Deutschland", "Germany"}) || got[1].Aliases == nil {
		t.Fatalf("%+v", got)
	}
	if got[0].ID != ID("shop.orders", "country", "DE") || !strings.HasPrefix(got[0].ID, "voc_") || len(got[0].ID) != 28 {
		t.Fatalf("id %q", got[0].ID)
	}
	if again := normalized(t, got...); !reflect.DeepEqual(got, again) {
		t.Fatal("normalizing twice changes the terms (a GET result must be accepted by PUT)")
	}
	if ID("a.b", "c", "d") == ID("a.b", "cd", "") {
		t.Fatal("IDs must separate their parts")
	}
}

func TestNormalizeRejects(t *testing.T) {
	ok := Term{Resource: "shop.orders", Column: "status", Value: "paid"}
	mod := func(f func(*Term)) []Term { x := ok; f(&x); return []Term{x} }
	for name, terms := range map[string][]Term{
		"resource":      mod(func(x *Term) { x.Resource = "orders" }),
		"column":        mod(func(x *Term) { x.Column = "a.b" }),
		"empty value":   mod(func(x *Term) { x.Value = "" }),
		"control":       mod(func(x *Term) { x.Value = "a\nb" }),
		"long value":    mod(func(x *Term) { x.Value = strings.Repeat("x", MaxValue+1) }),
		"symbol alias":  mod(func(x *Term) { x.Aliases = []string{"--"} }),
		"many aliases":  mod(func(x *Term) { x.Aliases = make([]string, MaxAliases+1) }),
		"foreign id":    mod(func(x *Term) { x.ID = "voc_000000000000000000000000" }),
		"duplicate":     {ok, ok},
		"too many":      make([]Term, MaxTerms+1),
		"long descript": mod(func(x *Term) { x.Description = strings.Repeat("x", MaxDescription+1) }),
	} {
		var ve *schema.ValidationError
		if _, err := Normalize(terms); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestResolveMergesEnumLabelsAndTerms(t *testing.T) {
	terms := normalized(t,
		Term{Resource: "shop.orders", Column: "status", Value: "cancelled", Aliases: []string{"called off"}},
		Term{Resource: "shop.orders", Column: "country", Value: "DE", Aliases: []string{"Germany"}})
	es, issues := Resolve(effective(t, []string{"paid", "cancelled"}, schema.Overrides{}), terms, nil)
	if len(issues) != 0 || values(es) != "status=paid country=DE status=cancelled" {
		t.Fatalf("%s %v", values(es), issues)
	}
	for _, e := range es { // the label and its registered term are one entry with one ID
		if e.ID != ID(e.Resource, e.Column, e.Value) {
			t.Fatalf("%+v", e)
		}
	}
}

func TestResolveDropsDeletedHiddenAndUnsupported(t *testing.T) {
	terms := normalized(t,
		Term{Resource: "shop.orders", Column: "country", Value: "DE", Aliases: []string{"Germany"}},
		Term{Resource: "shop.orders", Column: "gone", Value: "x"},
		Term{Resource: "shop.orders", Column: "id", Value: "7"},
		Term{Resource: "shop.orders", Column: "status", Value: "refunded"}, // label no longer exists
		Term{Resource: "shop.orders", Column: "tenant_id", Value: "beta_books"})
	hide := schema.Overrides{Resources: map[string]schema.ResourceOverride{"shop.orders": {Columns: map[string]schema.ColumnOverride{"country": {Hidden: true}}}}}
	tenant := "tenant_id"
	es, issues := Resolve(effective(t, []string{"paid"}, hide), terms, &tenant)
	if values(es) != "status=paid" {
		t.Fatalf("entries %s", values(es))
	}
	if len(issues) != 5 {
		t.Fatalf("issues %v", issues)
	}
	// Hidden (0), missing (1) and tenant (4) columns read the same.
	if issues[0].Reason != issues[1].Reason || issues[0].Reason != issues[4].Reason {
		t.Fatalf("issues reveal hidden columns: %v", issues)
	}
}

func TestMemoryStore(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore(func(_ context.Context, tenant, id string) bool { return tenant == "alpha" && id == "ds" })
	if _, err := s.Get(ctx, "beta", "ds"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "beta", "ds", 0, nil, schema.Actor{}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if r, err := s.Get(ctx, "alpha", "ds"); err != nil || r.Revision != 0 || r.Terms == nil {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := s.Put(ctx, "alpha", "ds", 0, []Term{{Value: "x"}}, schema.Actor{App: "a"}); err != nil || r.Revision != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.Put(ctx, "alpha", "ds", 0, nil, schema.Actor{}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal(err)
	}
}
