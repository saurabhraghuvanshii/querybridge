package searchapi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
)

// service is a stand-in for the HTTP service the adapter targets: it keeps
// synthetic rows in memory and evaluates the filter language. It only knows
// the documented request format, not the adapter's code or the IR.
//
// Its rules: a comparison with a missing field is false, "not" inverts, and
// "contains" ignores case. An unknown field or operator is a 400.
type service map[string][]map[string]any // collection to rows

// samples has two tenants, missing values and text that looks like code.
var samples = service{"lab.samples": {
	{"id": 1, "tenant_id": "alpha", "label": "Red shoes", "qty": 5, "price": "10.50", "flag": true, "day": "2026-03-01", "seen_at": "2026-03-14T10:30:00Z", "grade": "low"},
	{"id": 2, "tenant_id": "alpha", "label": "shoe rack", "qty": 1, "price": "9.75", "flag": false, "day": "2026-03-10", "seen_at": "2026-03-15T10:29:59Z", "grade": "mid"},
	{"id": 3, "tenant_id": "alpha", "label": `{"param":1}`, "qty": nil, "price": "100.00", "flag": nil, "day": nil, "seen_at": nil, "grade": nil},
	{"id": 4, "tenant_id": "alpha", "label": nil, "qty": 12, "price": nil, "flag": true, "day": "2025-12-31", "seen_at": "2026-01-01T00:00:00Z", "grade": "high"},
	{"id": 5, "tenant_id": "beta", "label": "Red shoes", "qty": 5, "price": "10.50", "flag": true, "day": "2026-03-01", "seen_at": "2026-03-14T10:30:00Z", "grade": "low"},
}}

type param struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}

func (s service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query  document `json:"query"`
		Params []param  `json:"params"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rows, err := s.search(body.Query, body.Params)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (s service) search(q document, params []param) ([]map[string]any, error) {
	all, ok := s[q.Collection]
	if !ok {
		return nil, fmt.Errorf("unknown collection %q", q.Collection)
	}
	rows := []map[string]any{}
	for _, row := range all {
		keep, err := matches(q.Filter, row, params)
		if err != nil {
			return nil, err
		}
		if keep {
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b map[string]any) int {
		for _, k := range q.Sort {
			x, y := a[k.Field], b[k.Field]
			if x == nil || y == nil {
				if x == nil && y == nil {
					continue
				}
				if (x == nil) == (k.Missing == "first") {
					return -1
				}
				return 1
			}
			c := compare(x, y, k.Field)
			if k.Order == "desc" {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return 0
	})
	rows = rows[min(q.Offset, len(rows)):]
	rows = rows[:min(q.Limit, len(rows))]
	out := []map[string]any{}
	for _, row := range rows {
		o := map[string]any{}
		for _, f := range q.Fields {
			v, ok := row[f.Name]
			if !ok {
				return nil, fmt.Errorf("unknown field %q", f.Name)
			}
			o[f.As] = v
		}
		out = append(out, o)
	}
	return out, nil
}

func matches(c *condition, row map[string]any, params []param) (bool, error) {
	if c == nil {
		return true, nil
	}
	if c.Not != nil {
		ok, err := matches(c.Not, row, params)
		return !ok, err
	}
	if c.All != nil || c.Any != nil {
		for _, arg := range append(slices.Clone(c.All), c.Any...) {
			ok, err := matches(arg, row, params)
			if err != nil {
				return false, err
			}
			if ok == (c.Any != nil) {
				return ok, nil
			}
		}
		return c.Any == nil, nil
	}
	v, ok := row[c.Field]
	if !ok {
		return false, fmt.Errorf("unknown field %q", c.Field)
	}
	switch c.Op {
	case "is_null":
		return v == nil, nil
	case "is_not_null":
		return v != nil, nil
	}
	refs := c.Values
	if c.Value != nil {
		refs = []paramRef{*c.Value}
	}
	var args []any
	for _, ref := range refs {
		if ref.Param < 1 || ref.Param > len(params) {
			return false, fmt.Errorf("no parameter %d", ref.Param)
		}
		args = append(args, params[ref.Param-1].Value)
	}
	if v == nil {
		return false, nil
	}
	in := slices.ContainsFunc(args, func(a any) bool { return compare(v, a, c.Field) == 0 })
	switch c.Op {
	case "eq", "in":
		return in, nil
	case "ne", "not_in":
		return !in, nil
	case "lt":
		return compare(v, args[0], c.Field) < 0, nil
	case "lte":
		return compare(v, args[0], c.Field) <= 0, nil
	case "gt":
		return compare(v, args[0], c.Field) > 0, nil
	case "gte":
		return compare(v, args[0], c.Field) >= 0, nil
	case "contains":
		return strings.Contains(strings.ToLower(v.(string)), strings.ToLower(args[0].(string))), nil
	}
	return false, fmt.Errorf("unknown operator %q", c.Op)
}

// compare orders two values of a field: exactly for numbers, as instants for
// times, and byte by byte for everything else.
func compare(a, b any, field string) int {
	x, y := fmt.Sprint(a), fmt.Sprint(b)
	switch field {
	case "id", "qty", "price":
		p, _ := new(big.Rat).SetString(x)
		q, _ := new(big.Rat).SetString(y)
		return p.Cmp(q)
	case "seen_at":
		p, _ := time.Parse(time.RFC3339Nano, x)
		q, _ := time.Parse(time.RFC3339Nano, y)
		return p.Compare(q)
	}
	return cmp.Compare(x, y)
}

// send does what a host does with a compiled query: it posts the text and the
// parameters side by side. It never edits the text.
func send(t *testing.T, url string, out *adapter.Output) []map[string]any {
	t.Helper()
	params := []param{}
	for _, p := range out.Params {
		params = append(params, param{Type: p.Type, Value: p.Value})
	}
	body, err := json.Marshal(map[string]any{"query": json.RawMessage(out.Text), "params": params})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url+"/search", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("service answered %s for %s", resp.Status, body)
	}
	var rows []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func newService(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(samples)
	t.Cleanup(srv.Close)
	return srv.URL
}
