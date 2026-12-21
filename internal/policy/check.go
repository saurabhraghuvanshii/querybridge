package policy

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Check compares d with a datasource's schema (without overrides) and
// reports what does not fit. None of it makes the policy grant more than it
// says: what does not fit grants nothing.
func Check(d Document, raw *schema.Effective, tenantColumn *string) []schema.Problem {
	p := problems{list: []schema.Problem{}}
	if tenantColumn == nil && !d.AllowUnscoped {
		p.add("allow_unscoped", "the datasource has no tenant_column, so it cannot be queried; set one, or allow_unscoped if it holds a single tenant's data")
	}
	resources := map[string]*schema.EffectiveResource{}
	for i := range raw.Resources {
		resources[raw.Resources[i].ID] = &raw.Resources[i]
	}
	columns := func(path string, r *schema.EffectiveResource, names []string, effect string) {
		for _, name := range names {
			if !slices.ContainsFunc(r.Columns, func(c schema.EffectiveColumn) bool { return c.Name == name }) {
				p.add(path, "%s has no column %q%s", r.ID, name, effect)
			}
		}
	}
	var cat *ir.Catalog
	for i, rule := range d.Rules {
		for _, id := range slices.Sorted(maps.Keys(rule.Resources)) {
			if id == Any {
				continue
			}
			g, path := rule.Resources[id], fmt.Sprintf("rules[%d].resources.%s", i, id)
			r := resources[id]
			if r == nil {
				p.add(path, "the schema has no resource %q", id)
				continue
			}
			if !slices.Equal(g.Columns, []string{Any}) {
				columns(path+".columns", r, g.Columns, "")
			}
			columns(path+".except", r, g.Except, "; the grant is not used, because the column may have been renamed")
			if g.Rows == nil {
				continue
			}
			if cat == nil {
				cat = ir.NewCatalog(raw)
			}
			_, issues := compileRows(cat, r, g.Rows, sample)
			for _, is := range issues {
				p.add(path+".rows"+strings.TrimPrefix(is.Path, "/where"), "%s; the grant is not used", is.Message)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(d.Limits.RequireFilter)) {
		path := "limits.require_filter." + id
		if r := resources[id]; r == nil {
			p.add(path, "the schema has no resource %q", id)
		} else {
			columns(path, r, d.Limits.RequireFilter[id], "")
		}
	}
	return p.list
}

// sample returns a principal attribute that suits the column if any can.
func sample(_ string, c *schema.EffectiveColumn) string {
	switch {
	case c == nil:
	case c.Category == schema.CategoryInteger:
		return "1"
	case c.Category == schema.CategoryUUID:
		return "00000000-0000-0000-0000-000000000000"
	}
	return "x"
}
