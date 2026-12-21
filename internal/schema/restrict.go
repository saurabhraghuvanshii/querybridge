package schema

import "slices"

// Restrict returns the part of e whose columns visible accepts. Resources
// left without columns are removed, together with every key, index, check,
// enum and relationship that needs a removed column, as Merge does for
// hidden ones. Overrides issues are dropped because they may name removed
// objects. e is not modified; the result shares memory with it.
//
// It is the authorization boundary for metadata: everything derived from
// the result (retrieval, prompts, validation) can only see what is in it.
func Restrict(e Effective, visible func(resource, column string) bool) Effective {
	out := e
	out.Enums, out.Resources, out.Relationships = []Enum{}, []EffectiveResource{}, []EffectiveRelationship{}
	out.Issues = []Problem{}
	kept := map[string]map[string]bool{}
	all := func(resource string, cols []string) bool {
		m := kept[resource]
		return m != nil && !slices.ContainsFunc(cols, func(c string) bool { return !m[c] })
	}
	enums := map[string]bool{}
	for _, r := range e.Resources {
		cols := map[string]bool{}
		er := r
		er.Columns, er.Resource.Columns = nil, nil
		for _, c := range r.Columns {
			if visible(r.ID, c.Name) {
				cols[c.Name] = true
				enums[c.Enum] = true
				c.Position = len(er.Columns) + 1 // gaps would count hidden columns
				er.Columns = append(er.Columns, c)
				er.Resource.Columns = append(er.Resource.Columns, c.Column)
			}
		}
		if len(cols) == 0 {
			continue
		}
		kept[r.ID] = cols
		if er.PrimaryKey != nil && !all(r.ID, er.PrimaryKey.Columns) {
			er.PrimaryKey = nil
		}
		er.UniqueKeys = slices.DeleteFunc(slices.Clone(r.UniqueKeys), func(k Key) bool { return !all(r.ID, k.Columns) })
		// Expressions may use columns that are not listed.
		er.Checks = slices.DeleteFunc(slices.Clone(r.Checks), func(c Check) bool { return len(c.Columns) == 0 || !all(r.ID, c.Columns) })
		er.Indexes = slices.DeleteFunc(slices.Clone(r.Indexes), func(x Index) bool { return x.HasExpressions || !all(r.ID, x.Columns) })
		out.Resources = append(out.Resources, er)
	}
	for _, en := range e.Enums {
		if enums[en.ID] {
			out.Enums = append(out.Enums, en)
		}
	}
	for _, rel := range e.Relationships {
		if all(rel.From.Resource, rel.From.Columns) && all(rel.To.Resource, rel.To.Columns) {
			out.Relationships = append(out.Relationships, rel)
		}
	}
	out.EffectiveSHA256 = effectiveHash(out)
	return out
}
