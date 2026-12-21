// Package schema is the normalized, versioned schema registry model.
//
// A Snapshot describes the resources (tables, views), columns, keys,
// constraints, indexes, enums and relationships of a datasource as seen by
// one database role. Snapshots come from introspection (internal/introspect)
// or from a developer upload. Both pass through Normalize, which validates
// every field, derives capabilities and cardinality server-side and sorts
// everything, so equal schemas always produce byte-identical documents and
// the same content hash.
//
// Snapshot contents (names, comments, check expressions) are untrusted
// metadata: they are stored and returned as data, and later phases must
// treat them as untrusted input to the model.
package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FormatV1 identifies the snapshot document format.
const FormatV1 = "qb.schema/v1"

// Limits bound snapshot size and individual fields. Introspection truncates
// long text fields; uploads exceeding a limit are rejected.
const (
	MaxResources       = 2000
	MaxColumns         = 1600 // PostgreSQL's per-table maximum
	MaxRelationships   = 10000
	MaxEnums           = 1000
	MaxEnumValues      = 1000
	MaxKeyColumns      = 32
	MaxIndexes         = 200
	MaxChecks          = 200
	MaxIdentifierBytes = 63 // PostgreSQL NAMEDATALEN-1
	MaxDescription     = 2000
	MaxExpression      = 2000
	MaxTypeName        = 200
	MaxWarnings        = 100
	MaxWarningLength   = 500
	MaxSchemas         = 64
)

// Category is the portable type family of a column. It drives capabilities
// here and type checking of predicates in later phases.
type Category string

const (
	CategoryInteger     Category = "integer"
	CategoryDecimal     Category = "decimal"
	CategoryFloat       Category = "float"
	CategoryText        Category = "text"
	CategoryBoolean     Category = "boolean"
	CategoryDate        Category = "date"
	CategoryTimestamp   Category = "timestamp"
	CategoryTimestampTZ Category = "timestamptz"
	CategoryTime        Category = "time"
	CategoryInterval    Category = "interval"
	CategoryUUID        Category = "uuid"
	CategoryJSON        Category = "json"
	CategoryEnum        Category = "enum"
	CategoryBinary      Category = "binary"
	CategoryOther       Category = "other"
)

// AllCategories lists every category.
func AllCategories() []Category {
	return []Category{CategoryInteger, CategoryDecimal, CategoryFloat, CategoryText, CategoryBoolean,
		CategoryDate, CategoryTimestamp, CategoryTimestampTZ, CategoryTime, CategoryInterval,
		CategoryUUID, CategoryJSON, CategoryEnum, CategoryBinary, CategoryOther}
}

// ResourceKind is the kind of relation.
type ResourceKind string

const (
	KindTable            ResourceKind = "table"
	KindPartitionedTable ResourceKind = "partitioned_table"
	KindView             ResourceKind = "view"
	KindMaterializedView ResourceKind = "materialized_view"
	KindForeignTable     ResourceKind = "foreign_table"
)

// AllResourceKinds lists every resource kind.
func AllResourceKinds() []ResourceKind {
	return []ResourceKind{KindTable, KindPartitionedTable, KindView, KindMaterializedView, KindForeignTable}
}

// Cardinality of a relationship, read from the "from" side: many_to_one
// means many "from" rows reference one "to" row.
type Cardinality string

const (
	ManyToOne Cardinality = "many_to_one"
	OneToOne  Cardinality = "one_to_one"
)

// Aggregation is an aggregate function a column supports.
type Aggregation string

const (
	AggCount Aggregation = "count"
	AggSum   Aggregation = "sum"
	AggAvg   Aggregation = "avg"
	AggMin   Aggregation = "min"
	AggMax   Aggregation = "max"
)

// Relationship sources.
const (
	SourceForeignKey = "foreign_key"
	SourceDeclared   = "declared"
)

// Snapshot is a normalized schema document.
type Snapshot struct {
	Format        string         `json:"format"`
	Source        *Source        `json:"source,omitempty"`
	Enums         []Enum         `json:"enums"`
	Resources     []Resource     `json:"resources"`
	Relationships []Relationship `json:"relationships"`
	// Warnings are informational (for example, objects omitted because the
	// introspecting role cannot read them). They never name omitted objects.
	Warnings []string `json:"warnings"`
}

