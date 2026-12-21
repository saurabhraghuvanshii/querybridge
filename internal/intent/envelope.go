package intent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Envelope kinds.
const (
	KindQuery         = "query"
	KindClarification = "clarification"
	KindUnsupported   = "unsupported"
)

// Envelope limits.
const (
	maxEnvelopeBytes     = 96 << 10
	maxClarifyChars      = 300
	maxOptions           = 10
	maxOptionChars       = 100
	maxUnsupportedReason = 300
)

// envelope is the model's answer.
type envelope struct {
	Kind     string
	IR       string
	Question string
	Options  []string
}

// wireEnvelope uses pointers so missing keys can be told from empty ones.
type wireEnvelope struct {
	Kind     *string   `json:"kind"`
	IR       *string   `json:"ir"`
	Question *string   `json:"question"`
	Options  *[]string `json:"options"`
	Reason   *string   `json:"reason"`
}

// parseEnvelope parses model text strictly: exactly one JSON object with
// exactly the five envelope keys, no surrounding prose or code fences, and
// the fields each kind requires. The error text is sent back to the model
// on repair, so it only describes the text the model wrote.
func parseEnvelope(text string) (envelope, error) {
	var w wireEnvelope
	if err := DecodeEnvelope(text, &w); err != nil {
		return envelope{}, err
	}
	if w.Kind == nil || w.IR == nil || w.Question == nil || w.Options == nil || w.Reason == nil {
		return envelope{}, errors.New(`envelope must have the keys "kind", "ir", "question", "options" and "reason"`)
	}
	e := envelope{Kind: *w.Kind, IR: strings.TrimSpace(*w.IR), Question: strings.TrimSpace(*w.Question), Options: *w.Options}
	switch e.Kind {
	case KindQuery:
		if e.IR == "" {
			return envelope{}, errors.New(`kind "query" needs the IR document in "ir"`)
		}
		e.Question, e.Options = "", nil
	case KindClarification:
		if e.Question == "" || utf8.RuneCountInString(e.Question) > maxClarifyChars || !Printable(e.Question) {
			return envelope{}, fmt.Errorf(`kind "clarification" needs a "question" of 1-%d printable characters`, maxClarifyChars)
		}
		if len(e.Options) > maxOptions {
			return envelope{}, fmt.Errorf(`"options" has more than %d items`, maxOptions)
		}
		opts := make([]string, 0, len(e.Options))
		for _, o := range e.Options {
			o = strings.TrimSpace(o)
			if o == "" || utf8.RuneCountInString(o) > maxOptionChars || !Printable(o) {
				return envelope{}, fmt.Errorf(`each option must be 1-%d printable characters`, maxOptionChars)
			}
			opts = append(opts, o)
		}
		e.IR, e.Options = "", opts
	case KindUnsupported:
		// The reason is model text; it is bounded but never returned to the
		// caller or logged (it could echo the question).
		if utf8.RuneCountInString(*w.Reason) > maxUnsupportedReason {
			return envelope{}, fmt.Errorf(`"reason" is longer than %d characters`, maxUnsupportedReason)
		}
		e.IR, e.Question, e.Options = "", "", nil
	default:
		return envelope{}, errors.New(`"kind" must be "query", "clarification" or "unsupported"`)
	}
	return e, nil
}

// DecodeEnvelope decodes a model's answer into dst: one JSON object without
// unknown or repeated keys and nothing around it. dst has pointers, so that
// the caller can tell missing keys.
func DecodeEnvelope(text string, dst any) error {
	if len(text) > maxEnvelopeBytes {
		return fmt.Errorf("answer is larger than %d bytes", maxEnvelopeBytes)
	}
	if !utf8.ValidString(text) {
		return errors.New("answer is not valid UTF-8")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("answer is not a single JSON envelope object: %s", jsonProblem(err))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("answer has text after the JSON envelope object")
	}
	if dup := duplicateKey(text); dup != "" {
		return fmt.Errorf("envelope key %q appears more than once", dup)
	}
	return nil
}

// Printable reports whether s has no control or invisible characters.
func Printable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) && r != ' ' {
			return false
		}
	}
	return true
}

// jsonProblem describes a decode error without echoing large input.
func jsonProblem(err error) string {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("invalid JSON at byte %d", se.Offset)
	case errors.As(err, &te):
		return fmt.Sprintf("%q has the wrong JSON type", te.Field)
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		return strings.TrimPrefix(err.Error(), "json: ")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the JSON ends early"
	}
	return "invalid JSON"
}

// duplicateKey returns a top-level key that occurs twice in the envelope
// object ("" if none). encoding/json keeps the last value silently, which
// would let a model hide one answer behind another.
func duplicateKey(text string) string {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return ""
		}
		k, _ := t.(string)
		if seen[k] {
			return k
		}
		seen[k] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return ""
		}
	}
	return ""
}
