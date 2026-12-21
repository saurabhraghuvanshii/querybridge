package pgexec

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func TestEncodeValues(t *testing.T) {
	for _, tc := range []struct {
		c     schema.Category
		array bool
		in    string
		want  string
	}{
		{schema.CategoryInteger, false, "9007199254740991", `9007199254740991`},
		{schema.CategoryInteger, false, "9007199254740992", `"9007199254740992"`},
		{schema.CategoryInteger, false, "-9007199254740991", `-9007199254740991`},
		{schema.CategoryInteger, false, "-9223372036854775808", `"-9223372036854775808"`},
		{schema.CategoryDecimal, false, "10.50", `"10.50"`},
		{schema.CategoryDecimal, false, "NaN", `"NaN"`},
		{schema.CategoryFloat, false, "1e+300", `1e+300`},
		{schema.CategoryFloat, false, "0.1", `0.1`},
		{schema.CategoryFloat, false, "-Infinity", `"-Infinity"`},
		{schema.CategoryBoolean, false, "t", `true`},
		{schema.CategoryBoolean, false, "f", `false`},
		{schema.CategoryTimestampTZ, false, "2026-03-15 10:30:00.123456+00", `"2026-03-15T10:30:00.123456Z"`},
		{schema.CategoryTimestamp, false, "2026-03-15 10:30:00", `"2026-03-15T10:30:00"`},
		{schema.CategoryTimestampTZ, false, "infinity", `"infinity"`},
		{schema.CategoryTimestampTZ, false, "0044-03-15 12:00:00+00 BC", `"0044-03-15 12:00:00+00 BC"`},
		{schema.CategoryDate, false, "2026-03-15", `"2026-03-15"`},
		{schema.CategoryText, false, "a \"b\"\n\\ü", `"a \"b\"\n\\ü"`},
		{schema.CategoryText, false, "", `""`},
		{schema.CategoryJSON, false, `{"n": 12345678901234567890}`, `"{\"n\": 12345678901234567890}"`},
		{schema.CategoryInteger, true, "{1,NULL,9007199254740993}", `[1,null,"9007199254740993"]`},
		{schema.CategoryInteger, true, "{}", `[]`},
		{schema.CategoryInteger, true, "[0:1]={{1,2},{3,4}}", `[[1,2],[3,4]]`},
		{schema.CategoryText, true, `{a,"b,c","NULL","","q\"\\","{x}"}`, `["a","b,c","NULL","","q\"\\","{x}"]`},
		{schema.CategoryEnum, true, `{paid,"on hold"}`, `["paid","on hold"]`},
		{schema.CategoryBoolean, true, "{t,f}", `[true,false]`},
		{schema.CategoryTimestampTZ, true, `{"2026-03-15 10:30:00+00"}`, `["2026-03-15T10:30:00Z"]`},
		{schema.CategoryOther, true, "{(1,1),(0,0);(2,2),(1,1)}", `"{(1,1),(0,0);(2,2),(1,1)}"`},
	} {
		row, err := encodeRow([]adapter.Column{{Type: ir.Type{Category: tc.c, Array: tc.array}}, {}}, [][]byte{[]byte(tc.in), nil})
		if err != nil || string(row) != "["+tc.want+",null]" || !json.Valid(row) {
			t.Errorf("%s %s: got %s %v, want %s", tc.c, tc.in, row, err, tc.want)
		}
	}
}

