package schema

import (
	"slices"
	"strings"
)

// Diff describes structural changes between two normalized snapshots.
// Column positions are ignored (dropping a column renumbers later ones).
type Diff struct {
	AddedResources       []string         `json:"added_resources"`
	RemovedResources     []string         `json:"removed_resources"`
	ChangedResources     []ResourceChange `json:"changed_resources"`
	AddedRelationships   []string         `json:"added_relationships"`
	RemovedRelationships []string         `json:"removed_relationships"`
	ChangedRelationships []string         `json:"changed_relationships"`
	AddedEnums           []string         `json:"added_enums"`
	RemovedEnums         []string         `json:"removed_enums"`
	ChangedEnums         []string         `json:"changed_enums"`
}

// ResourceChange lists changes within one resource present in both.
type ResourceChange struct {
	ID             string         `json:"id"`
	Changed        []string       `json:"changed"` // resource-level fields: kind, description, primary_key, unique_keys, checks, indexes
	AddedColumns   []string       `json:"added_columns"`
	RemovedColumns []string       `json:"removed_columns"`
	ChangedColumns []ColumnChange `json:"changed_columns"`
}

// ColumnChange lists changed fields of one column.
type ColumnChange struct {
	Name    string   `json:"name"`
	Changed []string `json:"changed"`
}

// Empty reports whether the diff contains no changes.
func (d Diff) Empty() bool {
	return len(d.AddedResources)+len(d.RemovedResources)+len(d.ChangedResources)+
		len(d.AddedRelationships)+len(d.RemovedRelationships)+len(d.ChangedRelationships)+
		len(d.AddedEnums)+len(d.RemovedEnums)+len(d.ChangedEnums) == 0
}

// Compare returns the changes from a to b. Both must be normalized.
func Compare(a, b Snapshot) Diff {
	d := Diff{
		AddedResources: []string{}, RemovedResources: []string{}, ChangedResources: []ResourceChange{},
		AddedRelationships: []string{}, RemovedRelationships: []string{}, ChangedRelationships: []string{},
		AddedEnums: []string{}, RemovedEnums: []string{}, ChangedEnums: []string{},
	}
	ar, br := a.Index(), b.Index()
	for _, r := range b.Resources {
		if ar[r.ID] == nil {
			d.AddedResources = append(d.AddedResources, r.ID)
		}
	}
	for _, r := range a.Resources {
		other := br[r.ID]
		if other == nil {
			d.RemovedResources = append(d.RemovedResources, r.ID)
			continue
		}
		if ch, ok := compareResource(r, *other); ok {
			d.ChangedResources = append(d.ChangedResources, ch)
		}
	}

	arel := map[string]Relationship{}
	for _, r := range a.Relationships {
		arel[r.ID] = r
	}
	brel := map[string]bool{}
	for _, r := range b.Relationships {
		brel[r.ID] = true
		old, ok := arel[r.ID]
		switch {
		case !ok:
			d.AddedRelationships = append(d.AddedRelationships, r.ID)
		case !sameRelationship(old, r):
			d.ChangedRelationships = append(d.ChangedRelationships, r.ID)
		}
	}
	for _, r := range a.Relationships {
		if !brel[r.ID] {
			d.RemovedRelationships = append(d.RemovedRelationships, r.ID)
		}
	}

	aen := map[string]Enum{}
	for _, e := range a.Enums {
		aen[e.ID] = e
	}
	ben := map[string]bool{}
	for _, e := range b.Enums {
		ben[e.ID] = true
		old, ok := aen[e.ID]
		switch {
		case !ok:
			d.AddedEnums = append(d.AddedEnums, e.ID)
		case !slices.Equal(old.Values, e.Values):
			d.ChangedEnums = append(d.ChangedEnums, e.ID)
		}
	}
	for _, e := range a.Enums {
		if !ben[e.ID] {
			d.RemovedEnums = append(d.RemovedEnums, e.ID)
		}
	}
	slices.Sort(d.ChangedRelationships)
	slices.Sort(d.AddedRelationships)
	slices.Sort(d.RemovedRelationships)
	return d
}

