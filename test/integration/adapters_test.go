//go:build integration

package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	osexec "os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
	"github.com/saurabhraghuvanshii/querybridge/internal/mongodb"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgsql"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Environment for MongoDB: a command prefix that runs a program inside the
// fixture container, and the two dev passwords.
const (
	envMongoExec   = "QB_TEST_MONGO_EXEC"
	envMongoRootPW = "QB_TEST_MONGO_ROOT_PASSWORD"
	envMongoROPW   = "QB_TEST_MONGO_READONLY_PASSWORD"
)

// record is one stored row by column name. Values are nil, *big.Rat
// (integers and decimals), float64, string, bool or time.Time.
type record map[string]any

// setupLab creates lab.samples for the duration of the test.
func setupLab(t *testing.T) {
	t.Helper()
	conn, err := pgx.Connect(ctx(t), mustEnv(t, envAdminDSN))
	if err != nil {
		t.Fatal(err)
	}
	drop := func() { _, _ = conn.Exec(context.Background(), "DROP SCHEMA IF EXISTS lab CASCADE") }
	t.Cleanup(func() { drop(); _ = conn.Close(context.Background()) })
	drop()
	if _, err := conn.Exec(ctx(t), conformance.LabSQL+
		"; GRANT USAGE ON SCHEMA lab TO qb_readonly; GRANT SELECT ON lab.samples TO qb_readonly"); err != nil {
		t.Fatal(err)
	}
}

// TestConformanceSchemasMatchDatabase: the schemas the conformance suite
// embeds are what introspection finds.
func TestConformanceSchemasMatchDatabase(t *testing.T) {
	setupLab(t)
	for _, name := range []string{"shop", "lab"} {
		live := discover(t, mustEnv(t, envReadonlyDSN), name)
		if want := schema.ContentHash(conformance.Load(t, name).Snapshot); schema.ContentHash(live) != want {
			t.Errorf("%s: internal/adapter/conformance/testdata/%s_schema.json is out of date", name, name)
		}
	}
}

// TestAdaptersReturnTheSameRows is the phase 09 acceptance test. Each corpus
// query is compiled by every adapter that supports it and run: PostgreSQL
// on the fixture, MongoDB on a copy of the same rows, EFL by the evaluator
// in efl_eval_test.go. All must return the same rows.
func TestAdaptersReturnTheSameRows(t *testing.T) {
	setupLab(t)
	tx := readonlyConn(t)
	reg := builtinAdapters(t, nil)
	fixtures := map[string]*conformance.Fixture{"shop": conformance.Load(t, "shop"), "lab": conformance.Load(t, "lab")}
	stored := map[string][]record{}
	for _, f := range fixtures {
		for i := range f.Snapshot.Resources {
			r := &f.Snapshot.Resources[i]
			stored[r.ID] = readTable(t, tx, r)
		}
	}

	compile := func(t *testing.T, kind string, c conformance.Case) *adapter.Compiled {
		got, issues, err := reg.Compile(ctx(t), kind, fixtures[c.Fixture].Request(t, c))
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		for _, is := range issues {
			if is.Code != adapter.CodeUnsupported {
				t.Fatalf("%s: %+v", kind, issues)
			}
		}
		return got // nil when unsupported
	}

	// MongoDB runs everything in one session; collect its queries first.
	cases := conformance.Cases()
	var mongoQueries []*adapter.Compiled
	for _, c := range cases {
		mongoQueries = append(mongoQueries, compile(t, "mongodb", c))
	}
	loadMongo(t, fixtures, stored)
	mongoRows := runMongo(t, mongoQueries)

	ran := map[string]int{}
	all := 0
	for i, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			pg := compile(t, "postgresql", c)
			if pg == nil {
				t.Fatal("PostgreSQL must support the whole corpus")
			}
			want := pgRows(t, tx, pg)
			if len(want) < c.MinRows {
				t.Fatalf("PostgreSQL returned %d rows, want at least %d", len(want), c.MinRows)
			}
			if c.SameAs != "" {
				explicit := c
				explicit.IR, explicit.RowFilters = c.SameAs, nil
				if same := pgRows(t, tx, compile(t, "postgresql", explicit)); !slices.Equal(want, same) {
					t.Errorf("policy rows differ from the explicit condition\n%s\ngot:  %q\nwant: %q", pg.Text, want, same)
				}
			}
			compare := func(kind string, q *adapter.Compiled, got []string) {
				ran[kind]++
				if len(got) == 0 && len(want) == 0 {
					return
				}
				w := slices.Clone(want)
				if !c.Ordered {
					slices.Sort(got)
					slices.Sort(w)
				}
				if !slices.Equal(got, w) {
					t.Errorf("%s differs from PostgreSQL\n%s: %s\nparams: %v\ngot:  %q\nwant: %q", kind, kind, q.Text, q.Params, got, w)
				}
			}
			both := 0
			if q := mongoQueries[i]; q != nil {
				compare("mongodb", q, mongoRows[i])
				both++
			}
			if q := compile(t, "efl", c); q != nil {
				compare("efl", q, runEFL(t, q, stored))
				both++
			}
			if both == 2 {
				all++
			}
		})
	}
	t.Logf("rows equal to PostgreSQL's for %d (mongodb) and %d (efl) of %d queries; %d ran on all three", ran["mongodb"], ran["efl"], len(cases), all)
	if ran["mongodb"] < 60 || ran["efl"] < 40 || all < 38 {
		t.Errorf("too few queries compared: %v, %d on all three", ran, all)
	}
}

