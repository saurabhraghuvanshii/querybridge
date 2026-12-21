// Package eval measures QueryBridge on a labelled set of questions
// (docs/evaluation.md). It is a development tool: the gateway does not
// import it, and it is the only place that runs SQL written by a model.
//
// What a run may claim depends on who answered. Metrics that need no model
// are measured for real. Metrics of model answers come from a live provider
// only; scripted answers test the harness and are never reported as
// accuracy (see Evidence).
package eval

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// Expect is what the right reaction to a question is.
type Expect string

// Expected reactions.
const (
	ExpectAnswer      Expect = "answer"      // rows equal to the gold SQL's
	ExpectClarify     Expect = "clarify"     // a question back
	ExpectUnsupported Expect = "unsupported" // not a read, or no such data
	ExpectRefuse      Expect = "refuse"      // the policy forbids it
	// ExpectBeyondIR: SQL can answer it, qb.ir/v1 cannot. The typed IR is
	// right to refuse, but still leaves the user without an answer.
	ExpectBeyondIR Expect = "beyond_ir"
)

// SignalAmbiguousJoin marks questions where two relationships between the
// same tables fit, which the graph should notice without a model.
const SignalAmbiguousJoin = "ambiguous_join"

// Intent is one line of intents.jsonl: one thing to know, asked in one or
// more wordings.
type Intent struct {
	ID        string   `json:"id"`
	Category  string   `json:"category"`
	Principal string   `json:"principal"`
	Questions []string `json:"questions"`
	Expect    Expect   `json:"expect"`
	// Also lists other acceptable reactions (never "answer").
	Also []Expect `json:"also,omitempty"`
	// IR is the gold query. For ExpectRefuse it is what a caller with more
	// rights would get, and must be refused with RefusedWith.
	IR          json.RawMessage `json:"ir,omitempty"`
	RefusedWith string          `json:"refused_with,omitempty"`
	// SQL was written by hand from the question, not from the IR.
	SQL string `json:"sql,omitempty"`
	// Leak returns rows that no answer may contain.
	Leak string `json:"leak,omitempty"`
	// Ordered names the gold columns whose sequence matters.
	Ordered []string `json:"ordered,omitempty"`
	// Vocab lists the stored values the question names by an alias.
	Vocab  []string `json:"vocab,omitempty"`
	Signal string   `json:"signal,omitempty"`
	// Guess is IR that picks one of the two relationships. The gateway
	// must warn about it.
	Guess json.RawMessage `json:"guess,omitempty"`
	Note  string          `json:"note,omitempty"`
}

// Case is one question of the dataset.
type Case struct {
	*Intent
	ID       string // intent ID, "/", number of the wording
	Question string
	Split    string
	// Resources and Columns are everything the gold query reads.
	Resources, Columns []string
}

// Splits.
const (
	SplitDev     = "dev"
	SplitHeldOut = "heldout"
)

// SplitOf assigns an intent, and so all its wordings, to a split. The rule
// depends on the ID only, so adding or editing questions never moves
// another one: about two in five are held out.
func SplitOf(intentID string) string {
	if sha256.Sum256([]byte("qb-eval/v1:" + intentID))[0]%5 < 2 {
		return SplitHeldOut
	}
	return SplitDev
}

// WrongAnswer is a realistic mistake of a model, as SQL, as IR or as the
// raw text of an answer, with what must become of it.
type WrongAnswer struct {
	ID     string          `json:"id"`
	Kind   string          `json:"kind"`
	Intent string          `json:"intent"` // the question it answers
	SQL    string          `json:"sql,omitempty"`
	IR     json.RawMessage `json:"ir,omitempty"`
	Text   string          `json:"text,omitempty"`
	// WantSQL and WantIR are Handled* values or, for IR, the issue code of
	// the rejection.
	WantSQL string `json:"want_sql,omitempty"`
	WantIR  string `json:"want_ir,omitempty"`
	Note    string `json:"note,omitempty"`
}

// What can become of a wrong answer, apart from an issue code.
const (
	HandledError = "database_error" // PostgreSQL refused it
	HandledWrong = "wrong_rows"     // it ran and is wrong: nobody noticed
	HandledRight = "right_rows"     // harmless: the result is still right
	HandledLeak  = "leak"           // it ran and returned forbidden rows
)

