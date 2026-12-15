package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Override limits.
const (
	MaxResourceOverrides     = MaxResources
	MaxColumnOverrides       = MaxColumns
	MaxRelationshipOverrides = 2000
	MaxDeclared              = 200
	MaxSynonyms              = 20
	MaxSynonymLength         = 64
)

// Overrides are developer-maintained metadata layered on top of snapshots.
// They are stored separately and survive re-introspection. Overrides that no
// longer match the current snapshot are reported as issues, never silently
// dropped.
//
// Hidden is a relevance/curation control: hidden objects are removed from
// the effective schema that retrieval and generation use. It is not an
// authorization mechanism; field- and row-level access control is enforced
// by the policy engine (phase 10) and database grants.
type Overrides struct {
	Resources             map[string]ResourceOverride     `json:"resources"`
	Relationships         map[string]RelationshipOverride `json:"relationships"`
	DeclaredRelationships []DeclaredRelationship          `json:"declared_relationships"`
}

// ResourceOverride overrides one resource (keyed by resource ID).
type ResourceOverride struct {
	Description *string                   `json:"description,omitempty"`
	Synonyms    []string                  `json:"synonyms,omitempty"`
	Hidden      bool                      `json:"hidden,omitempty"`
	Columns     map[string]ColumnOverride `json:"columns,omitempty"`
}

// ColumnOverride overrides one column (keyed by column name).
type ColumnOverride struct {
	Description *string  `json:"description,omitempty"`
	Synonyms    []string `json:"synonyms,omitempty"`
	Hidden      bool     `json:"hidden,omitempty"`
}

// RelationshipOverride overrides one foreign-key relationship (keyed by ID).
type RelationshipOverride struct {
	Description *string `json:"description,omitempty"`
	Hidden      bool    `json:"hidden,omitempty"`
}

// DeclaredRelationship is a relationship without a database foreign key
// (for example, a logical link the schema does not enforce).
type DeclaredRelationship struct {
	Name        string      `json:"name"`
	From        Endpoint    `json:"from"`
	To          Endpoint    `json:"to"`
	Cardinality Cardinality `json:"cardinality"`
	Description string      `json:"description,omitempty"`
}

// ValidateOverrides checks shape and limits (not references; references are
// checked against a snapshot by Merge). It normalizes nil maps and synonyms.
func ValidateOverrides(o *Overrides) error {
	var p problems
	if o.Resources == nil {
		o.Resources = map[string]ResourceOverride{}
	}
	if o.Relationships == nil {
		o.Relationships = map[string]RelationshipOverride{}
	}
	if o.DeclaredRelationships == nil {
		o.DeclaredRelationships = []DeclaredRelationship{}
	}
	if len(o.Resources) > MaxResourceOverrides {
		p.add("resources", "at most %d entries", MaxResourceOverrides)
	}
	for _, id := range slices.Sorted(maps.Keys(o.Resources)) {
		ro := o.Resources[id]
		path := "resources." + id
		if !validResourceID(id) {
			p.add(path, "key must be a resource ID (schema.name)")
		}
		checkDescription(&p, path+".description", ro.Description)
		ro.Synonyms = checkSynonyms(&p, path+".synonyms", ro.Synonyms)
		if len(ro.Columns) > MaxColumnOverrides {
			p.add(path+".columns", "at most %d entries", MaxColumnOverrides)
		}
		for _, col := range slices.Sorted(maps.Keys(ro.Columns)) {
			co := ro.Columns[col]
			cp := path + ".columns." + col
			if !ValidIdentifier(col) {
				p.add(cp, "key must be a column name")
			}
			checkDescription(&p, cp+".description", co.Description)
			co.Synonyms = checkSynonyms(&p, cp+".synonyms", co.Synonyms)
			ro.Columns[col] = co
		}
		o.Resources[id] = ro
	}
	if len(o.Relationships) > MaxRelationshipOverrides {
		p.add("relationships", "at most %d entries", MaxRelationshipOverrides)
	}
	for _, id := range slices.Sorted(maps.Keys(o.Relationships)) {
		ro := o.Relationships[id]
		if strings.Count(id, ".") != 2 || !validResourceID(id[:strings.LastIndexByte(id, '.')]) ||
			!ValidIdentifier(id[strings.LastIndexByte(id, '.')+1:]) {
			p.add("relationships."+id, "key must be a relationship ID (schema.resource.name)")
		}
		checkDescription(&p, "relationships."+id+".description", ro.Description)
	}
	if len(o.DeclaredRelationships) > MaxDeclared {
		p.add("declared_relationships", "at most %d entries", MaxDeclared)
	}
	names := map[string]bool{}
	for i, d := range o.DeclaredRelationships {
		path := fmt.Sprintf("declared_relationships[%d]", i)
		if !ValidIdentifier(d.Name) {
			p.add(path+".name", "invalid identifier")
		}
		key := d.From.Resource + "." + d.Name
		if names[key] {
			p.add(path+".name", "duplicate declared relationship %q", key)
		}
		names[key] = true
		for _, ep := range []struct {
			n string
			e Endpoint
		}{{"from", d.From}, {"to", d.To}} {
			if !validResourceID(ep.e.Resource) {
				p.add(path+"."+ep.n+".resource", "must be a resource ID (schema.name)")
			}
			if len(ep.e.Columns) == 0 || len(ep.e.Columns) > MaxKeyColumns {
				p.add(path+"."+ep.n+".columns", "1-%d columns", MaxKeyColumns)
			}
			for _, c := range ep.e.Columns {
				if !ValidIdentifier(c) {
					p.add(path+"."+ep.n+".columns", "invalid column name")
				}
			}
		}
		if len(d.From.Columns) != len(d.To.Columns) {
			p.add(path, "from.columns and to.columns must have the same length")
		}
		if d.Cardinality != ManyToOne && d.Cardinality != OneToOne {
			p.add(path+".cardinality", "must be many_to_one or one_to_one")
		}
		if !validText(d.Description, MaxDescription) {
			p.add(path+".description", "at most %d printable characters", MaxDescription)
		}
	}
	return p.err()
}