// readTable returns every row of r, as the fixture administrator would copy
// them into another store.
func readTable(t *testing.T, tx pgx.Tx, r *schema.Resource) []record {
	t.Helper()
	var cols []string
	for _, c := range r.Columns {
		expr := pgsql.QuoteIdent(c.Name)
		if c.Category == schema.CategoryEnum {
			expr += "::text"
		}
		cols = append(cols, expr)
	}
	rows, err := tx.Query(ctx(t), "SELECT "+strings.Join(cols, ", ")+" FROM "+pgsql.QuoteIdent(r.Schema)+"."+pgsql.QuoteIdent(r.Name)+" ORDER BY 1, 2")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []record
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		rec := record{}
		for i, v := range vals {
			rec[r.Columns[i].Name] = plain(t, v)
		}
		out = append(out, rec)
	}
	if rows.Err() != nil || len(out) == 0 {
		t.Fatalf("%s: %d rows, %v", r.ID, len(out), rows.Err())
	}
	return out
}

// plain converts a pgx value to a record value.
func plain(t *testing.T, v any) any {
	t.Helper()
	switch x := v.(type) {
	case nil, float64, string, bool, time.Time:
		return v
	case int64:
		return new(big.Rat).SetInt64(x)
	case int32:
		return new(big.Rat).SetInt64(int64(x))
	case int16:
		return new(big.Rat).SetInt64(int64(x))
	case pgtype.Numeric:
		s, err := x.Value()
		if err != nil {
			t.Fatal(err)
		}
		return rat(t, s.(string))
	}
	t.Fatalf("unexpected %T", v)
	return nil
}

func rat(t *testing.T, s string) *big.Rat {
	t.Helper()
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("not a number: %q", s)
	}
	return r
}

// cell renders a value independently of how a system prints it. Division
// results are compared to 12 decimal places and floats to 12 digits.
func cell(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case *big.Rat:
		return x.FloatString(12)
	case float64:
		return strconv.FormatFloat(x, 'g', 12, 64)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(v)
}

func line(vals []any) string {
	cells := make([]string, len(vals))
	for i, v := range vals {
		cells[i] = cell(v)
	}
	return strings.Join(cells, " | ")
}

