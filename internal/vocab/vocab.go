// Package vocab maps the words end users say to the values a datasource
// stores ("called off" -> orders.status = 'cancelled').
//
// Entries have two sources: enum labels, which come from the schema
// snapshot, and terms that developers register. The gateway never samples
// customer rows. Every entry has a canonical ID derived from
// (resource, column, value), so an alias, a value and an enum label that
// mean the same thing resolve to the same ID.
//
// Vocabulary is untrusted metadata, like descriptions: it only hints at
// values. Generated queries still bind every value as a parameter.
package vocab

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Limits.
const (
	MaxTerms       = 5000
	MaxValue       = 200
	MaxAliases     = 20
	MaxAlias       = 64
	MaxDescription = 500
	maxProblems    = 100
)

// Term is one registered value of one column.
type Term struct {
	// ID is derived (see ID). Input may omit it; if present it must match.
	ID          string   `json:"id"`
	Resource    string   `json:"resource"`
	Column      string   `json:"column"`
	Value       string   `json:"value"`
	Aliases     []string `json:"aliases"`
	Description string   `json:"description"`
}

// Record is the stored vocabulary of a datasource. Revision 0 means none
// has been stored.
type Record struct {
	DatasourceID     string     `json:"datasource_id"`
	Revision         int        `json:"revision"`
	Terms            []Term     `json:"terms"`
	UpdatedByApp     *string    `json:"updated_by_application"`
	UpdatedBySubject *string    `json:"updated_by_subject"`
	UpdatedAt        *time.Time `json:"updated_at"`
}

// Store errors.
var (
	ErrNotFound         = errors.New("vocab: datasource not found")
	ErrRevisionConflict = errors.New("vocab: revision conflict")
	ErrIntegrity        = errors.New("vocab: stored vocabulary is invalid")
)

// Store persists vocabularies. Every method is scoped by tenant: another
// tenant's datasource behaves exactly like a missing one.
type Store interface {
	Get(ctx context.Context, tenant, datasourceID string) (Record, error)
	// Put replaces the terms (normalized) if expectedRevision is current.
	Put(ctx context.Context, tenant, datasourceID string, expectedRevision int, terms []Term, by schema.Actor) (Record, error)
}

// ID returns the canonical vocabulary ID of a column value.
func ID(resource, column, value string) string {
	sum := sha256.Sum256([]byte(resource + "\x00" + column + "\x00" + value))
	return "voc_" + hex.EncodeToString(sum[:12])
}

// Normalize validates terms, derives IDs, trims and deduplicates aliases
// and sorts. References to resources and columns are checked by Resolve,
// against a concrete schema. The error is a *schema.ValidationError.
func Normalize(terms []Term) ([]Term, error) {
	var ps []schema.Problem
	add := func(path, reason string) {
		if len(ps) < maxProblems {
			ps = append(ps, schema.Problem{Path: path, Reason: reason})
		}
	}
	if len(terms) > MaxTerms {
		return nil, &schema.ValidationError{Problems: []schema.Problem{{Path: "terms", Reason: fmt.Sprintf("at most %d terms", MaxTerms)}}}
	}
	out := make([]Term, 0, len(terms))
	seen := map[string]int{}
	for i, t := range terms {
		path := fmt.Sprintf("terms[%d]", i)
		schemaName, name, ok := strings.Cut(t.Resource, ".")
		if !ok || !schema.ValidIdentifier(schemaName) || !schema.ValidIdentifier(name) {
			add(path+".resource", "must be a resource ID (schema.name)")
		}
		if !schema.ValidIdentifier(t.Column) {
			add(path+".column", "must be a column name")
		}
		if t.Value == "" || !printable(t.Value, MaxValue) {
			add(path+".value", fmt.Sprintf("must be 1-%d printable characters on one line", MaxValue))
		}
		if !printable(t.Description, MaxDescription) {
			add(path+".description", fmt.Sprintf("at most %d printable characters on one line", MaxDescription))
		}
		id := ID(t.Resource, t.Column, t.Value)
		if t.ID != "" && t.ID != id {
			add(path+".id", "is derived from resource, column and value; omit it")
		}
		if j, dup := seen[id]; dup {
			add(path, fmt.Sprintf("duplicates terms[%d]", j))
		}
		seen[id] = i
		if len(t.Aliases) > MaxAliases {
			add(path+".aliases", fmt.Sprintf("at most %d aliases", MaxAliases))
		}
		aliases := []string{}
		for _, a := range t.Aliases {
			a = strings.TrimSpace(a)
			if !strings.ContainsFunc(a, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) || !printable(a, MaxAlias) {
				add(path+".aliases", fmt.Sprintf("aliases must be 1-%d printable characters on one line, with a letter or digit", MaxAlias))
				continue
			}
			aliases = append(aliases, a)
		}
		slices.Sort(aliases)
		t.ID, t.Aliases = id, slices.Compact(aliases)
		out = append(out, t)
	}
	if len(ps) > 0 {
		return nil, &schema.ValidationError{Problems: ps}
	}
	slices.SortFunc(out, func(a, b Term) int {
		return cmp.Or(cmp.Compare(a.Resource, b.Resource), cmp.Compare(a.Column, b.Column), cmp.Compare(a.Value, b.Value))
	})
	return out, nil
}

func printable(s string, limit int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && !strings.ContainsFunc(s, unicode.IsControl)
}

// Entry is one usable value: an enum label, a registered term, or both.
type Entry struct {
	ID          string
	Resource    string
	Column      string
	Value       string
	Aliases     []string
	Description string
}

// Resolve combines the enum labels of eff with registered terms into the
// entries retrieval may use, in a deterministic order. Terms that eff does
// not support are left out and reported as issues: the column is gone or
// hidden, it cannot hold the value, or the enum label was deleted. The
// tenant column never has entries.
//
// Issues do not distinguish hidden columns from missing ones.
func Resolve(eff *schema.Effective, terms []Term, tenantColumn *string) ([]Entry, []schema.Problem) {
	enums := map[string][]string{}
	for _, e := range eff.Enums {
		enums[e.ID] = e.Values
	}
	registered := map[string]int{}
	for i, t := range terms {
		registered[t.ID] = i
	}
	cols := map[string]*schema.EffectiveColumn{}
	entries := []Entry{}
	for i := range eff.Resources {
		r := &eff.Resources[i]
		for j := range r.Columns {
			c := &r.Columns[j]
			if tenantColumn != nil && c.Name == *tenantColumn {
				continue
			}
			cols[r.ID+"\x00"+c.Name] = c
			if c.Category != schema.CategoryEnum || c.Array {
				continue
			}
			for _, v := range enums[c.Enum] {
				id := ID(r.ID, c.Name, v)
				if _, ok := registered[id]; !ok { // registered terms are added below
					entries = append(entries, Entry{ID: id, Resource: r.ID, Column: c.Name, Value: v})
				}
			}
		}
	}
	issues := []schema.Problem{}
	for i, t := range terms {
		reason := ""
		c := cols[t.Resource+"\x00"+t.Column]
		switch {
		case c == nil:
			reason = "column not in the effective schema"
		case c.Array || c.Category != schema.CategoryEnum && c.Category != schema.CategoryText:
			reason = "vocabulary needs a text or enum column"
		case c.Category == schema.CategoryEnum && !slices.Contains(enums[c.Enum], t.Value):
			reason = "value is not a label of the column's enum"
		}
		if reason != "" {
			issues = append(issues, schema.Problem{Path: fmt.Sprintf("terms[%d]", i), Reason: reason})
			continue
		}
		entries = append(entries, Entry(t))
	}
	return entries, issues
}
