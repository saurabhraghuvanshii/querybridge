package efl

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

func TestParse(t *testing.T) {
	got, err := Parse("FIND shop.`Order Lines`\n SHOW id, `a``b` AS total\tWHERE tenant_id=:1 AND (status IN (:2,:3) OR NOT total>:4 AND note IS NOT EMPTY)" +
		" ORDER BY `LIMIT` DESC EMPTY FIRST, id LIMIT 50 OFFSET 10")
	if err != nil {
		t.Fatal(err)
	}
	want := &Statement{Schema: "shop", Resource: "Order Lines", Limit: 50, Offset: 10,
		Show: []Output{{"id", "id"}, {"a`b", "total"}},
		Where: &Logic{Args: []Cond{&Test{"tenant_id", Eq, []int{1}},
			&Logic{Or: true, Args: []Cond{&Test{"status", In, []int{2, 3}},
				&Logic{Args: []Cond{&Not{&Test{"total", Gt, []int{4}}}, &Test{"note", IsNotEmpty, nil}}}}}}},
		OrderBy: []Key{{Field: "LIMIT", Desc: true, EmptyFirst: true}, {Field: "id"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %s", got)
	}
	const canonical = "FIND shop.`Order Lines` SHOW id, `a``b` AS total WHERE tenant_id = :1 AND (status IN (:2, :3) OR (NOT total > :4 AND note IS NOT EMPTY))" +
		" ORDER BY `LIMIT` DESC EMPTY FIRST, id ASC EMPTY LAST LIMIT 50 OFFSET 10"
	if got.String() != canonical {
		t.Errorf("canonical text\ngot:  %s\nwant: %s", got, canonical)
	}
}

func TestParseRefuses(t *testing.T) {
	const ok = "FIND s.r SHOW id WHERE id = :1 LIMIT 5"
	if _, err := Parse(ok); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"empty":                    "",
		"second statement":         ok + "; " + ok,
		"trailing text":            ok + " id",
		"comment":                  ok + " -- x",
		"text literal":             "FIND s.r SHOW id WHERE id = 'x' LIMIT 5",
		"number literal":           "FIND s.r SHOW id WHERE id = 1 LIMIT 5",
		"field compared to field":  "FIND s.r SHOW id WHERE id = id LIMIT 5",
		"no limit":                 "FIND s.r SHOW id",
		"limit too large":          "FIND s.r SHOW id LIMIT 1001",
		"limit zero":               "FIND s.r SHOW id LIMIT 0",
		"limit is a parameter":     "FIND s.r SHOW id LIMIT :1",
		"limit with leading zero":  "FIND s.r SHOW id LIMIT 05",
		"offset too large":         "FIND s.r SHOW id LIMIT 5 OFFSET 10001",
		"star":                     "FIND s.r SHOW * LIMIT 5",
		"lower-case keywords":      "find s.r show id limit 5",
		"keyword as name":          "FIND s.r SHOW LIMIT LIMIT 5",
		"missing schema":           "FIND r SHOW id LIMIT 5",
		"parameter zero":           "FIND s.r SHOW id WHERE id = :0 LIMIT 5",
		"parameter without number": "FIND s.r SHOW id WHERE id = : LIMIT 5",
		"huge parameter":           "FIND s.r SHOW id WHERE id = :99999999999999999999 LIMIT 5",
		"empty IN":                 "FIND s.r SHOW id WHERE id IN () LIMIT 5",
		"unclosed parenthesis":     "FIND s.r SHOW id WHERE (id = :1 LIMIT 5",
		"unclosed name":            "FIND s.r SHOW `id LIMIT 5",
		"empty name":               "FIND s.r SHOW `` LIMIT 5",
		"newline in name":          "FIND s.r SHOW `a\nb` LIMIT 5",
		"dangling AND":             "FIND s.r SHOW id WHERE id = :1 AND LIMIT 5",
		"lone exclamation mark":    "FIND s.r SHOW id WHERE id ! :1 LIMIT 5",
		"words run together":       "FIND s.r SHOW id LIMIT5",
		"parameter run into word":  "FIND s.r SHOW id WHERE id = :1LIMIT 5",
		"invalid UTF-8":            "FIND s.r SHOW `\xff` LIMIT 5",
		"too deep":                 "FIND s.r SHOW id WHERE " + strings.Repeat("(", 40) + "id = :1" + strings.Repeat(")", 40) + " LIMIT 5",
		"too long":                 ok + strings.Repeat(" ", MaxBytes),
	} {
		s, err := Parse(text)
		var se *SyntaxError
		if s != nil || !errors.As(err, &se) || se.Offset < 0 || se.Offset > len(text) {
			t.Errorf("%s: got %v, %v", name, s, err)
		}
	}
}

func TestCheck(t *testing.T) {
	r := conformance.Load(t, "lab").Schema.Resource("lab.samples")
	check := func(text string, params ...ParamType) error {
		s, err := Parse("FIND lab.samples SHOW id " + text + " LIMIT 5")
		if err != nil {
			t.Fatal(err)
		}
		return Check(s, r, params)
	}
	if err := check("WHERE label CONTAINS :1 AND qty > :2 AND seen_at < :3 AND grade IN (:4) ORDER BY label", TypeText, TypeInteger, TypeDatetime, TypeText); err != nil {
		t.Error(err)
	}
	for want, err := range map[string]error{
		`unknown field "nope"`:             check("WHERE nope IS EMPTY"),
		`"doc" has a type`:                 check("WHERE doc IS EMPTY"),
		`"tags" has a type`:                check("WHERE tags IS EMPTY"),
		`> is not defined for field "l`:    check("WHERE label > :1", TypeText),
		`CONTAINS is not defined`:          check("WHERE qty CONTAINS :1", TypeText),
		`parameter :1 is text but`:         check("WHERE qty = :1", TypeText),
		`parameter :2 is not bound`:        check("WHERE qty = :1 OR qty = :2", TypeInteger),
		`parameter :2 is not used`:         check("WHERE qty = :1", TypeInteger, TypeInteger),
		`field "grade" cannot be sorted`:   check("ORDER BY grade"),
		`output "id" appears twice`:        Check(&Statement{Schema: "lab", Resource: "samples", Show: []Output{{"id", "id"}, {"qty", "id"}}}, r, nil),
		`statement is for another resourc`: Check(&Statement{Schema: "lab", Resource: "other"}, r, nil),
	} {
		var ce *CheckError
		if !errors.As(err, &ce) || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

// TestCompile pins the text for a query using every construct EFL has.
func TestCompile(t *testing.T) {
	f := conformance.Load(t, "shop")
	req := adapter.Request{Schema: f.Schema, Now: conformance.Now, Tenant: &adapter.TenantScope{Column: "tenant_id", Value: conformance.Alpha},
		Query: f.Parse(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":20,"offset":40,"timezone":"Asia/Kolkata",
			"select":[{"field":{"column":"id"}},{"field":{"column":"total_amount"},"as":"total"}],
			"where":{"op":"or","args":[
				{"op":"and","args":[{"op":"in","field":{"column":"status"},"values":["paid","shipped"]},{"op":"gte","field":{"column":"total_amount"},"value":"99.50"}]},
				{"op":"not","arg":{"op":"starts_with","field":{"column":"currency"},"value":"us"}},
				{"op":"gte","field":{"column":"placed_at"},"value":{"relative":{"unit":"day","amount":-7}}}]},
			"order_by":[{"ref":"total","direction":"desc"},{"field":{"column":"id"},"nulls":"first"}]}`)}
	out, err := Adapter{}.Compile(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	const want = "FIND shop.orders SHOW id, total_amount AS total" +
		" WHERE tenant_id = :1 AND ((status IN (:2, :3) AND total_amount >= :4) OR NOT currency STARTS WITH :5 OR placed_at >= :6)" +
		" ORDER BY total_amount DESC EMPTY LAST, id ASC EMPTY FIRST LIMIT 20 OFFSET 40"
	if out.Text != want {
		t.Errorf("got  %s\nwant %s", out.Text, want)
	}
	params := []adapter.Param{{Position: 1, Type: "text", Value: "alpha_outfitters"}, {Position: 2, Type: "text", Value: "paid"},
		{Position: 3, Type: "text", Value: "shipped"}, {Position: 4, Type: "decimal", Value: "99.50"}, {Position: 5, Type: "text", Value: "us"},
		{Position: 6, Type: "datetime", Value: "2026-03-07T18:30:00Z"}}
	if !reflect.DeepEqual(out.Params, params) {
		t.Errorf("parameters: %+v", out.Params)
	}
}

// TestTenantCannotBeBypassed: whatever the condition, the tenant test is a
// top-level AND operand of the parsed statement.
func TestTenantCannotBeBypassed(t *testing.T) {
	n := 0
	for _, c := range conformance.Cases() {
		if c.Tenant == "" {
			continue
		}
		f := conformance.Load(t, c.Fixture)
		out, err := Adapter{}.Compile(context.Background(), adapter.Request{Query: f.Parse(t, c.IR), Schema: f.Schema, Now: conformance.Now,
			Tenant: &adapter.TenantScope{Column: "tenant_id", Value: c.Tenant}})
		if err != nil {
			continue // unsupported, covered by the conformance suite
		}
		n++
		s, err := Parse(out.Text)
		if err != nil {
			t.Fatal(err)
		}
		tenant := &Test{Field: "tenant_id", Op: Eq, Params: []int{1}}
		if l, ok := s.Where.(*Logic); ok && !l.Or && reflect.DeepEqual(l.Args[0], tenant) {
			continue
		}
		if !reflect.DeepEqual(s.Where, tenant) {
			t.Errorf("%s: %s", c.Name, out.Text)
		}
	}
	if n < 30 {
		t.Errorf("only %d queries checked", n)
	}
}

func TestTenantColumnMustBeText(t *testing.T) {
	f := conformance.Load(t, "lab")
	_, err := Adapter{}.Compile(context.Background(), adapter.Request{Schema: f.Schema, Now: conformance.Now,
		Tenant: &adapter.TenantScope{Column: "qty", Value: "5"},
		Query:  f.Parse(t, `{"version":"qb.ir/v1","resource":"lab.samples","limit":1,"select":[{"field":{"column":"id"}}]}`)})
	var ae *adapter.Error
	if !errors.As(err, &ae) || ae.Code != adapter.CodeTenantScope {
		t.Fatalf("got %v", err)
	}
}

// FuzzParse: no input panics, and whatever parses has one canonical text
// that parses to the same statement.
func FuzzParse(f *testing.F) {
	f.Add("FIND shop.orders SHOW id, total AS t WHERE a = :1 AND (b IN (:2, :3) OR NOT c IS EMPTY) ORDER BY id DESC EMPTY FIRST LIMIT 5 OFFSET 1")
	f.Add("FIND s.`a``b` SHOW `FIND` WHERE NOT NOT x STARTS WITH :12 OR y ENDS WITH :1 AND z NOT IN (:1) LIMIT 1000")
	f.Add("FIND s.r SHOW `é ;` LIMIT 1")
	f.Fuzz(func(t *testing.T, text string) {
		s, err := Parse(text)
		if err != nil {
			return
		}
		again, err := Parse(s.String())
		if err != nil {
			t.Fatalf("canonical text does not parse: %v\n%q", err, s.String())
		}
		if !reflect.DeepEqual(again, s) {
			t.Fatalf("round trip changed the statement\n%q\n%q", text, s.String())
		}
	})
}

// TestQuotedNames: names from the schema that look like syntax stay names.
func TestQuotedNames(t *testing.T) {
	for _, name := range []string{"id", "SHOW", "a b", "x`; FIND y", "1st", "é", ":1", "Total"} {
		s := &Statement{Schema: name, Resource: name, Show: []Output{{name, name}}, Where: &Test{Field: name, Op: IsEmpty}, Limit: 1}
		if !schema.ValidIdentifier(name) {
			t.Fatalf("%q is not a registry identifier", name)
		}
		got, err := Parse(s.String())
		if err != nil || !reflect.DeepEqual(got, s) {
			t.Errorf("%q: %v\n%s", name, err, s)
		}
	}
}