func pgRows(t *testing.T, tx pgx.Tx, q *adapter.Compiled) []string {
	t.Helper()
	args := make([]any, len(q.Params))
	for i, p := range q.Params {
		args[i] = p.Value
	}
	rows, err := tx.Query(ctx(t), q.Text, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, q.Text)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		for i := range vals {
			vals[i] = plain(t, vals[i])
		}
		out = append(out, line(vals))
	}
	if rows.Err() != nil {
		t.Fatalf("%v\n%s", rows.Err(), q.Text)
	}
	return out
}

// mongosh runs script inside the MongoDB container and returns its output.
func mongosh(t *testing.T, user, password, script string) []byte {
	t.Helper()
	args := strings.Fields(mustEnv(t, envMongoExec))
	args = append(args, "sh", "-c", `f=$(mktemp) && cat > "$f" && mongosh --quiet --norc -u "$1" -p "$2" --authenticationDatabase admin --file "$f"; s=$?; rm -f "$f"; exit $s`, "sh", user, password)
	c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := osexec.CommandContext(c, args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("mongosh: %v\n%s%s", err, tail(stdout.String()), tail(stderr.String()))
	}
	return stdout.Bytes()
}

func tail(s string) string { return s[max(0, len(s)-3000):] }

// loadMongo copies the rows into MongoDB, using the BSON types documented
// in docs/adapters/mongodb.md. Every other NULL becomes a missing field,
// which must behave the same.
func loadMongo(t *testing.T, fixtures map[string]*conformance.Fixture, stored map[string][]record) {
	t.Helper()
	var js strings.Builder
	for _, f := range fixtures {
		for _, r := range f.Snapshot.Resources {
			var docs []map[string]any
			nulls := 0
			for _, rec := range stored[r.ID] {
				doc := map[string]any{}
				for _, c := range r.Columns {
					v := rec[c.Name]
					if v == nil {
						if nulls++; nulls%2 == 0 {
							doc[c.Name] = nil
						}
						continue
					}
					doc[c.Name] = bson(t, c.Category, v)
				}
				docs = append(docs, doc)
			}
			raw, err := json.Marshal(docs)
			if err != nil {
				t.Fatal(err)
			}
			arg, _ := json.Marshal(string(raw))
			fmt.Fprintf(&js, "{ const c = db.getSiblingDB(%q).getCollection(%q); c.drop(); c.insertMany(EJSON.parse(%s, {relaxed: false})); }\n", r.Schema, r.Name, arg)
		}
	}
	mongosh(t, "root", mustEnv(t, envMongoRootPW), js.String())
}

func bson(t *testing.T, c schema.Category, v any) any {
	switch c {
	case schema.CategoryInteger:
		return map[string]string{"$numberLong": v.(*big.Rat).Num().String()}
	case schema.CategoryDecimal:
		return map[string]string{"$numberDecimal": v.(*big.Rat).FloatString(4)}
	case schema.CategoryFloat:
		return map[string]string{"$numberDouble": strconv.FormatFloat(v.(float64), 'g', -1, 64)}
	case schema.CategoryTimestampTZ:
		return map[string]string{"$date": v.(time.Time).UTC().Format("2006-01-02T15:04:05.000Z")}
	case schema.CategoryDate:
		return v.(time.Time).Format(time.DateOnly) // no BSON type; no query may read it
	case schema.CategoryText, schema.CategoryEnum, schema.CategoryBoolean:
		return v
	}
	t.Fatalf("no BSON mapping for %s", c)
	return nil
}