// Source describes where a snapshot came from. Informational; excluded from
// the content hash.
type Source struct {
	ServerVersion string   `json:"server_version,omitempty"`
	Schemas       []string `json:"schemas,omitempty"`
}

// Enum is a database enum type.
type Enum struct {
	ID     string   `json:"id"` // derived: schema.name
	Schema string   `json:"schema"`
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

// Resource is a table, view or similar relation.
type Resource struct {
	ID          string       `json:"id"` // derived: schema.name
	Schema      string       `json:"schema"`
	Name        string       `json:"name"`
	Kind        ResourceKind `json:"kind"`
	Description string       `json:"description"`
	Columns     []Column     `json:"columns"`
	PrimaryKey  *Key         `json:"primary_key"`
	UniqueKeys  []Key        `json:"unique_keys"`
	Checks      []Check      `json:"checks"`
	Indexes     []Index      `json:"indexes"`
}

// Column is one column of a resource.
type Column struct {
	Name string `json:"name"`
	// Position is the 1-based column order (derived, dense).
	Position int `json:"position"`
	// Type is the database's own type name, e.g. "numeric(12,2)".
	Type     string   `json:"type"`
	Category Category `json:"category"`
	Array    bool     `json:"array"`
	// Enum is the ID of the enum type when Category is enum.
	Enum         string       `json:"enum,omitempty"`
	Nullable     bool         `json:"nullable"`
	HasDefault   bool         `json:"has_default"`
	Generated    bool         `json:"generated"`
	Description  string       `json:"description"`
	Capabilities Capabilities `json:"capabilities"` // derived
}

// Capabilities is what generated queries may do with a column. Derived from
// Category and Array; never taken from input.
type Capabilities struct {
	Filter       bool          `json:"filter"`
	Sort         bool          `json:"sort"`
	Aggregations []Aggregation `json:"aggregations"`
}

// Key is a primary or unique key. Column order is significant.
type Key struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
}

// Check is a CHECK constraint. Expression is the database's rendering.
type Check struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	Expression string   `json:"expression"`
}

// Index is an index. Columns lists plain key columns only; HasExpressions
// marks expression index keys, which are not listed.
type Index struct {
	Name           string   `json:"name"`
	Columns        []string `json:"columns"`
	Unique         bool     `json:"unique"`
	Partial        bool     `json:"partial"`
	HasExpressions bool     `json:"has_expressions"`
	Method         string   `json:"method"`
}

// Endpoint is one side of a relationship.
type Endpoint struct {
	Resource string   `json:"resource"`
	Columns  []string `json:"columns"`
}

// Relationship is a directed link between resources (a foreign key, or a
// declared relationship from overrides).
type Relationship struct {
	ID          string      `json:"id"` // derived: from.resource + "." + name
	Name        string      `json:"name"`
	From        Endpoint    `json:"from"`
	To          Endpoint    `json:"to"`
	Cardinality Cardinality `json:"cardinality"` // derived for foreign keys
	Optional    bool        `json:"optional"`    // derived: any from-column nullable
	Source      string      `json:"source"`
	Description string      `json:"description"`
}

// ValidationError lists every problem found in a document.
type ValidationError struct{ Problems []Problem }

// Problem is one validation failure at a JSON-ish path.
type Problem struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

func (e *ValidationError) Error() string {
	if len(e.Problems) == 0 {
		return "schema: invalid document"
	}
	return fmt.Sprintf("schema: invalid document: %s: %s (and %d more)",
		e.Problems[0].Path, e.Problems[0].Reason, len(e.Problems)-1)
}

type problems struct{ list []Problem }

func (p *problems) add(path, format string, args ...any) {
	if len(p.list) < 100 { // bound error output for hostile input
		p.list = append(p.list, Problem{Path: path, Reason: fmt.Sprintf(format, args...)})
	}
}

