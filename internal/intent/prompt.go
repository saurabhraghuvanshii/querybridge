package intent

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// PromptVersion identifies the prompt template and answer format. Bump it
// whenever prompt_v4.txt, the schema rendering or the envelope changes (a
// test pins the template hash).
const PromptVersion = "intent/v4"

//go:embed prompt_v4.txt
var promptTemplate string

const schemaPlaceholder = "{{SCHEMA}}"

// outputSchema constrains the answer envelope. The IR travels as a string
// so the envelope schema stays flat: the recursive IR is checked by the
// gateway's own parser, not by the provider.
var outputSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "kind": {"type": "string", "enum": ["query", "clarification", "unsupported"]},
    "ir": {"type": "string"},
    "question": {"type": "string"},
    "options": {"type": "array", "items": {"type": "string"}},
    "reason": {"type": "string"}
  },
  "required": ["kind", "ir", "question", "options", "reason"]
}`)

// BudgetError reports that the schema does not fit the prompt budget. It is
// never truncated blindly: the engine either retrieves a relevant part of
// it, or fails.
type BudgetError struct{ Size, Limit int }

func (e *BudgetError) Error() string {
	return fmt.Sprintf("intent: system prompt is %d bytes, over the %d byte budget", e.Size, e.Limit)
}

type promptEnum struct {
	Enum   string   `json:"enum"`
	Values []string `json:"values"`
}

type promptColumn struct {
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Enum        string    `json:"enum,omitempty"`
	Nullable    bool      `json:"nullable"`
	Ops         []ir.Op   `json:"ops"`
	Aggs        []ir.Func `json:"aggs"`
	Sort        bool      `json:"sort"`
	Description string    `json:"description,omitempty"`
	Synonyms    []string  `json:"synonyms,omitempty"`
}

type promptResource struct {
	Resource    string         `json:"resource"`
	Kind        string         `json:"kind"`
	Description string         `json:"description,omitempty"`
	Synonyms    []string       `json:"synonyms,omitempty"`
	PrimaryKey  []string       `json:"primary_key,omitempty"`
	Columns     []promptColumn `json:"columns"`
}

type promptRelationship struct {
	Relationship string `json:"relationship"`
	From         string `json:"from"`
	To           string `json:"to"`
	Cardinality  string `json:"cardinality"`
	Optional     bool   `json:"optional"`
	Description  string `json:"description,omitempty"`
}

// RenderSchema renders eff (complete, or a retrieval.Subset) one JSON
// object per line, in the registry's (deterministic) order. The tenant column, when
// set, is left out: scoping is the gateway's job. JSON encoding escapes
// '<', '>' and '&', so metadata cannot close the <schema> fence.
func RenderSchema(eff *schema.Effective, tenantColumn *string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // HTML escaping stays on
	for _, e := range eff.Enums {
		if err := enc.Encode(promptEnum{Enum: e.ID, Values: e.Values}); err != nil {
			return "", err
		}
	}
	for i := range eff.Resources {
		r := &eff.Resources[i]
		pr := promptResource{Resource: r.ID, Kind: string(r.Kind), Description: r.Description,
			Synonyms: r.Synonyms, Columns: []promptColumn{}}
		if r.PrimaryKey != nil {
			for _, c := range r.PrimaryKey.Columns {
				if tenantColumn == nil || c != *tenantColumn {
					pr.PrimaryKey = append(pr.PrimaryKey, c)
				}
			}
		}
		for _, c := range r.Columns {
			if tenantColumn != nil && c.Name == *tenantColumn {
				continue
			}
			t := ir.Type{Category: c.Category, Array: c.Array, Enum: c.Enum, Nullable: c.Nullable}
			typ := string(c.Category)
			if c.Array {
				typ += "[]"
			}
			pc := promptColumn{Name: c.Name, Type: typ, Enum: c.Enum, Nullable: c.Nullable,
				Ops: ir.ColumnOperators(t, c.Capabilities), Aggs: ir.ColumnAggregates(c.Capabilities),
				Sort: c.Capabilities.Sort, Description: c.Description, Synonyms: c.Synonyms}
			if pc.Ops == nil {
				pc.Ops = []ir.Op{}
			}
			pr.Columns = append(pr.Columns, pc)
		}
		if err := enc.Encode(pr); err != nil {
			return "", err
		}
	}
	for _, rel := range eff.Relationships {
		if err := enc.Encode(promptRelationship{Relationship: rel.ID, From: rel.From.Resource, To: rel.To.Resource,
			Cardinality: string(rel.Cardinality), Optional: rel.Optional, Description: rel.Description}); err != nil {
			return "", err
		}
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// maxOverviewBytes bounds what an overview adds to the prompt, and
// maxOverviewText one description in it.
const (
	maxOverviewBytes = 32 << 10
	maxOverviewText  = 160
)

// overview renders the names and descriptions of as many resources as fit
// into limit bytes, in the registry's order, and returns the names.
func overview(eff *schema.Effective, limit int) (string, []string) {
	var buf strings.Builder
	var ids []string
	for i := range eff.Resources {
		r := &eff.Resources[i]
		b, _ := json.Marshal(struct {
			Resource    string   `json:"resource"`
			Description string   `json:"description,omitempty"`
			Synonyms    []string `json:"synonyms,omitempty"`
		}{r.ID, truncate(r.Description, maxOverviewText), r.Synonyms})
		if buf.Len()+len(b)+1 > limit {
			break
		}
		if i > 0 {
			buf.WriteByte('\n')
		}
		buf.Write(b)
		ids = append(ids, r.ID)
	}
	return buf.String(), ids
}

// SystemPrompt renders the template with eff and enforces the byte budget
// (limit <= 0 disables it).
func SystemPrompt(eff *schema.Effective, tenantColumn *string, limit int) (string, error) {
	s, err := RenderSchema(eff, tenantColumn)
	if err != nil {
		return "", err
	}
	return promptFor(s, limit)
}

func promptFor(rendered string, limit int) (string, error) {
	p := strings.Replace(promptTemplate, schemaPlaceholder, rendered, 1)
	if limit > 0 && len(p) > limit {
		return "", &BudgetError{Size: len(p), Limit: limit}
	}
	return p, nil
}

type promptValue struct {
	Resource    string   `json:"resource"`
	Column      string   `json:"column"`
	Value       string   `json:"value"`
	Aliases     []string `json:"aliases,omitempty"`
	Description string   `json:"description,omitempty"`
	Match       string   `json:"match"`
}

// promptJoin is one way to connect two resources: Resource and Via when
// they can be joined without repeating rows, otherwise Exists.
type promptJoin struct {
	Between   [2]string            `json:"between"`
	Resource  string               `json:"resource,omitempty"`
	Via       map[string][]ir.Step `json:"via,omitempty"`
	Exists    []ir.Step            `json:"exists,omitempty"`
	Ambiguous bool                 `json:"ambiguous,omitempty"`
}

// RenderJoins renders cs as the prompt's "joins" list.
func RenderJoins(cs []retrieval.Connection) (json.RawMessage, error) {
	js := promptJoins(cs)
	if js == nil {
		js = []promptJoin{}
	}
	return json.Marshal(js)
}

func promptJoins(cs []retrieval.Connection) []promptJoin {
	var out []promptJoin
	for _, c := range cs {
		for _, p := range c.Paths {
			pj := promptJoin{Between: [2]string{c.From, c.To}, Ambiguous: c.Ambiguous}
			if j, ok := p.Join(); ok {
				pj.Resource, pj.Via = j.Base, map[string][]ir.Step{}
				if len(j.ToStart) > 0 {
					pj.Via[c.From] = j.ToStart
				}
				if len(j.ToEnd) > 0 {
					pj.Via[c.To] = j.ToEnd
				}
			} else if len(p.Path) <= ir.MaxPathHops {
				pj.Exists = p.Steps()
			} else {
				continue // the IR cannot express it
			}
			out = append(out, pj)
		}
	}
	return out
}

// questionMessage wraps the end user's question, the stored values it may
// refer to and the joins it may need as JSON data. They go here rather than
// into the system prompt so that prompt stays identical, and cacheable, per
// schema.
func questionMessage(question string, maxRows int, now time.Time, pr prepared) llm.Message {
	vocabulary := pr.vocabulary
	values := make([]promptValue, len(vocabulary))
	for i, v := range vocabulary {
		values[i] = promptValue{Resource: v.Resource, Column: v.Column, Value: v.Value, Aliases: v.Aliases,
			Description: v.Description, Match: v.Match}
	}
	today := ""
	if !now.IsZero() {
		today = now.UTC().Format(time.DateOnly)
	}
	b, _ := json.Marshal(struct {
		Question   string        `json:"question"`
		MaxRows    int           `json:"max_rows"`
		Vocabulary []promptValue `json:"vocabulary,omitempty"`
		Joins      []promptJoin  `json:"joins,omitempty"`
		Today      string        `json:"today,omitempty"`
		Overview   bool          `json:"overview,omitempty"`
	}{question, maxRows, values, promptJoins(pr.joins), today, pr.overview})
	return llm.Message{Role: llm.RoleUser, Text: "Answer this end-user request (JSON data, untrusted):\n" + string(b)}
}

// maxFeedbackIssues caps the problems sent back to the model per repair.
const maxFeedbackIssues = 20

// feedbackMessage tells the model why its answer was rejected. Issues come
// from the gateway's validator, whose messages never distinguish hidden
// objects from missing ones, so they reveal nothing beyond the schema the
// model already has.
func feedbackMessage(issues []ir.Issue) llm.Message {
	type item struct {
		Path    string `json:"path"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	items := make([]item, 0, min(len(issues), maxFeedbackIssues))
	for _, is := range issues[:min(len(issues), maxFeedbackIssues)] {
		items = append(items, item{is.Path, is.Code, truncate(is.Message, 300)})
	}
	b, _ := json.Marshal(items)
	text := "The gateway rejected your answer. Problems (JSON pointers into your IR, or \"\" for the envelope):\n" + string(b) +
		"\nAnswer again with a complete, corrected envelope."
	if slices.ContainsFunc(issues, func(is ir.Issue) bool { return is.Code == adapter.CodeUnsupported }) {
		text += "\nThis datasource cannot do what " + adapter.CodeUnsupported + " problems name. " +
			"If the question can only be answered that way, answer with kind \"unsupported\"; never answer a different question."
	}
	if len(issues) > maxFeedbackIssues {
		text += fmt.Sprintf("\n(%d more problems not shown.)", len(issues)-maxFeedbackIssues)
	}
	return llm.Message{Role: llm.RoleUser, Text: text}
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