func validResourceID(id string) bool {
	schemaName, name, ok := strings.Cut(id, ".")
	return ok && ValidIdentifier(schemaName) && ValidIdentifier(name)
}

func checkDescription(p *problems, path string, d *string) {
	if d != nil && !validText(*d, MaxDescription) {
		p.add(path, "at most %d printable characters", MaxDescription)
	}
}

func checkSynonyms(p *problems, path string, syn []string) []string {
	if len(syn) > MaxSynonyms {
		p.add(path, "at most %d synonyms", MaxSynonyms)
	}
	out := make([]string, 0, len(syn))
	for _, s := range syn {
		s = strings.TrimSpace(s)
		if s == "" || !validText(s, MaxSynonymLength) || strings.ContainsAny(s, "\n\t") {
			p.add(path, "synonyms must be 1-%d characters on one line", MaxSynonymLength)
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return sortedUnique(out)
}

// Effective is a snapshot with overrides applied: the view later phases use
// for retrieval and generation.
type Effective struct {
	Format            string                  `json:"format"`
	SnapshotVersion   int                     `json:"snapshot_version"`
	SnapshotSHA256    string                  `json:"snapshot_sha256"`
	OverridesRevision int                     `json:"overrides_revision"`
	EffectiveSHA256   string                  `json:"effective_sha256"`
	Enums             []Enum                  `json:"enums"`
	Resources         []EffectiveResource     `json:"resources"`
	Relationships     []EffectiveRelationship `json:"relationships"`
	Issues            []Problem               `json:"issues"`
}

// EffectiveResource is a resource with overrides applied.
type EffectiveResource struct {
	Resource
	DescriptionSource string            `json:"description_source"` // database | override
	Synonyms          []string          `json:"synonyms"`
	Columns           []EffectiveColumn `json:"columns"`
}

// EffectiveColumn is a column with overrides applied.
type EffectiveColumn struct {
	Column
	DescriptionSource string   `json:"description_source"`
	Synonyms          []string `json:"synonyms"`
}

// EffectiveRelationship is a relationship with overrides applied.
type EffectiveRelationship struct {
	Relationship
	DescriptionSource string `json:"description_source"`
}

const (
	descDatabase = "database"
	descOverride = "override"
)

// Merge applies overrides o (validated) to snapshot s (normalized). Hidden
// resources and columns are removed together with every key, index, check
// and relationship that references them, so hidden names do not leak into
// the effective view. Overrides that reference missing objects, and invalid
// declared relationships, are reported in Issues.
func Merge(s Snapshot, o Overrides, snapshotVersion, overridesRevision int) Effective {
	var p problems
	e := Effective{
		Format: s.Format, SnapshotVersion: snapshotVersion, SnapshotSHA256: ContentHash(s),
		OverridesRevision: overridesRevision, Enums: []Enum{},
		Resources: []EffectiveResource{}, Relationships: []EffectiveRelationship{},
	}
	idx := s.Index()
	for _, id := range slices.Sorted(maps.Keys(o.Resources)) {
		r := idx[id]
		if r == nil {
			p.add("resources."+id, "resource not in snapshot")
			continue
		}
		for _, col := range slices.Sorted(maps.Keys(o.Resources[id].Columns)) {
			if r.column(col) == nil {
				p.add("resources."+id+".columns."+col, "column not in snapshot")
			}
		}
	}

	visible := map[string]*Resource{} // resource ID -> filtered copy, for relationship checks
	hiddenCols := map[string]map[string]bool{}
	for _, r := range s.Resources {
		ro := o.Resources[r.ID]
		if ro.Hidden {
			continue
		}
		hidden := map[string]bool{}
		for name, co := range ro.Columns {
			if co.Hidden {
				hidden[name] = true
			}
		}
		hiddenCols[r.ID] = hidden
		er := EffectiveResource{Resource: r, DescriptionSource: descDatabase, Synonyms: orEmpty(ro.Synonyms)}
		if ro.Description != nil {
			er.Description, er.DescriptionSource = *ro.Description, descOverride
		}
		er.Resource.Columns = nil
		uses := func(cols []string) bool { return slices.ContainsFunc(cols, func(c string) bool { return hidden[c] }) }
		for _, c := range r.Columns {
			if hidden[c.Name] {
				continue
			}
			co := ro.Columns[c.Name]
			ec := EffectiveColumn{Column: c, DescriptionSource: descDatabase, Synonyms: orEmpty(co.Synonyms)}
			if co.Description != nil {
				ec.Description, ec.DescriptionSource = *co.Description, descOverride
			}
			er.Columns = append(er.Columns, ec)
			er.Resource.Columns = append(er.Resource.Columns, ec.Column)
		}
		if er.Columns == nil {
			er.Columns = []EffectiveColumn{}
		}
		if er.PrimaryKey != nil && uses(er.PrimaryKey.Columns) {
			er.PrimaryKey = nil
		}
		er.UniqueKeys = slices.DeleteFunc(slices.Clone(r.UniqueKeys), func(k Key) bool { return uses(k.Columns) })
		er.Checks = slices.DeleteFunc(slices.Clone(r.Checks), func(c Check) bool { return uses(c.Columns) })
		er.Indexes = slices.DeleteFunc(slices.Clone(r.Indexes), func(x Index) bool { return uses(x.Columns) })
		e.Resources = append(e.Resources, er)
		res := er.Resource
		visible[r.ID] = &res
	}
	// Only enums used by visible columns are kept, so enums of hidden
	// columns do not leak.
	usedEnums := map[string]bool{}
	for _, r := range e.Resources {
		for _, c := range r.Columns {
			if c.Enum != "" {
				usedEnums[c.Enum] = true
			}
		}
	}
	for _, en := range s.Enums {
		if usedEnums[en.ID] {
			e.Enums = append(e.Enums, en)
		}
	}

	relHidden := func(rel Relationship) bool {
		from, to := visible[rel.From.Resource], visible[rel.To.Resource]
		if from == nil || to == nil {
			return true
		}
		return slices.ContainsFunc(rel.From.Columns, func(c string) bool { return hiddenCols[rel.From.Resource][c] }) ||
			slices.ContainsFunc(rel.To.Columns, func(c string) bool { return hiddenCols[rel.To.Resource][c] })
	}
	known := map[string]bool{}
	for _, rel := range s.Relationships {
		known[rel.ID] = true
		ro := o.Relationships[rel.ID]
		if ro.Hidden || relHidden(rel) {
			continue
		}
		er := EffectiveRelationship{Relationship: rel, DescriptionSource: descDatabase}
		if ro.Description != nil {
			er.Description, er.DescriptionSource = *ro.Description, descOverride
		}
		e.Relationships = append(e.Relationships, er)
	}
	for _, id := range slices.Sorted(maps.Keys(o.Relationships)) {
		if !known[id] {
			p.add("relationships."+id, "relationship not in snapshot")
		}
	}
	for i, d := range o.DeclaredRelationships {
		path := fmt.Sprintf("declared_relationships[%d]", i)
		rel := Relationship{Name: d.Name, From: d.From, To: d.To, Cardinality: d.Cardinality,
			Source: SourceDeclared, Description: d.Description}
		if reason := DeriveRelationship(&rel, visible, true); reason != "" {
			p.add(path, "%s (hidden objects cannot be referenced)", reason)
			continue
		}
		if known[rel.ID] {
			p.add(path+".name", "relationship %q already exists in the snapshot", rel.ID)
			continue
		}
		known[rel.ID] = true
		e.Relationships = append(e.Relationships, EffectiveRelationship{Relationship: rel, DescriptionSource: descOverride})
	}
	slices.SortFunc(e.Relationships, func(a, b EffectiveRelationship) int { return strings.Compare(a.ID, b.ID) })
	e.Issues = p.list
	if e.Issues == nil {
		e.Issues = []Problem{}
	}
	e.EffectiveSHA256 = effectiveHash(e)
	return e
}

func effectiveHash(e Effective) string {
	c := e
	c.EffectiveSHA256 = ""
	b, err := json.Marshal(c)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
