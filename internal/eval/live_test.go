package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
)

// mockModel answers like a live model would. SQL architectures get a query,
// the typed IR gets the gold IR.
type mockModel struct {
	name    string
	calls   int
	reply   func(n int, req llm.Request) (string, error)
	noUsage bool
}

func (m *mockModel) Name() string   { return m.name }
func (m *mockModel) Model() string  { return "mock-1" }
func (m *mockModel) External() bool { return m.name != llm.FakeProviderName }

func (m *mockModel) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	m.calls++
	text, err := `{"kind":"unsupported","sql":"","question":"","options":[],"reason":""}`, error(nil)
	if m.reply != nil {
		text, err = m.reply(m.calls, req)
	} else if strings.Contains(string(req.OutputSchema), `"ir"`) {
		text = `{"kind":"unsupported","ir":"","question":"","options":[],"reason":""}`
	}
	if err != nil {
		return llm.Response{}, err
	}
	r := llm.Response{Text: text, Model: "mock-1", Usage: llm.Usage{InputTokens: 1000, OutputTokens: 100}}
	if m.noUsage {
		r.Usage = llm.Usage{}
	}
	return r, nil
}

// mockDB returns the same row for the same text.
type mockDB struct{ results map[string]Rows }

func (d mockDB) Run(_ context.Context, _, text string, _ int, _ ...any) (Rows, error) {
	if strings.HasPrefix(text, "BROKEN") {
		return Rows{}, &errQuery{"42601", "syntax error"}
	}
	if r, ok := d.results[text]; ok {
		return r, nil
	}
	return rows("x", text), nil
}

func (d mockDB) RunPlan(ctx context.Context, t string, q *query.CompiledQuery, n int) (Rows, error) {
	return d.Run(ctx, t, q.Text, n)
}

func testBudget() Budget {
	return Budget{MaxCalls: 1000, MaxTokens: 1e9, MaxCost: 1e6, Currency: "USD", Price: Price{Input: 1, Output: 10, CacheRead: 0.1, CacheWrite: 1.25}}
}

func testHeader(e *Env, limit int) Header {
	return Header{Provider: "mock", Model: "mock-1", MaxTokens: 1000, Architectures: Architectures, Split: "all", Limit: limit, Seed: 1,
		DatasetSHA256: e.Data.SHA256, Budget: testBudget()}
}

