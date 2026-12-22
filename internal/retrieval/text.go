package retrieval

import (
	"slices"
	"strings"
	"unicode"
)

// words splits text into words at every non-alphanumeric rune and at
// lower-to-upper case changes, so "total_amount", "totalAmount" and "total
// amount" are the same words. Case is kept.
func words(s string) []string {
	var out []string
	start := -1
	r := []rune(s)
	for i := 0; i <= len(r); i++ {
		in := i < len(r) && (unicode.IsLetter(r[i]) || unicode.IsDigit(r[i]) || unicode.IsMark(r[i]))
		if start >= 0 && (!in || unicode.IsUpper(r[i]) && unicode.IsLower(r[i-1])) {
			out = append(out, string(r[start:i]))
			start = -1
		}
		if in && start < 0 {
			start = i
		}
	}
	return out
}

// tokens returns the normalized (lower-cased, stemmed) words of s.
func tokens(s string) []string {
	ws := words(s)
	for i, w := range ws {
		ws[i] = stem(strings.ToLower(w))
	}
	return ws
}

// stem strips common English inflections. It only has to map a question
// word and a schema word to the same string, not to a real word.
func stem(w string) string {
	if len(w) <= 3 {
		return w
	}
	cut := func(suffix string, minStem int) bool {
		if strings.HasSuffix(w, suffix) && len(w)-len(suffix) >= minStem {
			w = w[:len(w)-len(suffix)]
			return true
		}
		return false
	}
	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 4:
		w = w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"), strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"), strings.HasSuffix(w, "shes"):
		w = w[:len(w)-2]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		w = w[:len(w)-1]
	}
	_ = cut("ing", 3) || cut("ed", 3)
	// shipped/ship, cancelled/canceled, billing/bill
	if n := len(w); n > 3 && w[n-1] == w[n-2] && w[n-1] < 0x80 && !strings.ContainsRune("aeiou", rune(w[n-1])) {
		w = w[:n-1]
	}
	if len(w) > 4 && strings.HasSuffix(w, "e") { // price/pricing, close/closed
		w = w[:len(w)-1]
	}
	return w
}

// stopwords (stemmed) carry no meaning for retrieval. They still count
// inside multi-word phrases ("out of stock").
var stopwords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an the of for in on at to by with from into and or not is are was were be been do does did
	  have has had will would can could should show list me my mine give get find see tell display want need all any each per every
	  what which who whom whose how many much long when where why that this these those their them they there it its as i we us our
	  you your he she his her please than then so if up out over yet still last next most more less`) {
		m[stem(w)] = true
	}
	return m
}()

func content(ts []string) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		if !stopwords[t] {
			out = append(out, t)
		}
	}
	return out
}

// root is stem without the ending of someone who does it, so that "approved"
// and "approver" are the same. Only for comparing a question with the words
// of one key: for searching it would confuse too much.
func root(stemmed string) string {
	for _, suffix := range []string{"er", "or"} {
		if s, ok := strings.CutSuffix(stemmed, suffix); ok && len(s) > 3 {
			return stem(s)
		}
	}
	return stemmed
}

func roots(ts []string) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = root(t)
	}
	return out
}

// calendar words are capitalized without being names.
var calendar = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`january february march april may june july august september october november december
	  jan feb mar apr jun jul aug sep sept oct nov dec monday tuesday wednesday thursday friday saturday sunday mon tue wed thu fri sat sun
	  christmas easter`) {
		m[w] = true
	}
	return m
}()

// namesSomething reports whether question has a capitalized word that does
// not start a sentence, is no date and occurs nowhere in the schema. It
// misses names written in lower case, and takes any capitalized noun for a
// name, so it may only be used where both mistakes are harmless.
func namesSomething(question string, chunks []chunk) bool {
	start := true
	for _, f := range strings.Fields(question) {
		w := strings.TrimFunc(f, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		w, _, _ = strings.Cut(strings.ReplaceAll(w, "’", "'"), "'") // Souza's
		first := start
		start = strings.ContainsAny(f[len(f)-1:], ".!?:")
		r := []rune(w)
		if first || len(r) < 2 || !unicode.IsUpper(r[0]) || !unicode.IsLower(r[1]) {
			continue
		}
		w = strings.ToLower(w)
		if !calendar[w] && !stopwords[stem(w)] && !slices.ContainsFunc(chunks, func(c chunk) bool {
			return strings.Contains(strings.ToLower(c.text), w)
		}) {
			return true
		}
	}
	return false
}

// windows splits text into overlapping windows of at most size words, so a
// phrase cut by one window's edge is whole in the next one.
func windows(text string, size, overlap int) []string {
	ws := strings.Fields(text)
	if len(ws) == 0 {
		return nil
	}
	var out []string
	for i := 0; ; i += size - overlap {
		end := min(i+size, len(ws))
		out = append(out, strings.Join(ws[i:end], " "))
		if end == len(ws) {
			return out
		}
	}
}
