// Package policy decides which part of a datasource a principal may query.
//
// A policy is a document per datasource. Its rules grant roles access to
// resources: which columns, and optionally only the rows that meet a
// condition. What no rule grants is refused; there are no "deny" entries,
// so the order of rules never matters.
//
// It is enforced in three places, none of which trusts the query's author
// (a client, an end user or a model):
//
//  1. Access.Restrict cuts the effective schema down to what the principal
//     may see, before anything else reads it. Retrieval, join search, the
//     model's prompt and IR validation only ever see the result, so a
//     forbidden column looks exactly like one that does not exist.
//  2. Access.Authorize checks each validated query again, enforces the
//     limits, and returns the row conditions for every resource it reads.
//  3. The adapters add those conditions, and the tenant's, to every
//     reference to the resource (adapter.Request.RowFilters).
//
// Grants are never mixed. If one rule grants orders.total for own orders and
// another grants orders.id for all orders, a query that reads both columns
// only gets rows from grants that include both: reading them together from
// all orders would give away totals that neither rule grants.
package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Format identifies the document format.
const Format = "qb.policy/v1"

// Limits of a document.
const (
	MaxRules          = 200
	MaxRoles          = 50
	MaxGrants         = schema.MaxResources
	MaxRowsConditions = 50  // per grant
	MaxRowsGrants     = 100 // per resource; a query may have to combine them all
	MaxDescription    = 500
	maxProblems       = 100
)

// Any, as the only role of a rule, matches every principal; as the only
// column of a grant, every column.
const Any = "*"

// Document is a policy.
type Document struct {
	Format      string `json:"format"`
	Description string `json:"description,omitempty"`
	// AllowUnscoped accepts a datasource without a tenant_column. Without
	// it such a datasource cannot be queried at all: a policy that says who
	// sees what is of no use when tenants see each other's rows.
	AllowUnscoped bool   `json:"allow_unscoped,omitempty"`
	Limits        Limits `json:"limits"`
	Rules         []Rule `json:"rules"`
}

// Limits bound every query. Zero means the limit of the IR itself.
type Limits struct {
	MaxRows   int `json:"max_rows,omitempty"`
	MaxOffset int `json:"max_offset,omitempty"`
	// MaxResources counts the resource the query starts at and every
	// relationship step it takes, in fields and in exists.
	MaxResources int `json:"max_resources,omitempty"`
	// MaxConditions counts comparisons in where and having.
	MaxConditions int `json:"max_conditions,omitempty"`
	// RequireFilter lists, for large resources, columns of which a query
	// that starts there must restrict at least one.
	RequireFilter map[string][]string `json:"require_filter,omitempty"`
}

// Rule grants Resources to principals that have one of Roles and, when
// Applications is set, come from one of them.
type Rule struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	// Roles are asserted by the host application in QB-Roles.
	Roles []string `json:"roles"`
	// Applications are the application IDs of API keys, which the gateway
	// verifies itself.
	Applications []string         `json:"applications,omitempty"`
	Resources    map[string]Grant `json:"resources"`
}

// Grant allows reading some columns of a resource.
type Grant struct {
	// Columns lists the readable columns, or is ["*"] for all of them,
	// including ones added later.
	Columns []string `json:"columns"`
	// Except removes columns from ["*"].
	Except []string `json:"except,omitempty"`
	// Rows, when set, limits the grant to the rows for which it is true. It
	// is a qb.ir/v1 predicate over the resource's own columns, in which a
	// value can be {"principal": "subject"} or {"principal": "tenant"}.
	Rows any `json:"rows,omitempty"`
}