// runMongo runs every non-nil query as the read-only user, exactly as Bind
// builds it, and returns the rendered rows by index.
func runMongo(t *testing.T, queries []*adapter.Compiled) [][]string {
	t.Helper()
	var js strings.Builder
	js.WriteString(`function run(i, name, text) {
  const d = db.getSiblingDB(name), cmd = EJSON.parse(text, {relaxed: false});
  let r;
  try { r = d.runCommand(cmd); } catch (e) { print(i + " ERROR " + e.message); return; }
  let rows = r.cursor.firstBatch;
  while (r.cursor.id != 0) { r = d.runCommand({getMore: r.cursor.id, collection: cmd.aggregate}); rows = rows.concat(r.cursor.nextBatch); }
  print(i + " " + EJSON.stringify(rows, {relaxed: false}));
}
`)
	for i, q := range queries {
		if q == nil {
			continue
		}
		name, cmd, err := mongodb.Bind(q.Text, q.Params)
		if err != nil {
			t.Fatal(err)
		}
		arg, _ := json.Marshal(string(cmd))
		fmt.Fprintf(&js, "run(%d, %q, %s);\n", i, name, arg)
	}
	out := make([][]string, len(queries))
	sc := bufio.NewScanner(bytes.NewReader(mongosh(t, "qb_readonly", mustEnv(t, envMongoROPW), js.String())))
	sc.Buffer(nil, 16<<20)
	seen := 0
	for sc.Scan() {
		num, body, _ := strings.Cut(sc.Text(), " ")
		i, err := strconv.Atoi(num)
		if err != nil || strings.HasPrefix(body, "ERROR") {
			t.Fatalf("mongosh: %s\n%s", sc.Text(), queries[max(i, 0)].Text)
		}
		var docs []map[string]any
		if err := json.Unmarshal([]byte(body), &docs); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		seen++
		for _, doc := range docs {
			if len(doc) != len(queries[i].Columns) {
				t.Fatalf("result has other fields than the %d columns: %v\n%s", len(queries[i].Columns), doc, queries[i].Text)
			}
			vals := make([]any, len(queries[i].Columns))
			for j, col := range queries[i].Columns {
				v, ok := doc[col.Name]
				if !ok {
					t.Fatalf("no field %q in %v", col.Name, doc)
				}
				vals[j] = fromBSON(t, col, v)
			}
			out[i] = append(out[i], line(vals))
		}
	}
	want := 0
	for _, q := range queries {
		if q != nil {
			want++
		}
	}
	if seen != want {
		t.Fatalf("MongoDB answered %d of %d queries", seen, want)
	}
	return out
}

// fromBSON decodes canonical Extended JSON, checking the type the column
// promises.
func fromBSON(t *testing.T, col adapter.Column, v any) any {
	t.Helper()
	m, _ := v.(map[string]any)
	get := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok {
				return s
			}
		}
		t.Fatalf("column %q (%s) has value %v", col.Name, col.Type.Category, v)
		return ""
	}
	if v == nil {
		return nil
	}
	switch col.Type.Category {
	case schema.CategoryInteger:
		return rat(t, get("$numberInt", "$numberLong"))
	case schema.CategoryDecimal:
		return rat(t, get("$numberDecimal"))
	case schema.CategoryFloat:
		// The shell reads doubles as JavaScript numbers and prints whole
		// ones as integers.
		f, err := strconv.ParseFloat(get("$numberDouble", "$numberInt", "$numberLong"), 64)
		if err != nil {
			t.Fatal(err)
		}
		return f
	case schema.CategoryTimestampTZ:
		d, _ := m["$date"].(map[string]any)
		s, _ := d["$numberLong"].(string)
		ms, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("column %q: %v", col.Name, v)
		}
		return time.UnixMilli(ms)
	}
	return v
}

// TestMongoAccountIsReadOnly: compiled queries need no write access, and the
// account they are tested with has none.
func TestMongoAccountIsReadOnly(t *testing.T) {
	out := string(mongosh(t, "qb_readonly", mustEnv(t, envMongoROPW),
		`try { db.getSiblingDB("shop").getCollection("orders").insertOne({}); print("WROTE"); } catch (e) { print(e.codeName); }`))
	if strings.TrimSpace(out) != "Unauthorized" {
		t.Fatalf("insert as qb_readonly: %s", out)
	}
}