func TestEncodeRejects(t *testing.T) {
	text := adapter.Column{Type: ir.Type{Category: schema.CategoryText, Array: true}}
	for name, values := range map[string][][]byte{
		"other columns":   {[]byte("{}"), []byte("{}")},
		"not UTF-8":       {[]byte("{\xff}")},
		"unclosed array":  {[]byte("{a")},
		"unclosed string": {[]byte(`{"a`)},
		"no array":        {[]byte("a")},
		"cut escape":      {[]byte(`{"a\`)},
		"only a prefix":   {[]byte("[0:1]")},
	} {
		if row, err := encodeRow([]adapter.Column{text}, values); err == nil {
			t.Errorf("%s: %s", name, row)
		}
	}
	if _, err := encodeParams([]adapter.Param{{Position: 1, Value: []string{"x"}}}); err == nil {
		t.Error("unknown parameter type accepted")
	}
}

func FuzzArray(f *testing.F) {
	f.Add(`{a,"b,c",NULL,{x}}`)
	f.Add(`[1:2]={1,2}`)
	f.Fuzz(func(_ *testing.T, s string) { _, _ = appendArray(nil, schema.CategoryText, s) }) // must not panic
}

func TestClassifyHidesMessages(t *testing.T) {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	late, cancel2 := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel2()
	pg := func(code string) error {
		return &pgconn.PgError{Code: code, Message: `invalid value "private"`, Detail: "private"}
	}
	for _, tc := range []struct {
		ctx            context.Context
		err            error
		reason, detail string
	}{
		{context.Background(), pg("22P02"), adapter.ExecFailed, "SQLSTATE 22P02"},
		{context.Background(), pg("57014"), adapter.ExecTimeout, "SQLSTATE 57014"},
		{context.Background(), pg("55P03"), adapter.ExecTimeout, "SQLSTATE 55P03"},
		{context.Background(), pg("53300"), adapter.ExecBusy, "SQLSTATE 53300"},
		{context.Background(), errors.New("dial private-host"), adapter.ExecFailed, "no answer from the database"},
		{late, errors.New("private"), adapter.ExecTimeout, "total deadline"},
		{done, errors.New("private"), adapter.ExecCanceled, ""},
	} {
		var ee *adapter.ExecError
		if err := classify(tc.ctx, tc.err); !errors.As(err, &ee) || ee.Reason != tc.reason || ee.Detail != tc.detail || strings.Contains(err.Error(), "private") {
			t.Errorf("%v: %v", tc.err, err)
		}
	}
}

// TestPools needs no database: pools connect lazily.
func TestPools(t *testing.T) {
	secrets := map[string]string{}
	e := New(credentials.Resolver{LookupEnv: func(k string) (string, bool) { v, ok := secrets[k]; return v, ok }},
		Config{Timeout: time.Second, StatementTimeout: time.Second, LockTimeout: time.Second, MaxConcurrent: 3, MaxPerTenant: 2, MaxPools: 2, MaxRows: 1, MaxBytes: 1},
		slog.New(slog.DiscardHandler))
	key := func(tenant, name string) poolKey {
		return poolKey{tenant, "env:QB_DSN_" + strings.ToUpper(tenant) + "__" + name}
	}
	set := func(k poolKey, dsn string) { secrets[strings.TrimPrefix(k.ref, "env:")] = dsn }
	get := func(k poolKey) *pool {
		t.Helper()
		p, err := e.acquire(k)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	reason := func(k poolKey) string {
		t.Helper()
		_, err := e.acquire(k)
		var ee *adapter.ExecError
		if !errors.As(err, &ee) || strings.Contains(err.Error(), "s3cret") {
			t.Fatalf("%v", err)
		}
		return ee.Reason
	}
	const dsn = "postgres://u:s3cret@127.0.0.1:1/db"
	a, a2, b := key("alpha", "A"), key("alpha", "B"), key("beta", "A")
	set(a, dsn)
	set(a2, dsn+"?application_name=x")
	set(b, dsn)

	pa := get(a)
	if get(a) != pa || pa.Config().MaxConns != 2 {
		t.Error("the same credential must share a pool of MaxPerTenant connections")
	}
	e.release(pa)
	pb := get(b)
	if pb == pa {
		t.Error("two tenants share a pool")
	}
	if r := reason(a2); r != adapter.ExecBusy {
		t.Errorf("third pool while two are in use: %s", r)
	}
	if r := reason(poolKey{"beta", a.ref}); r != adapter.ExecCredential {
		t.Errorf("another tenant's credential: %s", r)
	}
	e.release(pb)
	p2 := get(a2) // evicts beta's, which is unused
	if e.pools[b] != nil || e.pools[a] != pa || !pb.retired {
		t.Error("evicted the wrong pool")
	}

	// Rotation: new queries use the new secret, the running one goes on.
	set(a, dsn+"2")
	rotated := get(a)
	if rotated == pa || !pa.retired || pa.active != 1 {
		t.Error("rotated credential still in use")
	}
	e.release(pa)
	delete(secrets, strings.TrimPrefix(a.ref, "env:"))
	if r := reason(a); r != adapter.ExecCredential || e.pools[a] != nil {
		t.Errorf("revoked credential: %s", r)
	}
	set(a, "postgres://u:s3cret@host:bad/db")
	if r := reason(a); r != adapter.ExecCredential {
		t.Errorf("malformed credential: %s", r)
	}
	e.release(p2)
	e.release(rotated)
	e.Close() // waits until every pool is closed
	if r := reason(a2); r != adapter.ExecCanceled {
		t.Errorf("after Close: %s", r)
	}
}

func TestConcurrencyLimits(t *testing.T) {
	e := New(credentials.Resolver{}, Config{MaxConcurrent: 3, MaxPerTenant: 2}, nil)
	for i, tc := range []struct {
		tenant string
		want   bool
	}{{"a", true}, {"a", true}, {"a", false}, {"b", true}, {"b", false}} {
		if got := e.enter(tc.tenant); got != tc.want {
			t.Errorf("%d: %s: %v", i, tc.tenant, got)
		}
	}
	e.leave("a")
	if !e.enter("b") {
		t.Error("a slot was not returned")
	}
}
