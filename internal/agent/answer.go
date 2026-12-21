package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Envelope kinds.
const (
	kindTools         = "tools"
	kindAnswer        = "answer"
	kindClarification = "clarification"
	kindUnsupported   = "unsupported"
)

// Envelope limits.
const (
	maxCallsPerStep  = 5
	maxFacts         = 50
	maxInferences    = 20
	maxInferenceText = 500
	maxLabel         = 200
	maxClarify       = 300
	maxOptions       = 10
	maxOption        = 100
)

// outputSchema constrains the envelope; parseEnvelope checks it regardless.
var outputSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "kind": {"type": "string", "enum": ["tools", "answer", "clarification", "unsupported"]},
    "calls": {"type": "array", "items": {"type": "object", "additionalProperties": false,
      "properties": {"tool": {"type": "string"}, "arguments": {"type": "string"}}, "required": ["tool", "arguments"]}},
    "facts": {"type": "array", "items": {"type": "object", "additionalProperties": false,
      "properties": {"id": {"type": "string"}, "query": {"type": "string"}, "row": {"type": "integer"}, "column": {"type": "string"}, "label": {"type": "string"}},
      "required": ["id", "query", "row", "column", "label"]}},
    "computed": {"type": "array", "items": {"type": "object", "additionalProperties": false,
      "properties": {"id": {"type": "string"}, "fn": {"type": "string", "enum": ["difference", "percent_change", "ratio", "sum"]},
        "of": {"type": "array", "items": {"type": "string"}}, "label": {"type": "string"}},
      "required": ["id", "fn", "of", "label"]}},
    "inferences": {"type": "array", "items": {"type": "object", "additionalProperties": false,
      "properties": {"text": {"type": "string"}, "basis": {"type": "array", "items": {"type": "string"}}}, "required": ["text", "basis"]}},
    "question": {"type": "string"},
    "options": {"type": "array", "items": {"type": "string"}}
  },
  "required": ["kind", "calls", "facts", "computed", "inferences", "question", "options"]
}`)

type wireCall struct {
	Tool      string `json:"tool"`
	Arguments string `json:"arguments"`
}

type wireFact struct {
	ID     string `json:"id"`
	Query  string `json:"query"`
	Row    *int   `json:"row"`
	Column string `json:"column"`
	Label  string `json:"label"`
}

type wireComputed struct {
	ID    string   `json:"id"`
	Fn    string   `json:"fn"`
	Of    []string `json:"of"`
	Label string   `json:"label"`
}

type wireInference struct {
	Text  string   `json:"text"`
	Basis []string `json:"basis"`
}

type envelope struct {
	kind       string
	calls      []wireCall
	facts      []wireFact
	computed   []wireComputed
	inferences []wireInference
	question   string
	options    []string
}

// parseEnvelope is strict. Its error text goes back to the model.
func parseEnvelope(text string) (envelope, error) {
	var w struct {
		Kind       *string          `json:"kind"`
		Calls      *[]wireCall      `json:"calls"`
		Facts      *[]wireFact      `json:"facts"`
		Computed   *[]wireComputed  `json:"computed"`
		Inferences *[]wireInference `json:"inferences"`
		Question   *string          `json:"question"`
		Options    *[]string        `json:"options"`
	}
	if err := intent.DecodeEnvelope(text, &w); err != nil {
		return envelope{}, err
	}
	if w.Kind == nil || w.Calls == nil || w.Facts == nil || w.Computed == nil || w.Inferences == nil || w.Question == nil || w.Options == nil {
		return envelope{}, errors.New(`envelope must have the keys "kind", "calls", "facts", "computed", "inferences", "question" and "options"`)
	}
	e := envelope{kind: *w.Kind}
	switch e.kind {
	case kindTools:
		if n := len(*w.Calls); n < 1 || n > maxCallsPerStep {
			return envelope{}, fmt.Errorf(`kind "tools" needs 1-%d "calls"`, maxCallsPerStep)
		}
		e.calls = *w.Calls
	case kindAnswer:
		if n := len(*w.Facts); n < 1 || n > maxFacts || len(*w.Computed) > maxFacts || len(*w.Inferences) > maxInferences {
			return envelope{}, fmt.Errorf(`kind "answer" needs 1-%d "facts", and at most %d "computed" and %d "inferences"`, maxFacts, maxFacts, maxInferences)
		}
		e.facts, e.computed, e.inferences = *w.Facts, *w.Computed, *w.Inferences
	case kindClarification:
		e.question, e.options = strings.TrimSpace(*w.Question), []string{}
		if err := checkLine("question", e.question, maxClarify); err != nil {
			return envelope{}, err
		}
		if len(*w.Options) > maxOptions {
			return envelope{}, fmt.Errorf(`"options" has more than %d items`, maxOptions)
		}
		for _, o := range *w.Options {
			if err := checkLine("options", o, maxOption); err != nil {
				return envelope{}, err
			}
			e.options = append(e.options, strings.TrimSpace(o))
		}
	case kindUnsupported:
	default:
		return envelope{}, errors.New(`"kind" must be "tools", "answer", "clarification" or "unsupported"`)
	}
	return e, nil
}

func checkLine(name, s string, limit int) error {
	if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > limit || !intent.Printable(s) {
		return fmt.Errorf("%s must be 1-%d printable characters", name, limit)
	}
	return nil
}

// Answer keeps what was observed apart from what the model concludes.
type Answer struct {
	Facts      []Fact      `json:"facts"`
	Computed   []Computed  `json:"computed"`
	Inferences []Inference `json:"inferences"`
}

// Fact is a value of a row. The model chose it and wrote Label; everything
// else is the gateway's.
type Fact struct {
	ID       string          `json:"id"`
	Label    string          `json:"label"`
	Value    json.RawMessage `json:"value"`
	Category schema.Category `json:"category"`
	Query    string          `json:"query"`
	Step     int             `json:"step"`
	PlanID   string          `json:"plan_id"`
	Row      int             `json:"row"`
	Column   string          `json:"column"`
}

// Functions of a Computed.
const (
	fnDifference    = "difference"
	fnPercentChange = "percent_change"
	fnRatio         = "ratio"
	fnSum           = "sum"
)

// Computed is calculated by the gateway from facts and earlier results.
// Value is a decimal, rounded to 4 places if it has no short exact form,
// and nil if an operand is NULL or the divisor is 0.
type Computed struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Fn    string   `json:"fn"`
	Of    []string `json:"of"`
	Value *string  `json:"value"`
}

// Results of checking an Inference.
const (
	CheckSupported   = "supported"   // each number was found
	CheckUnsupported = "unsupported" // at least one was not
	CheckNoNumbers   = "no_numbers"  // nothing that could be checked
)

// Inference is a sentence of the model.
type Inference struct {
	Text    string        `json:"text"`
	Basis   []string      `json:"basis"`
	Check   string        `json:"check"`
	Numbers []NumberCheck `json:"numbers"`
}

// Statuses of a NumberCheck.
const (
	NumberObserved    = "observed" // the value of a fact in the basis
	NumberComputed    = "computed" // the value of a computed in the basis
	NumberGiven       = "given"    // from the user's question, or a date the query was restricted to
	NumberUnsupported = "unsupported"
)

// NumberCheck is one number of an Inference and where it comes from.
type NumberCheck struct {
	Text   string `json:"text"`
	Status string `json:"status"`
	Ref    string `json:"ref,omitempty"`
}

// operand is a value inferences and computations can refer to.
type operand struct {
	value    *big.Rat // nil for NULL, NaN and values that are no numbers
	numeric  bool
	fn       string // "" for a fact
	date     string // text of a date or timestamp
	computed bool
	dates    []string // dates the fact's query was restricted to
}

// answer checks e against the rows that were kept.
func (r *run) answer(e envelope) (*Answer, error) {
	a := &Answer{Facts: []Fact{}, Computed: []Computed{}, Inferences: []Inference{}}
	known := map[string]operand{}
	add := func(prefix, id, label string, op operand) error {
		if !idPattern.MatchString(id) || id[:1] != prefix {
			return fmt.Errorf("id %q must be %s and a number from 1, like %s1", truncate(id, 20), prefix, prefix)
		}
		if _, dup := known[id]; dup {
			return fmt.Errorf("id %q is used twice", id)
		}
		if err := checkLine("label of "+id, label, maxLabel); err != nil {
			return err
		}
		// A label stands next to an observed value and must not state another.
		for _, n := range checkNumbers(label, r.question, op.dates, nil, nil) {
			if n.Status == NumberUnsupported {
				return fmt.Errorf("the label of %s contains the number %q; labels only name what the value is", id, n.Text)
			}
		}
		known[id] = op
		return nil
	}
	for _, f := range e.facts {
		fact, op, err := r.fact(f)
		if err != nil {
			return nil, err
		}
		if err := add("f", f.ID, f.Label, op); err != nil {
			return nil, err
		}
		a.Facts = append(a.Facts, fact)
	}
	for _, c := range e.computed {
		v, dates, err := compute(c, known)
		if err != nil {
			return nil, err
		}
		if err := add("c", c.ID, c.Label, operand{value: v, numeric: true, fn: c.Fn, computed: true, dates: dates}); err != nil {
			return nil, err
		}
		a.Computed = append(a.Computed, Computed{ID: c.ID, Label: c.Label, Fn: c.Fn, Of: c.Of, Value: decimal(v)})
	}
	for i, inf := range e.inferences {
		if err := checkLine(fmt.Sprintf("text of inference %d", i+1), inf.Text, maxInferenceText); err != nil {
			return nil, err
		}
		out := Inference{Text: inf.Text, Basis: inf.Basis, Check: CheckNoNumbers}
		if out.Basis == nil {
			out.Basis = []string{}
		}
		var dates []string
		for _, id := range out.Basis {
			op, ok := known[id]
			if !ok {
				return nil, fmt.Errorf("inference %d refers to %q, which is not in the answer", i+1, truncate(id, 20))
			}
			dates = append(dates, op.dates...)
		}
		out.Numbers = checkNumbers(inf.Text, r.question, dates, out.Basis, known)
		for _, n := range out.Numbers {
			if n.Status == NumberUnsupported {
				out.Check = CheckUnsupported
				break
			}
			out.Check = CheckSupported
		}
		a.Inferences = append(a.Inferences, out)
	}
	return a, nil
}

var idPattern = regexp.MustCompile(`^[fc][1-9][0-9]{0,2}$`)

// fact looks up the cell the model points at.
func (r *run) fact(f wireFact) (Fact, operand, error) {
	for i := range r.out.Queries {
		q := &r.out.Queries[i]
		if q.ID != f.Query {
			continue
		}
		if f.Row == nil || *f.Row < 0 || *f.Row >= len(q.Result.Rows) {
			return Fact{}, operand{}, fmt.Errorf("fact %q: %s has %d rows, numbered from 0", truncate(f.ID, 20), q.ID, len(q.Result.Rows))
		}
		var cells []json.RawMessage
		if err := json.Unmarshal(q.Result.Rows[*f.Row], &cells); err != nil {
			return Fact{}, operand{}, err
		}
		for j, col := range q.Result.Columns {
			if col.Name != f.Column || j >= len(cells) {
				continue
			}
			op := operand{dates: dateParameters(q.Query)}
			text := string(cells[j])
			var s string
			if json.Unmarshal(cells[j], &s) == nil && text != "null" {
				text = s
			}
			switch {
			case col.Array:
			case col.Category == schema.CategoryInteger, col.Category == schema.CategoryDecimal, col.Category == schema.CategoryFloat:
				op.numeric = true
				if plainNumber.MatchString(text) { // not NULL, NaN or Infinity
					op.value, _ = new(big.Rat).SetString(text)
				}
			case strings.HasPrefix(string(col.Category), "timestamp"), col.Category == schema.CategoryDate:
				op.date = text
			}
			return Fact{ID: f.ID, Label: f.Label, Value: cells[j], Category: col.Category, Query: q.ID, Step: q.Step,
				PlanID: q.PlanID, Row: *f.Row, Column: col.Name}, op, nil
		}
		return Fact{}, operand{}, fmt.Errorf("fact %q: %s has no column %q", truncate(f.ID, 20), q.ID, truncate(f.Column, 64))
	}
	return Fact{}, operand{}, fmt.Errorf("fact %q: there is no query %q", truncate(f.ID, 20), truncate(f.Query, 20))
}

// plainNumber bounds the exponent: a larger one makes a huge big.Rat.
var plainNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

// compute calculates c. A nil result has no value.
func compute(c wireComputed, known map[string]operand) (*big.Rat, []string, error) {
	switch c.Fn {
	case fnDifference, fnPercentChange, fnRatio:
		if len(c.Of) != 2 {
			return nil, nil, fmt.Errorf("computed %q: %s takes two values", truncate(c.ID, 20), c.Fn)
		}
	case fnSum:
		if len(c.Of) < 2 || len(c.Of) > maxFacts {
			return nil, nil, fmt.Errorf("computed %q: sum takes 2-%d values", truncate(c.ID, 20), maxFacts)
		}
	default:
		return nil, nil, fmt.Errorf(`computed %q: "fn" must be difference, percent_change, ratio or sum`, truncate(c.ID, 20))
	}
	var vs []*big.Rat
	var dates []string
	missing := false
	for _, id := range c.Of {
		op, ok := known[id]
		if !ok {
			return nil, nil, fmt.Errorf("computed %q refers to %q, which is no fact or earlier computed value", truncate(c.ID, 20), truncate(id, 20))
		}
		if !op.numeric {
			return nil, nil, fmt.Errorf("computed %q: the column of %s has no numbers", truncate(c.ID, 20), id)
		}
		missing = missing || op.value == nil
		vs, dates = append(vs, op.value), append(dates, op.dates...)
	}
	if missing {
		return nil, dates, nil
	}
	out := new(big.Rat)
	switch c.Fn {
	case fnSum:
		for _, v := range vs {
			out.Add(out, v)
		}
		return out, dates, nil
	case fnDifference:
		return out.Sub(vs[1], vs[0]), dates, nil
	}
	if vs[0].Sign() == 0 {
		return nil, dates, nil
	}
	if c.Fn == fnRatio {
		return out.Quo(vs[1], vs[0]), dates, nil
	}
	out.Sub(vs[1], vs[0])
	out.Quo(out, new(big.Rat).Abs(vs[0]))
	return out.Mul(out, big.NewRat(100, 1)), dates, nil
}

func decimal(v *big.Rat) *string {
	if v == nil {
		return nil
	}
	places, exact := v.FloatPrec()
	if !exact || places > 10 {
		places = 4
	}
	s := v.FloatString(places)
	return &s
}

// dateParameters lists the dates among q's parameters.
func dateParameters(q *query.CompiledQuery) []string {
	var out []string
	if q == nil {
		return nil
	}
	for _, p := range q.Parameters {
		if s := fmt.Sprint(p.Value); datePattern.MatchString(s) {
			out = append(out, s)
		}
	}
	return out
}

var (
	datePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}`)
	// references are not numbers: quarters, halves and IDs of the answer.
	references = regexp.MustCompile(`\b[QHfcq][1-9][0-9]{0,2}\b`)
	numbers    = regexp.MustCompile(`(\d{4}-\d{2}(?:-\d{2})?)|(\d{1,3}(?:,\d{3})+(?:\.\d+)?|\d*\.\d+|\d+)(?:\s?(%|percent\b|per cent\b|[kKMm]\b|bn\b|thousand\b|million\b|billion\b))?`)
	year       = regexp.MustCompile(`^(19|20)\d\d$`)
	scales     = map[string]int64{"k": 1e3, "thousand": 1e3, "m": 1e6, "million": 1e6, "bn": 1e9, "billion": 1e9}
)

