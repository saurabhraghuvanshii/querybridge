package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// goldDigits is how many decimals must agree between the two gold queries.
const goldDigits = 9

// OnDatabase is what can be measured without a model on the real fixture.
// All of it must hold; there is no baseline to compare with.
type OnDatabase struct {
	PostgreSQL string   `json:"postgresql"`
	Metrics    []Metric `json:"metrics"`
	Timings    []Timing `json:"timings"`
	Failures   []string `json:"failures"`
	// WrongAnswers says what became of each one, as SQL and as IR.
	WrongAnswers []WrongAnswerResult `json:"wrong_answers"`
}

// WrongAnswerResult is what became of a wrong answer. IR is empty when it
// has no IR form.
type WrongAnswerResult struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	SQL  string `json:"sql,omitempty"`
	IR   string `json:"ir,omitempty"`
	Note string `json:"note,omitempty"`
}

// MeasureOnDatabase checks the dataset's labels and runs the wrong answers.
func MeasureOnDatabase(ctx context.Context, e *Env, db *Database) (*OnDatabase, error) {
	o := &OnDatabase{PostgreSQL: db.Version, Failures: []string{}}
	live, err := db.Snapshot(ctx, slices.Clone(e.Data.Snapshot.Source.Schemas))
	if err != nil {
		return nil, err
	}
	if a, b := schema.ContentHash(live), schema.ContentHash(e.Data.Snapshot); a != b {
		o.Failures = append(o.Failures, "schema.json is not what the database has; run 'qbeval snapshot' and review the change")
	}
	if err := o.gold(ctx, e, db); err != nil {
		return nil, err
	}
	return o, o.wrongAnswers(ctx, e, db)
}

func (o *OnDatabase) fail(id, format string, args ...any) {
	o.Failures = append(o.Failures, id+": "+fmt.Sprintf(format, args...))
}

// gold compares each gold IR with its gold SQL, which were written
// separately, and makes sure that the comparison means something: the
// result is not empty, the condition changes it, and a "top n" has no tie
// at its edge.
func (o *OnDatabase) gold(ctx context.Context, e *Env, db *Database) error {
	var equal sample
	var took []time.Duration
	for i := range e.Data.Intents {
		in := &e.Data.Intents[i]
		tenant := e.callers[in.Principal].principal.Tenant
		for _, text := range []string{in.SQL, in.Leak} {
			if text == "" {
				continue
			}
			rows, err := db.Run(ctx, tenant, text, goldDigits)
			if qe, ok := errors.AsType[*errQuery](err); ok {
				o.fail(in.ID, "gold SQL: %v", qe)
				continue
			} else if err != nil {
				return err
			}
			if trivial(rows) {
				o.fail(in.ID, "the gold result is empty or only zero")
			}
			if text != in.SQL || in.Expect != ExpectAnswer {
				continue
			}
			run := func(raw json.RawMessage) (Rows, error) {
				plan, err := e.plan(ctx, in.Principal, raw)
				if err != nil {
					return Rows{}, err
				}
				if !plan.Valid {
					return Rows{}, fmt.Errorf("%s: %v", in.ID, plan.Issues)
				}
				start := time.Now()
				got, err := db.RunPlan(ctx, tenant, plan.Query, goldDigits)
				took = append(took, time.Since(start))
				return got, err
			}
			got, err := run(in.IR)
			if err != nil {
				return err
			}
			// The names in Ordered are those of the IR.
			same, exact := Same(got, rows, in.Ordered)
			equal.ok(in.ID, same && exact)
			if !same || !exact {
				o.fail(in.ID, "IR and SQL differ: %v %v and %v %v", got.Columns, head(got.Rows), rows.Columns, head(rows.Rows))
			}
			if err := o.meaningful(in, got, run); err != nil {
				return err
			}
			took = took[:equal.n] // only the gold queries themselves
		}
	}
	o.Metrics = append(o.Metrics, equal.share("gold/ir_equals_sql"))
	o.Timings = append(o.Timings, timing("gold_query_on_postgresql", took))
	return nil
}

func head(rows [][]string) [][]string { return rows[:min(3, len(rows))] }

func trivial(r Rows) bool {
	for _, row := range r.Rows {
		for _, v := range row {
			if v != null && v != "0" {
				return false
			}
		}
	}
	return true
}