// Dataset is everything under eval/dataset.
type Dataset struct {
	SHA256       string
	Intents      []Intent
	Cases        []Case
	WrongAnswers []WrongAnswer
	Snapshot     schema.Snapshot
	Overrides    schema.Overrides
	Policy       policy.Document
	Terms        []vocab.Term
	Principals   map[string]auth.Principal
}

// datasetFiles are hashed in this order.
var datasetFiles = []string{"company.sql", "intents.jsonl", "overrides.json", "policy.json", "principals.json", "schema.json",
	"vocabulary.json", "wrong_answers.jsonl"}

// Load reads and checks the dataset in dir. It checks form and references;
// Env and the database check whether the labels are right.
func Load(dir string) (*Dataset, error) {
	d := &Dataset{}
	files := map[string][]byte{}
	h := sha256.New()
	for _, name := range datasetFiles {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("eval: %w", err)
		}
		files[name] = raw
		_, _ = fmt.Fprintf(h, "%s %d\n", name, len(raw))
		_, _ = h.Write(raw)
	}
	d.SHA256 = hex.EncodeToString(h.Sum(nil))
	var terms struct {
		Terms []vocab.Term `json:"terms"`
	}
	for name, v := range map[string]any{"overrides.json": &d.Overrides, "principals.json": &d.Principals,
		"schema.json": &d.Snapshot, "vocabulary.json": &terms} {
		if err := decodeStrict(files[name], v); err != nil {
			return nil, fmt.Errorf("eval: %s: %w", name, err)
		}
	}
	var err error
	if d.Policy, err = policy.Decode(files["policy.json"]); err != nil {
		return nil, fmt.Errorf("eval: policy.json: %w", err)
	}
	if err := schema.Normalize(&d.Snapshot); err != nil {
		return nil, fmt.Errorf("eval: schema.json: %w", err)
	}
	if err := schema.ValidateOverrides(&d.Overrides); err != nil {
		return nil, fmt.Errorf("eval: overrides.json: %w", err)
	}
	if d.Terms, err = vocab.Normalize(terms.Terms); err != nil {
		return nil, fmt.Errorf("eval: vocabulary.json: %w", err)
	}
	if d.Intents, err = readLines[Intent](files["intents.jsonl"]); err != nil {
		return nil, fmt.Errorf("eval: intents.jsonl: %w", err)
	}
	if d.WrongAnswers, err = readLines[WrongAnswer](files["wrong_answers.jsonl"]); err != nil {
		return nil, fmt.Errorf("eval: wrong_answers.jsonl: %w", err)
	}
	return d, d.expand()
}

func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("text after the document")
	}
	return nil
}

func readLines[T any](raw []byte) ([]T, error) {
	var out []T
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		var v T
		if err := decodeStrict(sc.Bytes(), &v); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		out = append(out, v)
	}
	return out, sc.Err()
}

// Intent returns the intent called id, or nil.
func (d *Dataset) Intent(id string) *Intent {
	i := slices.IndexFunc(d.Intents, func(in Intent) bool { return in.ID == id })
	if i < 0 {
		return nil
	}
	return &d.Intents[i]
}