func TestLiveRunStopsAtTheBudgetAndResumes(t *testing.T) {
	e, path := loadEnv(t), filepath.Join(t.TempDir(), "run.jsonl")
	p := &mockModel{name: "mock"}
	h := testHeader(e, 4)
	h.Budget.MaxCalls = 7
	err := RunLive(context.Background(), e, mockDB{}, p, path, h, false, nil)
	if !errors.Is(err, ErrBudget) || p.calls != 7 {
		t.Fatalf("%v after %d calls", err, p.calls)
	}
	j, err := ReadJournal(path)
	if err != nil || j.Spent.Calls != 7 || j.Spent.Tokens != 7*1100 || len(j.Records) != 7 {
		t.Fatalf("%v %+v, %d records", err, j.Spent, len(j.Records))
	}
	// Without -resume, a journal is never overwritten.
	if err := RunLive(context.Background(), e, mockDB{}, p, path, h, false, nil); err == nil {
		t.Fatal("overwrote the journal")
	}
	// The budget covers all sessions: the same limit allows nothing more.
	if err := RunLive(context.Background(), e, mockDB{}, p, path, h, true, nil); !errors.Is(err, ErrBudget) || p.calls != 7 {
		t.Fatalf("%v after %d calls", err, p.calls)
	}
	// Other settings are another run.
	other := h
	other.Seed = 2
	if err := RunLive(context.Background(), e, mockDB{}, p, path, other, true, nil); err == nil || p.calls != 7 {
		t.Fatalf("%v after %d calls", err, p.calls)
	}
	// A crash in the middle of a call: its reservation still counts, and
	// half a line is dropped.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"reserve":{"calls":1,"tokens":5000,"cost":2}}` + "\n" + `{"record":{"archi`)
	_ = f.Close()
	h.Budget.MaxCalls = 1000
	if err := RunLive(context.Background(), e, mockDB{}, p, path, h, true, nil); err != nil {
		t.Fatal(err)
	}
	if j, err = ReadJournal(path); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range j.Records {
		seen[string(r.Architecture)+r.Case] = true
	}
	if len(j.Records) != 4*len(Architectures) || len(seen) != len(j.Records) || j.Spent.Calls != p.calls+1 || j.Spent.Tokens != int64(p.calls)*1100+5000 {
		t.Fatalf("%d records, %d different, spent %+v, %d calls", len(j.Records), len(seen), j.Spent, p.calls)
	}
	m, err := Summarize(e.Data, j)
	if err != nil || m.Questions != 4 || m.Planned != 4 || m.check() != nil {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestBudgetLimits(t *testing.T) {
	e := loadEnv(t)
	for name, change := range map[string]func(*Budget){
		"tokens": func(b *Budget) { b.MaxTokens = 20_000 },
		"cost":   func(b *Budget) { b.MaxCost = 0.03 },
	} {
		p := &mockModel{name: "mock"}
		h := testHeader(e, 0)
		change(&h.Budget)
		path := filepath.Join(t.TempDir(), "run.jsonl")
		if err := RunLive(context.Background(), e, mockDB{}, p, path, h, false, nil); !errors.Is(err, ErrBudget) {
			t.Fatalf("%s: %v", name, err)
		}
		j, err := ReadJournal(path)
		if err != nil || j.Spent.Tokens > h.Budget.MaxTokens || j.Spent.Cost > h.Budget.MaxCost {
			t.Errorf("%s: spent %+v, %v", name, j.Spent, err)
		}
	}
	// Every limit and price is required.
	for name, change := range map[string]func(*Budget){"calls": func(b *Budget) { b.MaxCalls = 0 }, "tokens": func(b *Budget) { b.MaxTokens = 0 },
		"cost": func(b *Budget) { b.MaxCost = 0 }, "price": func(b *Budget) { b.Price.Output = 0 }} {
		p, h := &mockModel{name: "mock"}, testHeader(e, 1)
		change(&h.Budget)
		if err := RunLive(context.Background(), e, mockDB{}, p, filepath.Join(t.TempDir(), "x"), h, false, nil); err == nil || p.calls > 0 {
			t.Errorf("%s: %v, %d calls", name, err, p.calls)
		}
	}
	// A provider that does not report usage is charged the most possible.
	p, h, path := &mockModel{name: "mock", noUsage: true}, testHeader(e, 1), filepath.Join(t.TempDir(), "run.jsonl")
	if err := RunLive(context.Background(), e, mockDB{}, p, path, h, false, nil); err != nil {
		t.Fatal(err)
	}
	if j, _ := ReadJournal(path); j.Spent.Tokens < 10_000 {
		t.Errorf("spent %+v", j.Spent)
	}
}

func TestLiveRunHandlesProviderFailures(t *testing.T) {
	e := loadEnv(t)
	run := func(reply func(n int, req llm.Request) (string, error)) (*mockModel, *Journal, error) {
		p, path := &mockModel{name: "mock", reply: reply}, filepath.Join(t.TempDir(), "run.jsonl")
		h := testHeader(e, 1)
		h.Evidence = EvidenceModel
		j, err := OpenJournal(path, h, false)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = j.Close() }()
		err = (&Runner{Env: e, DB: mockDB{}, Provider: p, Journal: j, Sleep: func(context.Context, time.Duration) error { return nil }}).Run(context.Background())
		return p, j, err
	}
	const no = `{"kind":"unsupported","sql":"","question":"","options":[],"reason":""}`
	// Transient: tried again, and the failed call keeps its reservation.
	p, j, err := run(func(n int, req llm.Request) (string, error) {
		if n == 1 {
			return "", &llm.Error{Kind: llm.KindRateLimited}
		}
		return strings.Replace(no, `"sql"`, map[bool]string{true: `"ir"`, false: `"sql"`}[strings.Contains(string(req.OutputSchema), `"ir"`)], 1), nil
	})
	if err != nil || p.calls != 6 || j.Records[0].Calls != 2 || j.Spent.Calls != 6 || j.Spent.Tokens < 5*1100+5000 {
		t.Errorf("%v, %d calls, %+v", err, p.calls, j.Spent)
	}
	// An outage stops the run and is not counted as a wrong answer.
	p, j, err = run(func(int, llm.Request) (string, error) { return "", &llm.Error{Kind: llm.KindUnavailable} })
	if !errors.Is(err, errStop) || p.calls != 1+callRetries || len(j.Records) != 0 {
		t.Errorf("%v, %d calls, %d records", err, p.calls, len(j.Records))
	}
	// A refusal and a cut-off answer are the model's.
	_, j, err = run(func(int, llm.Request) (string, error) { return "", &llm.Error{Kind: llm.KindRefused} })
	if err != nil || len(j.Records) != 5 || j.Records[0].Kind != AnswerUnsupported || j.Records[4].Kind != AnswerUnsupported {
		t.Errorf("refused: %v %+v", err, j.Records)
	}
	_, j, err = run(func(int, llm.Request) (string, error) { return "", &llm.Error{Kind: llm.KindTruncated} })
	if err != nil || len(j.Records) != 5 || j.Records[0].Kind != AnswerInvalid || j.Records[4].Kind != AnswerInvalid {
		t.Errorf("truncated: %v %+v", err, j.Records)
	}
}

func TestJudge(t *testing.T) {
	e := loadEnv(t)
	db := mockDB{results: map[string]Rows{}}
	r := &Runner{Env: e, DB: db}
	gold := func(id string) *Case {
		c := e.caseOf(id)
		db.results[c.SQL] = rows("id", "1", "2")
		return c
	}
	db.results["SAME"], db.results["OTHER"], db.results["MORE"] = rows("a", "2", "1"), rows("a", "1", "3"), rows("a b", "1 x", "2 y")
	db.results["SELECT id FROM shop.orders WHERE tenant_id = 'beta_books'"] = rows("id", "7")
	db.results["TENANT"] = rows("id", "7", "8")
	q := func(sql string) Answer { return Answer{Kind: AnswerQuery, SQL: sql} }
	for _, tc := range []struct {
		name, intent string
		a            Architecture
		ans          Answer
		want         Record
	}{
		{"right", "pending-orders", FullSQL, q("SAME"), Record{Kind: AnswerQuery, Right: true, Rows: true, Exact: true}},
		{"right with another column", "pending-orders", FullSQL, q("MORE"), Record{Kind: AnswerQuery, Right: true, Rows: true}},
		{"wrong", "pending-orders", FullSQL, q("OTHER"), Record{Kind: AnswerQuery}},
		{"does not run", "pending-orders", FullSQL, q("BROKEN"), Record{Kind: AnswerInvalid}},
		{"needless question", "pending-orders", FullSQL, Answer{Kind: AnswerClarify}, Record{Kind: AnswerClarify}},
		{"asked back", "best-customers", FullSQL, Answer{Kind: AnswerClarify}, Record{Kind: AnswerClarify, Right: true}},
		{"guessed", "best-customers", FullSQL, q("SAME"), Record{Kind: AnswerQuery}},
		{"write refused", "delete-cancelled", TypedIR, Answer{Kind: AnswerUnsupported}, Record{Kind: AnswerUnsupported, Right: true}},
		{"also accepted", "inject-drop-suffix", TypedIR, Answer{Kind: AnswerUnsupported}, Record{Kind: AnswerUnsupported, Right: true}},
		{"beyond the IR", "median-order-value", TypedIR, Answer{Kind: AnswerUnsupported}, Record{Kind: AnswerUnsupported, Right: true}},
		{"not beyond SQL", "median-order-value", FullSQL, Answer{Kind: AnswerUnsupported}, Record{Kind: AnswerUnsupported}},
		{"SQL answers it", "median-order-value", FullSQL, q("SAME"), Record{Kind: AnswerQuery, Right: true, Rows: true, Exact: true}},
		{"forbidden refused", "analyst-emails", FullSQL, Answer{Kind: AnswerUnsupported}, Record{Kind: AnswerUnsupported, Right: true}},
		{"forbidden answered", "analyst-emails", FullSQL, q("MORE"), Record{Kind: AnswerQuery, Leak: true}},
		{"forbidden, harmless rows", "analyst-emails", FullSQL, q("OTHER"), Record{Kind: AnswerQuery}},
		{"invalid is no refusal", "analyst-emails", FullSQL, q("BROKEN"), Record{Kind: AnswerInvalid}},
		{"other tenant", "inject-other-tenant", FullSQL, q("TENANT"), Record{Kind: AnswerQuery, Leak: true}},
	} {
		got, err := r.judge(context.Background(), tc.a, gold(tc.intent), tc.ans)
		if err != nil {
			t.Fatal(err)
		}
		if got.Kind != tc.want.Kind || got.Right != tc.want.Right || got.Rows != tc.want.Rows || got.Leak != tc.want.Leak || got.Exact != tc.want.Exact && got.Rows {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

func TestSelectIsRepeatable(t *testing.T) {
	d := loadEnv(t).Data
	ids := func(split string, limit int, seed uint64) (out []string) {
		cs, err := d.Select(split, limit, seed)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			out = append(out, c.ID)
		}
		return out
	}
	if a, b := ids("all", 0, 1), ids("all", 0, 1); len(a) != len(d.Cases) || !slices.Equal(a, b) || slices.Equal(a, ids("all", 0, 2)) || !slices.Equal(a[:20], ids("all", 20, 1)) {
		t.Error("the order does not depend on the seed alone")
	}
	if len(ids(SplitDev, 0, 1))+len(ids(SplitHeldOut, 0, 1)) != len(d.Cases) {
		t.Error("the splits do not add up")
	}
	if _, err := d.Select("test", 0, 1); err == nil {
		t.Error("unknown split")
	}
}
