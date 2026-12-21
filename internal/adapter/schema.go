package adapter

import (
	"errors"
	"slices"

	"github.com/saurabhraghuvanshii/querybridge/internal/ir"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Schema is the structural view adapters compile against: resources with
// all of their columns and keys (from the snapshot, including columns hidden
// by overrides, such as a tenant column) and relationships (from the
// effective schema, including declared ones).
type Schema struct {
	resources map[string]*schema.Resource
	rels      map[string]*schema.EffectiveRelationship
}

// NewSchema pairs a normalized snapshot with the effective schema merged
// from it. It fails if eff was not derived from snap.
func NewSchema(snap *schema.Snapshot, eff *schema.Effective) (*Schema, error) {
	if eff.SnapshotSHA256 != schema.ContentHash(*snap) {
		return nil, errors.New("adapter: effective schema was not derived from this snapshot")
	}
	s := &Schema{resources: snap.Index(), rels: map[string]*schema.EffectiveRelationship{}}
	for i := range eff.Relationships {
		s.rels[eff.Relationships[i].ID] = &eff.Relationships[i]
	}
	return s, nil
}

// Resource returns the resource with this ID, or nil.
func (s *Schema) Resource(id string) *schema.Resource { return s.resources[id] }

// HasColumn reports whether resource has column, hidden or not.
func (s *Schema) HasColumn(resource, column string) bool {
	r := s.resources[resource]
	return r != nil && slices.ContainsFunc(r.Columns, func(c schema.Column) bool { return c.Name == column })
}

// Hop is one relationship step seen from the resource it starts at.
type Hop struct {
	Relationship string
	// Target is the resource reached.
	Target string
	// Here and There are the paired key columns on the starting resource
	// and on Target.
	Here, There []string
	// Unique reports whether There is a primary or unique key of Target.
	Unique bool
	// ForeignKey reports whether the step follows a database foreign key
	// from the referencing side, whose target a relational database
	// guarantees to be unique.
	ForeignKey bool
}

// Follow resolves st from resource. path locates the step in errors.
func (s *Schema) Follow(resource string, st ir.Step, path string) (Hop, error) {
	mismatch := func(msg string) (Hop, error) {
		return Hop{}, &Error{Path: path, Code: CodeSchemaMismatch, Message: msg}
	}
	rel := s.rels[st.Relationship]
	if rel == nil {
		return mismatch("relationship " + st.Relationship + " is not in the schema")
	}
	h := Hop{Relationship: rel.ID}
	switch {
	case st.Direction == ir.Forward && rel.From.Resource == resource:
		h.Target, h.Here, h.There = rel.To.Resource, rel.From.Columns, rel.To.Columns
		h.ForeignKey = rel.Source == schema.SourceForeignKey
	case st.Direction == ir.Reverse && rel.To.Resource == resource:
		h.Target, h.Here, h.There = rel.From.Resource, rel.To.Columns, rel.From.Columns
	default:
		return mismatch("relationship does not connect")
	}
	t := s.resources[h.Target]
	if t == nil {
		return mismatch("resource " + h.Target + " is not in the snapshot")
	}
	h.Unique = t.HasUniqueKey(h.There)
	return h, nil
}

// UnsafeJoin is the error for following h as a to-one step when nothing
// proves that it reaches at most one row.
func UnsafeJoin(h Hop, path string) *Error {
	return &Error{Path: path, Code: CodeUnsafeJoin,
		Message: "relationship " + h.Relationship + " is not backed by a unique key on " + h.Target + ", so following it could duplicate rows"}
}

// CheckTenant returns a CodeTenantScope error if tenant is set and resource
// has no such column: it must then not be read at all.
func (s *Schema) CheckTenant(tenant *TenantScope, resource, path string) error {
	if tenant == nil || s.HasColumn(resource, tenant.Column) {
		return nil
	}
	return &Error{Path: path, Code: CodeTenantScope,
		Message: resource + ` has no tenant column "` + tenant.Column + `"; it cannot be queried with tenant scoping`}
}

// CheckTextTenant is CheckTenant for languages that do not convert types:
// comparing a non-text column with the tenant's name could never match, or
// would fail when the query runs.
func (s *Schema) CheckTextTenant(tenant *TenantScope, resource, path string) error {
	if err := s.CheckTenant(tenant, resource, path); err != nil || tenant == nil {
		return err
	}
	for _, c := range s.resources[resource].Columns {
		if c.Name == tenant.Column && !c.Array && (c.Category == schema.CategoryText || c.Category == schema.CategoryEnum) {
			return nil
		}
	}
	return &Error{Path: path, Code: CodeTenantScope,
		Message: `the tenant column "` + tenant.Column + `" of ` + resource + " is not a text column"}
}
