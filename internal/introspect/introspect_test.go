package introspect

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func TestValidateOptions(t *testing.T) {
	o := Options{Schemas: []string{"shop", "billing", "shop"}}
	if err := ValidateOptions(&o); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.Schemas, []string{"billing", "shop"}) || o.StatementTimeout != 10*time.Second {
		t.Fatalf("normalized: %+v", o)
	}
	for _, bad := range [][]string{nil, {}, {"pg_catalog"}, {"information_schema"}, {"pg_toast"}, {"pg_temp_1"}, {"a.b"}, {""},
		slicesRepeat("s", schema.MaxSchemas+1)} {
		o := Options{Schemas: bad}
		if err := ValidateOptions(&o); !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("%v: %v", bad, err)
		}
	}
}

func slicesRepeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s + strings.Repeat("x", i%5) + string(rune('a'+i%26))
	}
	return out
}

func TestClassify(t *testing.T) {
	cases := map[string]schema.Category{
		"int2": schema.CategoryInteger, "int8": schema.CategoryInteger, "numeric": schema.CategoryDecimal,
		"float8": schema.CategoryFloat, "varchar": schema.CategoryText, "bpchar": schema.CategoryText,
		"bool": schema.CategoryBoolean, "date": schema.CategoryDate, "timestamp": schema.CategoryTimestamp,
		"timestamptz": schema.CategoryTimestampTZ, "timetz": schema.CategoryTime, "interval": schema.CategoryInterval,
		"uuid": schema.CategoryUUID, "jsonb": schema.CategoryJSON, "bytea": schema.CategoryBinary,
		"inet": schema.CategoryOther, "money": schema.CategoryOther,
	}
	for name, want := range cases {
		if got := classify(name, "b", false, 1); got.category != want || got.enumOID != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := classify("order_status", "e", true, 42); got.category != schema.CategoryEnum || got.enumOID != 42 || !got.array {
		t.Fatalf("enum array: %+v", got)
	}
}

func TestDiscoverNeverEchoesDSN(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Port 1 on loopback refuses connections; the error must not contain
	// the DSN's user, password or host.
	_, err := Discover(ctx, "postgres://leaky_user:hunter2@127.0.0.1:1/db?connect_timeout=2", Options{Schemas: []string{"shop"}})
	if err == nil {
		t.Fatal("expected connection error")
	}
	for _, s := range []string{"hunter2", "leaky_user", "127.0.0.1"} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("error leaks %q: %v", s, err)
		}
	}
	if _, err := Discover(ctx, "not a dsn ::: hunter2", Options{Schemas: []string{"shop"}}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("parse error: %v", err)
	}
}

func TestGatewayDiscovererBoundsConcurrencyAndResolves(t *testing.T) {
	g := NewGatewayDiscoverer(credentials.Resolver{LookupEnv: func(string) (string, bool) { return "", false }}, 1, time.Second)
	if _, err := g.Discover(context.Background(), "alpha_outfitters", "env:QB_DSN_ALPHA_OUTFITTERS__SHOP", []string{"shop"}); !errors.Is(err, credentials.ErrUnavailable) {
		t.Fatalf("unresolvable ref: %v", err)
	}
	if _, err := g.Discover(context.Background(), "alpha_outfitters", "env:QB_DSN_BETA_BOOKS__SHOP", []string{"shop"}); !errors.Is(err, credentials.ErrInvalidRef) {
		t.Fatalf("foreign ref: %v", err)
	}
	g.sem <- struct{}{} // occupy the only slot
	if _, err := g.Discover(context.Background(), "alpha_outfitters", "env:QB_DSN_ALPHA_OUTFITTERS__SHOP", []string{"shop"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("busy: %v", err)
	}
}
