package retrieval

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// BM25 parameters and field weights.
const (
	bm25K1        = 1.2
	bm25B         = 0.5 // chunks are short; length matters less than in documents
	weightName    = 3.0
	weightAlias   = 3.0
	weightBody    = 1.0
	weightContext = 0.75
	maxPhrase     = 8 // words
	shortValue    = 3 // runes; such values must match case-sensitively
)

// lexicalRank ranks chunks against the question with BM25 over weighted
// fields. Only chunks sharing at least one meaningful word are returned.
func lexicalRank(chunks []chunk, question []string, k int) []int {
	query := map[string]bool{}
	for _, t := range content(question) {
		query[t] = true
	}
	if len(query) == 0 {
		return nil
	}
	type doc struct {
		tf     map[string]float64
		length float64
	}
	docs := make([]doc, len(chunks))
	df := map[string]int{}
	var total float64
	for i := range chunks {
		c := &chunks[i]
		d := doc{}
		field := func(s string, w float64) {
			for _, t := range content(tokens(s)) {
				d.length += w
				if query[t] {
					if d.tf == nil {
						d.tf = map[string]float64{}
					}
					d.tf[t] += w
				}
			}
		}
		field(c.names, weightName)
		for _, a := range c.aliases {
			field(a, weightAlias)
		}
		field(c.body, weightBody)
		field(c.context, weightContext)
		for t := range d.tf {
			df[t]++
		}
		total += d.length
		docs[i] = d
	}
	avg := total / float64(len(chunks))
	type scored struct {
		i int
		s float64
	}
	var hits []scored
	for i, d := range docs {
		var s float64
		for t, tf := range d.tf {
			idf := math.Log(1 + (float64(len(docs))-float64(df[t])+0.5)/(float64(df[t])+0.5))
			s += idf * tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*d.length/avg))
		}
		if s > 0 {
			hits = append(hits, scored{i, s})
		}
	}
	slices.SortFunc(hits, func(a, b scored) int { return cmp.Or(cmp.Compare(b.s, a.s), cmp.Compare(a.i, b.i)) })
	out := make([]int, 0, min(k, len(hits)))
	for _, h := range hits[:min(k, len(hits))] {
		out = append(out, h.i)
	}
	return out
}

// Match kinds of a vocabulary hit.
const (
	MatchValue   = "value"   // the question contains the value itself
	MatchAlias   = "alias"   // the question contains a registered alias
	MatchSimilar = "similar" // ranked by similarity only
)

// exactMatch is a chunk whose name, synonym, value or alias appears
// verbatim (after normalization) in the question. words is the phrase length.
type exactMatch struct {
	i, words int
	match    string
}

// exactMatches finds whole-phrase matches, longest phrase first.
func exactMatches(chunks []chunk, question string) []exactMatch {
	raw := words(question)
	qt := tokens(question)
	phrases := map[string]bool{}
	for i := range qt {
		for n := 1; n <= maxPhrase && i+n <= len(qt); n++ {
			phrases[strings.Join(qt[i:i+n], " ")] = true
		}
	}
	find := func(s string) int {
		t := tokens(s)
		if len(t) == 0 || len(t) > maxPhrase || len(content(t)) == 0 || !phrases[strings.Join(t, " ")] {
			return 0
		}
		return len(t)
	}
	var out []exactMatch
	for i := range chunks {
		c := &chunks[i]
		best, match := 0, ""
		switch {
		case c.kind == chunkValue && utf8.RuneCountInString(c.names) <= shortValue:
			// Codes like "US" or "IN" collide with ordinary words.
			if slices.Contains(raw, c.names) {
				best, match = 1, MatchValue
			}
		case c.kind == chunkColumn && len(words(c.names)) < 2:
			// "name", "status" or "id" alone says nothing about which table.
		default:
			if best = find(c.names); best > 0 {
				match = MatchValue
			}
		}
		for _, a := range c.aliases {
			if n := find(a); n > best {
				best, match = n, MatchAlias
			}
		}
		if best > 0 {
			out = append(out, exactMatch{i, best, match})
		}
	}
	slices.SortStableFunc(out, func(a, b exactMatch) int { return cmp.Compare(b.words, a.words) })
	return out
}