var (
	idPattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	rolePattern = regexp.MustCompile(`^[a-z][a-z0-9_.:-]{0,63}$`) // as in QB-Roles
	appPattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{2,63}$`)   // as in the key file
)

type problems struct{ list []schema.Problem }

func (p *problems) add(path, format string, args ...any) {
	if len(p.list) < maxProblems {
		p.list = append(p.list, schema.Problem{Path: path, Reason: fmt.Sprintf(format, args...)})
	}
}

// Decode reads and normalizes a document strictly: unknown and repeated
// keys are errors, so that no two readers can disagree about what a policy
// says. The error is a *schema.ValidationError.
func Decode(raw []byte) (Document, error) {
	fail := func(path, reason string) (Document, error) {
		return Document{}, &schema.ValidationError{Problems: []schema.Problem{{Path: path, Reason: reason}}}
	}
	if !utf8.Valid(raw) {
		return fail("policy", "must be valid UTF-8")
	}
	if key, err := repeatedKey(raw); err != nil {
		return fail("policy", "is not valid JSON")
	} else if key != "" {
		return fail("policy", fmt.Sprintf("key %q is given twice", key))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber() // numbers in row conditions stay exact
	var d Document
	if err := dec.Decode(&d); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return fail("policy", "unknown field "+field)
		}
		return fail("policy", "has a value of the wrong type")
	}
	if err := normalize(&d); err != nil {
		return Document{}, err
	}
	return d, nil
}

// repeatedKey returns an object key that occurs twice in one object. Keys
// that only differ in case count, because encoding/json treats them alike.
func repeatedKey(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var walk func(depth int) (string, error)
	walk = func(depth int) (string, error) {
		if depth > ir.MaxJSONDepth {
			return "", fmt.Errorf("nests too deeply")
		}
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return "", nil
		}
		seen := map[string]bool{}
		for dec.More() {
			if d == '{' {
				k, err := dec.Token()
				if err != nil {
					return "", err
				}
				name, ok := k.(string)
				if !ok {
					return "", fmt.Errorf("key is not a string") // the decoder does not always notice
				}
				// Resource IDs are case-sensitive map keys; "." marks them.
				fold := name
				if !strings.Contains(name, ".") {
					fold = strings.ToLower(name)
				}
				if seen[fold] {
					return name, nil
				}
				seen[fold] = true
			}
			if key, err := walk(depth + 1); key != "" || err != nil {
				return key, err
			}
		}
		_, err = dec.Token()
		return "", err
	}
	key, err := walk(0)
	if err == nil && key == "" && dec.More() {
		return "", fmt.Errorf("trailing data")
	}
	return key, err
}

// normalize validates d without a schema, and sorts and deduplicates lists.
func normalize(d *Document) error {
	var p problems
	if d.Format != Format {
		p.add("format", "must be %q", Format)
	}
	checkText(&p, "description", d.Description)
	l := &d.Limits
	for _, x := range []struct {
		name     string
		v, limit int
	}{{"max_rows", l.MaxRows, ir.MaxLimit}, {"max_offset", l.MaxOffset, ir.MaxOffset},
		{"max_resources", l.MaxResources, 100}, {"max_conditions", l.MaxConditions, ir.MaxPredicateNodes}} {
		if x.v < 0 || x.v > x.limit {
			p.add("limits."+x.name, "must be between 1 and %d", x.limit)
		}
	}
	for id, cols := range l.RequireFilter {
		path := "limits.require_filter." + id
		if !validResource(id) {
			p.add(path, "key must be a resource ID (schema.name)")
		}
		l.RequireFilter[id] = names(&p, path, cols, schema.ValidIdentifier, "column names", schema.MaxColumns)
	}
	if len(d.Rules) > MaxRules {
		p.add("rules", "at most %d rules", MaxRules)
		return &schema.ValidationError{Problems: p.list}
	}
	if d.Rules == nil {
		d.Rules = []Rule{}
	}
	seen, withRows := map[string]bool{}, map[string]int{}
	for i := range d.Rules {
		r := &d.Rules[i]
		path := fmt.Sprintf("rules[%d]", i)
		if !idPattern.MatchString(r.ID) {
			p.add(path+".id", "must match %s", idPattern)
		} else if seen[r.ID] {
			p.add(path+".id", "%q is used twice", r.ID)
		}
		seen[r.ID] = true
		checkText(&p, path+".description", r.Description)
		if !slices.Equal(r.Roles, []string{Any}) {
			r.Roles = names(&p, path+".roles", r.Roles, rolePattern.MatchString, `role names, or only "*"`, MaxRoles)
		}
		if r.Applications != nil {
			r.Applications = names(&p, path+".applications", r.Applications, appPattern.MatchString, "application IDs", MaxRoles)
		}
		if len(r.Resources) == 0 || len(r.Resources) > MaxGrants {
			p.add(path+".resources", "must have between 1 and %d entries", MaxGrants)
		}
		for _, id := range slices.Sorted(maps.Keys(r.Resources)) {
			g := r.Resources[id]
			gp := path + ".resources." + id
			if id != Any && !validResource(id) {
				p.add(gp, `key must be a resource ID (schema.name) or "*"`)
			}
			if slices.Equal(g.Columns, []string{Any}) {
				if g.Except != nil {
					g.Except = names(&p, gp+".except", g.Except, schema.ValidIdentifier, "column names", schema.MaxColumns)
				}
			} else {
				g.Columns = names(&p, gp+".columns", g.Columns, schema.ValidIdentifier, `column names, or only "*"`, schema.MaxColumns)
				if g.Except != nil {
					p.add(gp+".except", `is only allowed with columns ["*"]`)
				}
			}
			if g.Rows != nil {
				if id == Any {
					p.add(gp+".rows", "needs a named resource")
				} else {
					if withRows[id]++; withRows[id] == MaxRowsGrants+1 {
						p.add(gp+".rows", "at most %d rules can have rows for one resource", MaxRowsGrants)
					}
					checkRows(&p, gp+".rows", id, g.Rows)
				}
			}
			r.Resources[id] = g
		}
	}
	if len(p.list) > 0 {
		return &schema.ValidationError{Problems: p.list}
	}
	return nil
}

func validResource(id string) bool {
	s, name, ok := strings.Cut(id, ".")
	return ok && schema.ValidIdentifier(s) && schema.ValidIdentifier(name)
}

func names(p *problems, path string, in []string, valid func(string) bool, what string, limit int) []string {
	if len(in) == 0 || len(in) > limit || slices.ContainsFunc(in, func(s string) bool { return !valid(s) }) {
		p.add(path, "must list 1 to %d %s", limit, what)
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func checkText(p *problems, path, s string) {
	if utf8.RuneCountInString(s) > MaxDescription || strings.ContainsFunc(s, unicode.IsControl) {
		p.add(path, "at most %d printable characters on one line", MaxDescription)
	}
}

// Hash identifies a normalized document's content.
func (d Document) Hash() string {
	b, err := json.Marshal(d)
	if err != nil {
		panic(err) // plain data
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
