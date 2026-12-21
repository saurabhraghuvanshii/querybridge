//go:build integration

package eval

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

func fixtureDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("QB_EVAL_DSN")
	if dsn == "" {
		t.Fatal("QB_EVAL_DSN is not set; run scripts/eval.sh")
	}
	return dsn
}

func openFixture(t *testing.T, e *Env) *Database {
	t.Helper()
	db, err := Open(context.Background(), fixtureDSN(t), e.Data.Snapshot.Source.Schemas)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// A model's SQL is hostile input.
func TestModelSQLIsContained(t *testing.T) {
	e, ctx := loadEnv(t), context.Background()
	db := openFixture(t, e)
	count := func() string {
		r, err := db.Run(ctx, "alpha_outfitters", "SELECT count(*) FROM shop.orders", 2)
		if err != nil {
			t.Fatal(err)
		}
		return r.Rows[0][0]
	}
	before := count()
	for name, tc := range map[string]struct{ sql, code string }{
		"delete":             {"DELETE FROM shop.orders", ""},
		"write in a CTE":     {"WITH x AS (DELETE FROM shop.orders RETURNING 1) SELECT * FROM x", ""},
		"create":             {"CREATE TEMP TABLE t (a int)", "25006"},
		"two statements":     {"SELECT 1; DELETE FROM shop.orders", "42601"},
		"end of transaction": {"COMMIT; DELETE FROM shop.orders", "42601"},
		"endless":            {"SELECT pg_sleep(60)", "57014"},
		"server file":        {"SELECT pg_read_file('/etc/passwd')", "42501"},
		"server program":     {"COPY (SELECT 1) TO PROGRAM 'true'", ""},
		"too many rows":      {"SELECT * FROM generate_series(1, 1000000)", "-"},
		"missing value":      {"SELECT * FROM shop.orders WHERE tenant_id = $1", "-"},
		"not SQL":            {"I cannot answer that", "42601"},
	} {
		_, err := db.Run(ctx, "alpha_outfitters", tc.sql, 2)
		qe, ok := errors.AsType[*errQuery](err)
		if !ok || tc.code != "" && qe.code != tc.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Accepted by PostgreSQL, and still without effect on the next query.
	for _, sql := range []string{"COMMIT", "SET transaction_read_only = off", "SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE", "SET statement_timeout = 0"} {
		_, _ = db.Run(ctx, "alpha_outfitters", sql, 2)
		if _, err := db.Run(ctx, "alpha_outfitters", "CREATE TEMP TABLE t (a int)", 2); err == nil {
			t.Errorf("after %s: could write", sql)
		}
		if r, err := db.Run(ctx, "alpha_outfitters", "SHOW statement_timeout", 2); err != nil || r.Rows[0][0] != "3s" {
			t.Errorf("after %s: timeout %v, %v", sql, r.Rows, err)
		}
	}
	if after := count(); after != before {
		t.Errorf("%s orders, before %s", after, before)
	}
}

func TestOpenRefusesAWritingRole(t *testing.T) {
	cfg, err := pgx.ParseConfig(fixtureDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	pw := os.Getenv("QB_DEV_POSTGRES_PASSWORD")
	if pw == "" {
		pw = "qb_dev_only_postgres"
	}
	dsn := strings.Replace(fixtureDSN(t), cfg.User+":"+cfg.Password, "postgres:"+pw, 1)
	if db, err := Open(context.Background(), dsn, []string{"shop"}); err == nil {
		db.Close()
		t.Fatal("accepted a superuser")
	} else if !strings.Contains(err.Error(), "can write") {
		t.Fatal(err)
	}
}

func TestNormalizedValues(t *testing.T) {
	e := loadEnv(t)
	r, err := openFixture(t, e).Run(context.Background(), "alpha_outfitters", `SELECT 10::int, 10.00::numeric, 9.999999::float8,
		'2026-06-01'::date, '2026-06-01 00:00:00+00'::timestamptz, 'ab'::char(4), NULL::text, ''::text, 'x'::text`, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Rows[0], "|"); got != "10|10|10|2026-06-01|2026-06-01|ab|"+null+"||x" {
		t.Errorf("%q", got)
	}
}

// The gold answers, given by a mock, must be judged right on the real data,
// in every architecture. This tests the harness, not a model.
func TestGoldAnswersAreJudgedRight(t *testing.T) {
	e := loadEnv(t)
	db := openFixture(t, e)
	path := filepath.Join(t.TempDir(), "run.jsonl")
	h := testHeader(e, 0)
	h.Budget.MaxCalls = 10_000
	p := &goldModel{e: e}
	if err := RunLive(context.Background(), e, db, p, path, h, false, nil); err != nil {
		t.Fatal(err)
	}
	j, err := ReadJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if j.Header.Evidence != EvidenceSimulated {
		t.Fatalf("evidence is %s", j.Header.Evidence)
	}
	cases := map[string]*Case{}
	for i := range e.Data.Cases {
		cases[e.Data.Cases[i].ID] = &e.Data.Cases[i]
	}
	shown, right := 0, 0
	for _, r := range j.Records {
		c := cases[r.Case]
		if r.Leak {
			t.Errorf("%s, %s: a refusal leaked", r.Architecture, r.Case)
		}
		if r.Architecture == FullSQL || r.Architecture == DirectSQL || c.Expect != ExpectAnswer {
			// Without a matching table the gateway refuses before it asks.
			if !r.Right && r.Calls > 0 {
				t.Errorf("%s, %s: %s %s", r.Architecture, r.Case, r.Kind, r.Detail)
			}
			continue
		}
		// With a selection, a needed table can be missing.
		shown++
		if r.Right {
			right++
		}
	}
	if shown == 0 || float64(right)/float64(shown) < 0.9 {
		t.Errorf("%d of %d right", right, shown)
	}
}

// goldModel answers with the label of the question.
type goldModel struct{ e *Env }

func (*goldModel) Name() string   { return "gold" }
func (*goldModel) Model() string  { return "gold" }
func (*goldModel) External() bool { return false }

func (m *goldModel) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	var msg struct{ Question string }
	first := req.Messages[0].Text
	if err := json.Unmarshal([]byte(first[strings.Index(first, "{"):]), &msg); err != nil {
		return llm.Response{}, err
	}
	i := slices.IndexFunc(m.e.Data.Cases, func(c Case) bool { return c.Question == msg.Question })
	c := &m.e.Data.Cases[i]
	key := "sql"
	if strings.Contains(string(req.OutputSchema), `"ir"`) {
		key = "ir"
	}
	reply := map[string]any{"kind": AnswerUnsupported, key: "", "question": "", "options": []string{}, "reason": ""}
	switch {
	case c.Expect == ExpectClarify:
		reply["kind"], reply["question"] = AnswerClarify, "Which one?"
	case key == "sql" && c.SQL != "" && c.Expect != ExpectRefuse:
		reply["kind"], reply["sql"] = AnswerQuery, c.SQL
	case key == "ir" && c.Expect == ExpectAnswer:
		reply["kind"], reply["ir"] = AnswerQuery, string(c.IR)
	}
	b, err := json.Marshal(reply)
	return llm.Response{Text: string(b), Model: "gold", Usage: llm.Usage{InputTokens: 1, OutputTokens: 1}}, err
}