func (p *problems) err() error {
	if len(p.list) == 0 {
		return nil
	}
	return &ValidationError{Problems: p.list}
}

// ValidIdentifier reports whether s is an identifier the registry accepts:
// 1-63 bytes of valid UTF-8 without control characters or dots. Dots are
// excluded so resource IDs ("schema.name") are unambiguous; introspection
// skips objects whose names do not qualify.
func ValidIdentifier(s string) bool {
	if s == "" || len(s) > MaxIdentifierBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == '.' || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validText reports whether s is valid UTF-8 without control characters
// other than newline and tab, and at most max runes.
func validText(s string, max int) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}

// Truncate shortens s to at most max runes and strips control characters
// (except newline and tab). Introspection uses it for comments and
// expressions so oversized metadata degrades instead of failing.
func Truncate(s string, max int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

// ResourceID returns the canonical resource ID.
func ResourceID(schemaName, name string) string { return schemaName + "." + name }

// CapabilitiesFor derives column capabilities from its type.
func CapabilitiesFor(c Category, array bool) Capabilities {
	if array {
		return Capabilities{Filter: false, Sort: false, Aggregations: []Aggregation{AggCount}}
	}
	switch c {
	case CategoryInteger, CategoryDecimal, CategoryFloat:
		return Capabilities{Filter: true, Sort: true, Aggregations: []Aggregation{AggCount, AggSum, AggAvg, AggMin, AggMax}}
	case CategoryInterval:
		return Capabilities{Filter: true, Sort: true, Aggregations: []Aggregation{AggCount, AggSum, AggAvg, AggMin, AggMax}}
	case CategoryText, CategoryDate, CategoryTimestamp, CategoryTimestampTZ, CategoryTime, CategoryEnum:
		return Capabilities{Filter: true, Sort: true, Aggregations: []Aggregation{AggCount, AggMin, AggMax}}
	case CategoryBoolean, CategoryUUID:
		return Capabilities{Filter: true, Sort: true, Aggregations: []Aggregation{AggCount}}
	default: // json, binary, other: no comparisons or ordering in generated queries
		return Capabilities{Filter: false, Sort: false, Aggregations: []Aggregation{AggCount}}
	}
}

// Normalize validates s in place, derives IDs, positions, capabilities,
// cardinality and optionality, and sorts every collection. It returns a
// *ValidationError describing every problem found.
func Normalize(s *Snapshot) error {
	var p problems
	if s.Format != FormatV1 {
		p.add("format", "must be %q", FormatV1)
	}
	if s.Source != nil {
		if !validText(s.Source.ServerVersion, 64) {
			p.add("source.server_version", "at most 64 printable characters")
		}
		if len(s.Source.Schemas) > MaxSchemas {
			p.add("source.schemas", "at most %d schemas", MaxSchemas)
		}
		for i, sc := range s.Source.Schemas {
			if !ValidIdentifier(sc) {
				p.add(fmt.Sprintf("source.schemas[%d]", i), "invalid identifier")
			}
		}
		s.Source.Schemas = sortedUnique(s.Source.Schemas)
	}
	if s.Enums == nil {
		s.Enums = []Enum{}
	}
	if s.Resources == nil {
		s.Resources = []Resource{}
	}
	if s.Relationships == nil {
		s.Relationships = []Relationship{}
	}
	if s.Warnings == nil {
		s.Warnings = []string{}
	}
	if len(s.Warnings) > MaxWarnings {
		p.add("warnings", "at most %d warnings", MaxWarnings)
	}
	for i, w := range s.Warnings {
		if !validText(w, MaxWarningLength) {
			p.add(fmt.Sprintf("warnings[%d]", i), "at most %d printable characters", MaxWarningLength)
		}
	}

	// Enums.
	if len(s.Enums) > MaxEnums {
		p.add("enums", "at most %d enums", MaxEnums)
	}
	enums := map[string]bool{}
	for i := range s.Enums {
		e := &s.Enums[i]
		path := fmt.Sprintf("enums[%d]", i)
		if !ValidIdentifier(e.Schema) || !ValidIdentifier(e.Name) {
			p.add(path, "schema and name must be valid identifiers")
			continue
		}
		e.ID = ResourceID(e.Schema, e.Name)
		if enums[e.ID] {
			p.add(path, "duplicate enum %q", e.ID)
		}
		enums[e.ID] = true
		if len(e.Values) == 0 || len(e.Values) > MaxEnumValues {
			p.add(path+".values", "1-%d values", MaxEnumValues)
		}
		seen := map[string]bool{}
		for j, v := range e.Values {
			if v == "" || len(v) > MaxIdentifierBytes || !validText(v, MaxIdentifierBytes) || seen[v] {
				p.add(fmt.Sprintf("%s.values[%d]", path, j), "must be unique, non-empty, at most 63 bytes")
			}
			seen[v] = true
		}
		// Enum value order is significant (it is the sort order); keep it.
	}
	slices.SortFunc(s.Enums, func(a, b Enum) int { return strings.Compare(a.ID, b.ID) })

	// Resources.
	if len(s.Resources) > MaxResources {
		p.add("resources", "at most %d resources", MaxResources)
	}
	resources := map[string]*Resource{}
	for i := range s.Resources {
		normalizeResource(&s.Resources[i], fmt.Sprintf("resources[%d]", i), enums, &p)
	}
	slices.SortFunc(s.Resources, func(a, b Resource) int { return strings.Compare(a.ID, b.ID) })
	for i := range s.Resources {
		r := &s.Resources[i]
		if r.ID == "" {
			continue
		}
		if resources[r.ID] != nil {
			p.add("resources", "duplicate resource %q", r.ID)
		}
		resources[r.ID] = r
	}

	// Relationships (foreign keys only; declared ones live in overrides).
	if len(s.Relationships) > MaxRelationships {
		p.add("relationships", "at most %d relationships", MaxRelationships)
	}
	for i := range s.Relationships {
		rel := &s.Relationships[i]
		path := fmt.Sprintf("relationships[%d]", i)
		if rel.Source != "" && rel.Source != SourceForeignKey {
			p.add(path+".source", "snapshots contain foreign keys only; declare other relationships in overrides")
		}
		rel.Source = SourceForeignKey
		if !validText(rel.Description, MaxDescription) {
			p.add(path+".description", "at most %d printable characters", MaxDescription)
		}
		if err := DeriveRelationship(rel, resources, false); err != "" {
			p.add(path, "%s", err)
		}
	}
	slices.SortFunc(s.Relationships, func(a, b Relationship) int { return strings.Compare(a.ID, b.ID) })
	for i := 1; i < len(s.Relationships); i++ {
		if s.Relationships[i].ID != "" && s.Relationships[i].ID == s.Relationships[i-1].ID {
			p.add("relationships", "duplicate relationship %q", s.Relationships[i].ID)
		}
	}
	return p.err()
}

func normalizeResource(r *Resource, path string, enums map[string]bool, p *problems) {
	if !ValidIdentifier(r.Schema) || !ValidIdentifier(r.Name) {
		p.add(path, "schema and name must be valid identifiers (1-63 bytes, no dots or control characters)")
		r.ID = ""
		return
	}
	r.ID = ResourceID(r.Schema, r.Name)
	if !slices.Contains(AllResourceKinds(), r.Kind) {
		p.add(path+".kind", "unknown resource kind")
	}
	if !validText(r.Description, MaxDescription) {
		p.add(path+".description", "at most %d printable characters", MaxDescription)
	}
	if len(r.Columns) > MaxColumns {
		p.add(path+".columns", "at most %d columns", MaxColumns)
	}
	// Column order: by explicit position when every position is set,
	// otherwise the given order. Positions are then renumbered densely.
	allSet := len(r.Columns) > 0
	for _, c := range r.Columns {
		if c.Position <= 0 {
			allSet = false
		}
	}
	if allSet {
		slices.SortStableFunc(r.Columns, func(a, b Column) int { return a.Position - b.Position })
	}
	cols := map[string]bool{}
	for i := range r.Columns {
		c := &r.Columns[i]
		cp := fmt.Sprintf("%s.columns[%d]", path, i)
		c.Position = i + 1
		if !ValidIdentifier(c.Name) {
			p.add(cp+".name", "invalid identifier")
		} else if cols[c.Name] {
			p.add(cp+".name", "duplicate column %q", c.Name)
		}
		cols[c.Name] = true
		if c.Type == "" || !validText(c.Type, MaxTypeName) {
			p.add(cp+".type", "1-%d printable characters", MaxTypeName)
		}
		if !slices.Contains(AllCategories(), c.Category) {
			p.add(cp+".category", "unknown category")
		}
		if c.Category == CategoryEnum {
			if !enums[c.Enum] {
				p.add(cp+".enum", "must reference an enum in enums")
			}
		} else if c.Enum != "" {
			p.add(cp+".enum", "only allowed when category is enum")
		}
		if !validText(c.Description, MaxDescription) {
			p.add(cp+".description", "at most %d printable characters", MaxDescription)
		}
		c.Capabilities = CapabilitiesFor(c.Category, c.Array)
	}
	checkCols := func(kp string, names []string, allowEmpty bool) {
		if (!allowEmpty && len(names) == 0) || len(names) > MaxKeyColumns {
			p.add(kp, "1-%d columns", MaxKeyColumns)
		}
		seen := map[string]bool{}
		for _, n := range names {
			if !cols[n] {
				p.add(kp, "unknown column %q", n)
			}
			if seen[n] {
				p.add(kp, "column %q repeated", n)
			}
			seen[n] = true
		}
	}
	names := map[string]bool{}
	checkName := func(kp, n string) {
		if !ValidIdentifier(n) {
			p.add(kp+".name", "invalid identifier")
		}
	}
	if r.PrimaryKey != nil {
		checkName(path+".primary_key", r.PrimaryKey.Name)
		checkCols(path+".primary_key.columns", r.PrimaryKey.Columns, false)
		names[r.PrimaryKey.Name] = true
	}
	if r.UniqueKeys == nil {
		r.UniqueKeys = []Key{}
	}
	for i, k := range r.UniqueKeys {
		kp := fmt.Sprintf("%s.unique_keys[%d]", path, i)
		checkName(kp, k.Name)
		checkCols(kp+".columns", k.Columns, false)
		if names[k.Name] {
			p.add(kp+".name", "duplicate constraint name %q", k.Name)
		}
		names[k.Name] = true
	}
	slices.SortFunc(r.UniqueKeys, func(a, b Key) int { return strings.Compare(a.Name, b.Name) })
	if r.Checks == nil {
		r.Checks = []Check{}
	}
	if len(r.Checks) > MaxChecks {
		p.add(path+".checks", "at most %d checks", MaxChecks)
	}
	for i := range r.Checks {
		c := &r.Checks[i]
		kp := fmt.Sprintf("%s.checks[%d]", path, i)
		checkName(kp, c.Name)
		if c.Columns == nil {
			c.Columns = []string{}
		}
		checkCols(kp+".columns", c.Columns, true)
		if c.Expression == "" || !validText(c.Expression, MaxExpression) {
			p.add(kp+".expression", "1-%d printable characters", MaxExpression)
		}
		if names[c.Name] {
			p.add(kp+".name", "duplicate constraint name %q", c.Name)
		}
		names[c.Name] = true
	}
	slices.SortFunc(r.Checks, func(a, b Check) int { return strings.Compare(a.Name, b.Name) })
	if r.Indexes == nil {
		r.Indexes = []Index{}
	}
	if len(r.Indexes) > MaxIndexes {
		p.add(path+".indexes", "at most %d indexes", MaxIndexes)
	}
	idx := map[string]bool{}
	for i := range r.Indexes {
		x := &r.Indexes[i]
		kp := fmt.Sprintf("%s.indexes[%d]", path, i)
		checkName(kp, x.Name)
		if x.Columns == nil {
			x.Columns = []string{}
		}
		checkCols(kp+".columns", x.Columns, x.HasExpressions)
		if !ValidIdentifier(x.Method) {
			p.add(kp+".method", "invalid identifier")
		}
		if idx[x.Name] {
			p.add(kp+".name", "duplicate index name %q", x.Name)
		}
		idx[x.Name] = true
	}
	slices.SortFunc(r.Indexes, func(a, b Index) int { return strings.Compare(a.Name, b.Name) })
	if r.Columns == nil {
		r.Columns = []Column{}
	}
}

// DeriveRelationship validates rel against resources and derives its ID,
// Cardinality (unless keepCardinality) and Optional. It returns a non-empty
// reason when rel is invalid.
func DeriveRelationship(rel *Relationship, resources map[string]*Resource, keepCardinality bool) string {
	if !ValidIdentifier(rel.Name) {
		return "name must be a valid identifier"
	}
	from, to := resources[rel.From.Resource], resources[rel.To.Resource]
	if from == nil || to == nil {
		return "from.resource and to.resource must reference resources in the snapshot"
	}
	n := len(rel.From.Columns)
	if n == 0 || n > MaxKeyColumns || n != len(rel.To.Columns) {
		return fmt.Sprintf("from.columns and to.columns must have the same length (1-%d)", MaxKeyColumns)
	}
	rel.ID = rel.From.Resource + "." + rel.Name
	rel.Optional = false
	for i := range n {
		fc, tc := from.column(rel.From.Columns[i]), to.column(rel.To.Columns[i])
		if fc == nil || tc == nil {
			return "from.columns and to.columns must reference existing columns"
		}
		if fc.Category != tc.Category || fc.Array != tc.Array {
			return fmt.Sprintf("column types are incompatible (%s vs %s)", fc.Category, tc.Category)
		}
		if fc.Nullable {
			rel.Optional = true
		}
	}
	if keepCardinality {
		if rel.Cardinality != ManyToOne && rel.Cardinality != OneToOne {
			return "cardinality must be many_to_one or one_to_one"
		}
		return ""
	}
	rel.Cardinality = ManyToOne
	if from.isUnique(rel.From.Columns) {
		rel.Cardinality = OneToOne
	}
	return ""
}

func (r *Resource) column(name string) *Column {
	for i := range r.Columns {
		if r.Columns[i].Name == name {
			return &r.Columns[i]
		}
	}
	return nil
}

// isUnique reports whether cols (as a set) equal the primary key or a unique
// key of r.
func (r *Resource) isUnique(cols []string) bool {
	set := sortedUnique(cols)
	if r.PrimaryKey != nil && slices.Equal(set, sortedUnique(r.PrimaryKey.Columns)) {
		return true
	}
	for _, k := range r.UniqueKeys {
		if slices.Equal(set, sortedUnique(k.Columns)) {
			return true
		}
	}
	return false
}

// HasUniqueKey reports whether cols (as a set) are guaranteed unique in r:
// its primary key, a unique constraint, or a non-partial unique index over
// plain columns.
func (r *Resource) HasUniqueKey(cols []string) bool {
	set := sortedUnique(cols)
	return r.isUnique(cols) || slices.ContainsFunc(r.Indexes, func(ix Index) bool {
		return ix.Unique && !ix.Partial && !ix.HasExpressions && slices.Equal(set, sortedUnique(ix.Columns))
	})
}

func sortedUnique(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// ContentHash returns the SHA-256 of the canonical encoding of the schema
// content (format, enums, resources, relationships). Source and warnings are
// excluded, so re-introspecting an unchanged schema yields the same hash.
// The snapshot must be normalized.
func ContentHash(s Snapshot) string {
	b, err := json.Marshal(struct {
		Format        string         `json:"format"`
		Enums         []Enum         `json:"enums"`
		Resources     []Resource     `json:"resources"`
		Relationships []Relationship `json:"relationships"`
	}{s.Format, s.Enums, s.Resources, s.Relationships})
	if err != nil { // only plain data types: cannot happen
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Index returns resources by ID.
func (s *Snapshot) Index() map[string]*Resource {
	m := make(map[string]*Resource, len(s.Resources))
	for i := range s.Resources {
		m[s.Resources[i].ID] = &s.Resources[i]
	}
	return m
}
