package schema

import (
	"context"
	"errors"
	"time"
)

// Snapshot creation methods.
const (
	MethodIntrospection = "introspection"
	MethodUpload        = "upload"
)

// Registry errors.
var (
	// ErrNotFound: no such datasource (for this tenant), snapshot version or
	// no snapshot at all.
	ErrNotFound = errors.New("schema: not found")
	// ErrRevisionConflict: overrides changed since the caller read them.
	ErrRevisionConflict = errors.New("schema: overrides revision conflict")
	// ErrIntegrity: a stored document no longer matches its content hash.
	ErrIntegrity = errors.New("schema: stored snapshot failed integrity check")
)

// SnapshotMeta summarizes a stored snapshot.
type SnapshotMeta struct {
	DatasourceID      string    `json:"datasource_id"`
	Version           int       `json:"version"`
	ContentSHA256     string    `json:"content_sha256"`
	Format            string    `json:"format"`
	Method            string    `json:"method"`
	ResourceCount     int       `json:"resource_count"`
	RelationshipCount int       `json:"relationship_count"`
	WarningCount      int       `json:"warning_count"`
	CreatedByApp      string    `json:"created_by_application"`
	CreatedBySubject  string    `json:"created_by_subject"`
	CreatedAt         time.Time `json:"created_at"`
}

// SnapshotRecord is a stored snapshot with its document.
type SnapshotRecord struct {
	SnapshotMeta
	Document Snapshot `json:"document"`
}

// OverridesRecord is the stored overrides of a datasource. Revision 0 means
// none have been stored yet.
type OverridesRecord struct {
	DatasourceID     string     `json:"datasource_id"`
	Revision         int        `json:"revision"`
	Overrides        Overrides  `json:"overrides"`
	UpdatedByApp     *string    `json:"updated_by_application"`
	UpdatedBySubject *string    `json:"updated_by_subject"`
	UpdatedAt        *time.Time `json:"updated_at"`
}

// Actor identifies who made a change (from the authenticated principal).
type Actor struct{ App, Subject string }

// Registry stores snapshots and overrides. Every method is scoped by tenant:
// a datasource of another tenant behaves exactly like a missing one.
type Registry interface {
	// PutSnapshot stores a normalized snapshot as the next version. If its
	// content hash equals the latest version's, nothing is stored and the
	// latest version is returned with created=false.
	PutSnapshot(ctx context.Context, tenant, datasourceID, method string, doc Snapshot, by Actor) (meta SnapshotMeta, created bool, err error)
	// GetSnapshot returns one version; version 0 means the latest.
	GetSnapshot(ctx context.Context, tenant, datasourceID string, version int) (SnapshotRecord, error)
	// ListSnapshots returns up to limit versions, newest first, older than
	// before (0: from the latest). next is the cursor for the next page.
	ListSnapshots(ctx context.Context, tenant, datasourceID string, limit, before int) (items []SnapshotMeta, next int, err error)
	GetOverrides(ctx context.Context, tenant, datasourceID string) (OverridesRecord, error)
	// PutOverrides replaces overrides if expectedRevision is current.
	PutOverrides(ctx context.Context, tenant, datasourceID string, expectedRevision int, o Overrides, by Actor) (OverridesRecord, error)
}

func metaFor(datasourceID string, version int, method string, doc Snapshot, by Actor) SnapshotMeta {
	return SnapshotMeta{
		DatasourceID: datasourceID, Version: version, ContentSHA256: ContentHash(doc), Format: doc.Format,
		Method: method, ResourceCount: len(doc.Resources), RelationshipCount: len(doc.Relationships),
		WarningCount: len(doc.Warnings), CreatedByApp: by.App, CreatedBySubject: by.Subject,
	}
}