func sameRelationship(a, b Relationship) bool {
	return a.From.Resource == b.From.Resource && slices.Equal(a.From.Columns, b.From.Columns) &&
		a.To.Resource == b.To.Resource && slices.Equal(a.To.Columns, b.To.Columns) &&
		a.Cardinality == b.Cardinality && a.Optional == b.Optional && a.Description == b.Description
}

func compareResource(a, b Resource) (ResourceChange, bool) {
	ch := ResourceChange{ID: a.ID, Changed: []string{}, AddedColumns: []string{}, RemovedColumns: []string{}, ChangedColumns: []ColumnChange{}}
	if a.Kind != b.Kind {
		ch.Changed = append(ch.Changed, "kind")
	}
	if a.Description != b.Description {
		ch.Changed = append(ch.Changed, "description")
	}
	if !sameKeyPtr(a.PrimaryKey, b.PrimaryKey) {
		ch.Changed = append(ch.Changed, "primary_key")
	}
	if !slices.EqualFunc(a.UniqueKeys, b.UniqueKeys, sameKey) {
		ch.Changed = append(ch.Changed, "unique_keys")
	}
	if !slices.EqualFunc(a.Checks, b.Checks, func(x, y Check) bool {
		return x.Name == y.Name && x.Expression == y.Expression && slices.Equal(x.Columns, y.Columns)
	}) {
		ch.Changed = append(ch.Changed, "checks")
	}
	if !slices.EqualFunc(a.Indexes, b.Indexes, func(x, y Index) bool {
		return x.Name == y.Name && slices.Equal(x.Columns, y.Columns) && x.Unique == y.Unique &&
			x.Partial == y.Partial && x.HasExpressions == y.HasExpressions && x.Method == y.Method
	}) {
		ch.Changed = append(ch.Changed, "indexes")
	}
	acols := map[string]Column{}
	for _, c := range a.Columns {
		acols[c.Name] = c
	}
	bcols := map[string]bool{}
	for _, c := range b.Columns {
		bcols[c.Name] = true
		old, ok := acols[c.Name]
		if !ok {
			ch.AddedColumns = append(ch.AddedColumns, c.Name)
			continue
		}
		if fields := columnChanges(old, c); len(fields) > 0 {
			ch.ChangedColumns = append(ch.ChangedColumns, ColumnChange{Name: c.Name, Changed: fields})
		}
	}
	for _, c := range a.Columns {
		if !bcols[c.Name] {
			ch.RemovedColumns = append(ch.RemovedColumns, c.Name)
		}
	}
	slices.Sort(ch.AddedColumns)
	slices.Sort(ch.RemovedColumns)
	slices.SortFunc(ch.ChangedColumns, func(x, y ColumnChange) int { return strings.Compare(x.Name, y.Name) })
	changed := len(ch.Changed)+len(ch.AddedColumns)+len(ch.RemovedColumns)+len(ch.ChangedColumns) > 0
	return ch, changed
}

func columnChanges(a, b Column) []string {
	var out []string
	if a.Type != b.Type {
		out = append(out, "type")
	}
	if a.Category != b.Category {
		out = append(out, "category")
	}
	if a.Array != b.Array {
		out = append(out, "array")
	}
	if a.Enum != b.Enum {
		out = append(out, "enum")
	}
	if a.Nullable != b.Nullable {
		out = append(out, "nullable")
	}
	if a.HasDefault != b.HasDefault {
		out = append(out, "has_default")
	}
	if a.Generated != b.Generated {
		out = append(out, "generated")
	}
	if a.Description != b.Description {
		out = append(out, "description")
	}
	return out
}

func sameKey(a, b Key) bool { return a.Name == b.Name && slices.Equal(a.Columns, b.Columns) }

func sameKeyPtr(a, b *Key) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameKey(*a, *b)
}