// checkNumbers finds the numbers of text and looks for each in the values of
// basis, in question and in dates. It compares sizes, not signs ("fell by
// 120"), after rounding to the places text has. It does not understand the
// sentence around a number, nor numbers in words.
func checkNumbers(text, question string, dates, basis []string, known map[string]operand) []NumberCheck {
	out := []NumberCheck{}
	for _, c := range text {
		if c > unicode.MaxASCII && unicode.IsNumber(c) { // ½, ², digits of other scripts
			out = append(out, NumberCheck{Text: string(c), Status: NumberUnsupported})
		}
	}
	asked := map[string]bool{}
	for _, m := range numbers.FindAllStringSubmatch(references.ReplaceAllString(question, " "), -1) {
		asked[m[0]] = true
	}
	for _, m := range numbers.FindAllStringSubmatch(references.ReplaceAllString(text, " "), -1) {
		n := NumberCheck{Text: m[0], Status: NumberUnsupported}
		isDate := m[1] != "" || year.MatchString(m[0])
		for _, id := range basis {
			op := known[id]
			if isDate && op.date != "" && strings.HasPrefix(op.date, m[0]) || m[1] == "" && matches(m[2], m[3], op) {
				n.Status, n.Ref = NumberObserved, id
				if op.computed {
					n.Status = NumberComputed
				}
				break
			}
		}
		if n.Status == NumberUnsupported {
			given := asked[m[0]]
			for _, d := range dates {
				given = given || isDate && strings.HasPrefix(d, m[0])
			}
			if given {
				n.Status = NumberGiven
			}
		}
		out = append(out, n)
	}
	return out
}

func matches(digits, unit string, op operand) bool {
	if op.value == nil {
		return false
	}
	digits = strings.ReplaceAll(digits, ",", "")
	said, ok := new(big.Rat).SetString(digits)
	if !ok {
		return false
	}
	is := new(big.Rat).Abs(op.value)
	unit = strings.ToLower(unit)
	percent := unit == "%" || strings.HasPrefix(unit, "per")
	switch {
	case percent && op.fn == fnRatio:
		is.Mul(is, big.NewRat(100, 1))
	case percent != (op.fn == fnPercentChange):
		return false
	}
	// Half a unit of the last place.
	_, frac, _ := strings.Cut(digits, ".")
	tolerance := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(len(frac))), nil))
	tolerance.Mul(tolerance, big.NewRat(1, 2))
	if s := scales[unit]; s > 0 {
		said.Mul(said, big.NewRat(s, 1))
		tolerance.Mul(tolerance, big.NewRat(s, 1))
	}
	diff := said.Sub(said, is)
	return diff.Abs(diff).Cmp(tolerance) <= 0
}
