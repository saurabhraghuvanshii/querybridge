package intent

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzParseEnvelope checks that arbitrary model text never panics and that
// every accepted envelope satisfies the per-kind invariants.
func FuzzParseEnvelope(f *testing.F) {
	for _, s := range []string{
		queryReply(validIR),
		`{"kind":"clarification","ir":"","question":"Which currency?","options":["USD","EUR"],"reason":""}`,
		`{"kind":"unsupported","ir":"","question":"","options":[],"reason":"no"}`,
		`{"kind":"query","ir":"x","question":"","options":[],"reason":"","kind":"clarification"}`,
		"```json\n{}\n```", `{"kind":"query"} trailing`, "", "null", "[]", `{"kind":1}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		e, err := parseEnvelope(text)
		if err != nil {
			return
		}
		switch e.Kind {
		case KindQuery:
			if e.IR == "" || e.Question != "" || e.Options != nil {
				t.Fatalf("bad query envelope %+v", e)
			}
		case KindClarification:
			if e.Question == "" || utf8.RuneCountInString(e.Question) > maxClarifyChars || len(e.Options) > maxOptions || e.IR != "" {
				t.Fatalf("bad clarification %+v", e)
			}
			for _, o := range e.Options {
				if o == "" || o != strings.TrimSpace(o) || utf8.RuneCountInString(o) > maxOptionChars {
					t.Fatalf("bad option %q", o)
				}
			}
		case KindUnsupported:
			if e.IR != "" || e.Question != "" || e.Options != nil {
				t.Fatalf("bad unsupported envelope %+v", e)
			}
		default:
			t.Fatalf("unknown kind accepted: %q", e.Kind)
		}
		if duplicateKey(text) != "" {
			t.Fatalf("envelope with duplicate keys accepted: %q", text)
		}
	})
}