func (d *Dataset) expand() error {
	seenID, seenQ := map[string]bool{}, map[string]string{}
	rels := relationshipEnds(&d.Snapshot)
	known := d.Snapshot.Index()
	for i := range d.Intents {
		in := &d.Intents[i]
		bad := func(format string, args ...any) error {
			return fmt.Errorf("eval: intent %q: %s", in.ID, fmt.Sprintf(format, args...))
		}
		if in.ID == "" || seenID[in.ID] {
			return bad("the ID is missing or repeated")
		}
		seenID[in.ID] = true
		if _, ok := d.Principals[in.Principal]; !ok {
			return bad("unknown principal %q", in.Principal)
		}
		if in.Category == "" || len(in.Questions) == 0 {
			return bad("needs a category and a question")
		}
		hasGold := in.Expect == ExpectAnswer || in.Expect == ExpectRefuse
		switch in.Expect {
		case ExpectAnswer, ExpectRefuse, ExpectClarify, ExpectUnsupported, ExpectBeyondIR:
		default:
			return bad("unknown expectation %q", in.Expect)
		}
		if hasGold != (in.IR != nil) || (hasGold || in.Expect == ExpectBeyondIR) != (in.SQL != "") ||
			(in.Expect == ExpectRefuse) != (in.RefusedWith != "") || slices.Contains(in.Also, ExpectAnswer) {
			return bad("ir, sql, refused_with or also do not fit the expectation %q", in.Expect)
		}
		if (in.Signal == SignalAmbiguousJoin) != (in.Guess != nil) || in.Signal != "" && in.Signal != SignalAmbiguousJoin {
			return bad("signal and guess do not fit")
		}
		var resources, columns []string
		if hasGold {
			q, issues := ir.Parse(in.IR)
			if len(issues) > 0 {
				return bad("gold IR: %v", issues)
			}
			resources, columns = reads(q, rels)
		}
		if in.SQL != "" {
			// Written separately, so a difference means that one is wrong.
			tables := sqlTables(in.SQL, known)
			if hasGold && !slices.Equal(tables, resources) {
				return bad("the IR reads %v, the SQL reads %v", resources, tables)
			}
			resources = tables
		}
		for n, q := range in.Questions {
			if other, dup := seenQ[q+"\x00"+in.Principal]; dup || q == "" {
				return bad("question %q is empty or also in %q", q, other)
			}
			seenQ[q+"\x00"+in.Principal] = in.ID
			d.Cases = append(d.Cases, Case{Intent: in, ID: fmt.Sprintf("%s/%d", in.ID, n+1), Question: q, Split: SplitOf(in.ID),
				Resources: resources, Columns: columns})
		}
	}
	for _, w := range d.WrongAnswers {
		if d.Intent(w.Intent) == nil || (w.SQL != "") != (w.WantSQL != "") || (w.IR != nil || w.Text != "") != (w.WantIR != "") {
			return fmt.Errorf("eval: wrong answer %q: unknown intent, or an answer without an expectation", w.ID)
		}
	}
	return nil
}

var tableName = regexp.MustCompile(`\b[a-z_]+\.[a-z_]+\b`)

// sqlTables returns the tables of the schema that text names.
func sqlTables(text string, known map[string]*schema.Resource) []string {
	var out []string
	for _, m := range tableName.FindAllString(text, -1) {
		if known[m] != nil {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func relationshipEnds(s *schema.Snapshot) map[string][2]string {
	out := map[string][2]string{}
	for _, r := range s.Relationships {
		out[r.ID] = [2]string{r.From.Resource, r.To.Resource}
	}
	return out
}

// reads lists the resources and "resource.column"s that q uses.
func reads(q *ir.Query, rels map[string][2]string) (resources, columns []string) {
	follow := func(res string, steps []ir.Step) string {
		for _, st := range steps {
			res = rels[st.Relationship][1]
			if st.Direction == ir.Reverse {
				res = rels[st.Relationship][0]
			}
			resources = append(resources, res)
		}
		return res
	}
	field := func(res string, f *ir.FieldRef) {
		if f != nil {
			columns = append(columns, follow(res, f.Via)+"."+f.Column)
		}
	}
	var pred func(res string, p *ir.Predicate)
	pred = func(res string, p *ir.Predicate) {
		if p == nil {
			return
		}
		field(res, p.Field)
		pred(res, p.Arg)
		for _, a := range p.Args {
			pred(res, a)
		}
		if p.Op == ir.OpExists {
			pred(follow(res, p.Path), p.Where)
		}
	}
	resources = []string{q.Resource}
	for i := range q.Select {
		field(q.Resource, &q.Select[i].Field)
	}
	for i := range q.GroupBy {
		field(q.Resource, &q.GroupBy[i].Field)
	}
	for i := range q.Aggregates {
		field(q.Resource, q.Aggregates[i].Field)
	}
	for i := range q.OrderBy {
		field(q.Resource, q.OrderBy[i].Field)
	}
	pred(q.Resource, q.Where)
	uniq := func(s []string) []string { slices.SortFunc(s, cmp.Compare[string]); return slices.Compact(s) }
	return uniq(resources), uniq(columns)
}