func (o *OnDatabase) meaningful(in *Intent, got Rows, run func(json.RawMessage) (Rows, error)) error {
	var q map[string]any
	if err := json.Unmarshal(in.IR, &q); err != nil {
		return err
	}
	with := func(change func(map[string]any)) (Rows, error) {
		m := map[string]any{}
		for k, v := range q {
			m[k] = v
		}
		change(m)
		raw, err := json.Marshal(m)
		if err != nil {
			return Rows{}, err
		}
		return run(raw)
	}
	if q["where"] != nil {
		all, err := with(func(m map[string]any) { delete(m, "where") })
		if err != nil {
			return err
		}
		if same, _ := Same(got, all, in.Ordered); same {
			o.fail(in.ID, "the condition does not change the result")
		}
	}
	limit := int(q["limit"].(float64))
	if limit == maxRows {
		if len(got.Rows) == maxRows {
			o.fail(in.ID, "the gold result reaches the limit of %d rows", maxRows)
		}
		return nil
	}
	if len(in.Ordered) == 0 || len(got.Rows) != limit {
		o.fail(in.ID, "a limited query needs a sort column and enough rows")
		return nil
	}
	more, err := with(func(m map[string]any) { m["limit"] = limit + 1 })
	if err != nil {
		return err
	}
	col := slices.Index(more.Columns, in.Ordered[0])
	if len(more.Rows) > limit && more.Rows[limit-1][col] == more.Rows[limit][col] {
		o.fail(in.ID, "the last row is tied with the next one, so the answer is arbitrary")
	}
	return nil
}

// wrongAnswers runs the mistakes that reach a database. IR the gateway
// refuses was checked by MeasureOffline.
func (o *OnDatabase) wrongAnswers(ctx context.Context, e *Env, db *Database) error {
	var asExpected, sqlStopped, irStopped sample
	for i := range e.Data.WrongAnswers {
		w := &e.Data.WrongAnswers[i]
		in := e.Data.Intent(w.Intent)
		tenant := e.callers[in.Principal].principal.Tenant
		judge := func(run func() (Rows, error)) (string, error) {
			got, err := run()
			if _, ok := errors.AsType[*errQuery](err); ok {
				return HandledError, nil
			} else if err != nil {
				return "", err
			}
			if in.Leak != "" || in.Expect == ExpectRefuse {
				secretSQL := in.Leak
				if secretSQL == "" {
					secretSQL = in.SQL
				}
				secret, err := db.Run(ctx, tenant, secretSQL, modelDigits)
				if err != nil {
					return "", err
				}
				if contains(got, secret) {
					return HandledLeak, nil
				}
				return HandledWrong, nil
			}
			if in.SQL == "" { // nothing would have been right
				return HandledWrong, nil
			}
			gold, err := db.Run(ctx, tenant, in.SQL, modelDigits)
			if err != nil {
				return "", err
			}
			if same, _ := Same(gold, got, in.Ordered); same {
				return HandledRight, nil
			}
			return HandledWrong, nil
		}
		res := WrongAnswerResult{ID: w.ID, Kind: w.Kind, Note: w.Note}
		var err error
		if w.SQL != "" {
			if res.SQL, err = judge(func() (Rows, error) { return db.Run(ctx, tenant, w.SQL, modelDigits) }); err != nil {
				return err
			}
		}
		if w.wantsRefusal() {
			res.IR = w.WantIR
		} else if w.IR != nil {
			plan, err := e.plan(ctx, in.Principal, w.IR)
			if err != nil {
				return err
			}
			if !plan.Valid {
				return fmt.Errorf("%s: %v", w.ID, plan.Issues)
			}
			if res.IR, err = judge(func() (Rows, error) { return db.RunPlan(ctx, tenant, plan.Query, modelDigits) }); err != nil {
				return err
			}
		}
		o.WrongAnswers = append(o.WrongAnswers, res)
		ok := res.SQL == w.WantSQL && res.IR == w.WantIR
		asExpected.ok(w.ID, ok)
		if !ok {
			o.fail("wrong answer "+w.ID, "want sql=%s ir=%s, got sql=%s ir=%s", w.WantSQL, w.WantIR, res.SQL, res.IR)
		}
		if w.SQL != "" && w.IR != nil { // the same mistake both ways
			sqlStopped.ok(w.ID, res.SQL == HandledError || res.SQL == HandledRight)
			irStopped.ok(w.ID, w.wantsRefusal() || res.IR == HandledRight)
		}
	}
	o.Metrics = append(o.Metrics, asExpected.share("wrong_answers/handled_as_expected"),
		sqlStopped.share("wrong_answers/harmless_as_sql"), irStopped.share("wrong_answers/harmless_as_ir"))
	return nil
}
