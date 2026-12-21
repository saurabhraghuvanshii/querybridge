package eval

import (
	"math/big"
	"slices"
	"strings"
)

// Rows is a result in comparable form: numbers, times and text are written
// the same way whatever type the query gave them (see normalize).
type Rows struct {
	Columns []string
	Rows    [][]string
}

// maxAssignments bounds the search for matching columns.
const maxAssignments = 10_000

// Same reports whether got answers the question that gold answers: gold's
// columns occur in got, in any order and under any name, with the same rows
// the same number of times. Further columns in got are allowed; exact is
// true when there are none. The sequence of rows only matters in the gold
// columns named by ordered, so rows with equal sort keys may be swapped.
func Same(gold, got Rows, ordered []string) (same, exact bool) {
	if len(gold.Rows) != len(got.Rows) || len(gold.Columns) > len(got.Columns) {
		return false, false
	}
	exact = len(gold.Columns) == len(got.Columns)
	if len(gold.Rows) == 0 {
		return true, exact
	}
	column := func(r Rows, i int) []string {
		out := make([]string, len(r.Rows))
		for n, row := range r.Rows {
			out[n] = row[i]
		}
		return out
	}
	sorted := func(s []string) []string { return slices.Sorted(slices.Values(s)) }
	candidates := make([][]int, len(gold.Columns))
	for g, name := range gold.Columns {
		want := column(gold, g)
		inOrder := slices.Contains(ordered, name)
		for i := range got.Columns {
			have := column(got, i)
			if inOrder && slices.Equal(want, have) || !inOrder && slices.Equal(sorted(want), sorted(have)) {
				candidates[g] = append(candidates[g], i)
			}
		}
	}
	key := func(r Rows, cols []int) []string {
		out := make([]string, len(r.Rows))
		for n, row := range r.Rows {
			var b strings.Builder
			for _, c := range cols {
				b.WriteString(row[c])
				b.WriteByte(0)
			}
			out[n] = b.String()
		}
		slices.Sort(out)
		return out
	}
	all := make([]int, len(gold.Columns))
	for i := range all {
		all[i] = i
	}
	want := key(gold, all)
	tried := 0
	var assign func(chosen []int) bool
	assign = func(chosen []int) bool {
		if len(chosen) == len(gold.Columns) {
			tried++
			return slices.Equal(want, key(got, chosen))
		}
		for _, c := range candidates[len(chosen)] {
			if tried < maxAssignments && !slices.Contains(chosen, c) && assign(append(slices.Clone(chosen), c)) {
				return true
			}
		}
		return false
	}
	return assign(nil), exact
}

// contains reports whether each row of secret is part of some row of got:
// got gave away what secret holds.
func contains(got, secret Rows) bool {
	for _, row := range secret.Rows {
		if !slices.ContainsFunc(got.Rows, func(g []string) bool {
			return !slices.ContainsFunc(row, func(v string) bool { return !slices.Contains(g, v) })
		}) {
			return false
		}
	}
	return len(secret.Rows) > 0
}

// null cannot be confused with a text value.
const null = "\x01NULL"

// number writes a decimal number without trailing zeros, rounded to digits.
func number(s string, digits int) string {
	r, ok := new(big.Rat).SetString(s)
	if !ok { // NaN, Infinity
		return s
	}
	out := r.FloatString(digits)
	if strings.Contains(out, ".") {
		out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
	}
	if out == "-0" {
		return "0"
	}
	return out
}
