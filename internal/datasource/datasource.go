// Package datasource manages registered datasources: tenant-scoped metadata
// describing a database QueryBridge can generate queries for. It stores no
// customer data and no secrets — execution credentials are referenced, not
// stored.
package datasource

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Kind is the datasource technology. Each kind is served by an adapter
// (internal/adapter); which kinds exist depends on the gateway build.
type Kind string

// KindInfo is what registration needs to know about a kind.
type KindInfo struct {
	// Discovery: the gateway can introspect the schema itself.
	Discovery bool
	// TenantScope: queries can be restricted by tenant_column.
	TenantScope bool
	// Execution: the gateway can run queries itself.
	Execution bool
}

// Kinds maps the available kinds to their properties.
type Kinds map[Kind]KindInfo

// names returns the kinds, sorted.
func (k Kinds) names() string {
	out := make([]string, 0, len(k))
	for name := range k {
		out = append(out, string(name))
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// check returns the problems of using these settings with kind.
func (k Kinds) check(kind Kind, introspectionRef, tenantColumn *string) []apierror.Detail {
	info, ok := k[kind]
	if !ok {
		return []apierror.Detail{{Field: "kind", Reason: "must be one of: " + k.names()}}
	}
	var out []apierror.Detail
	if introspectionRef != nil && !info.Discovery {
		out = append(out, apierror.Detail{Field: "introspection_credential_ref",
			Reason: "the gateway cannot introspect " + string(kind) + " datasources; upload a schema snapshot instead"})
	}
	if tenantColumn != nil && !info.TenantScope {
		out = append(out, apierror.Detail{Field: "tenant_column",
			Reason: string(kind) + " datasources cannot restrict queries to one tenant"})
	}
	return out
}

// Mode controls whether the gateway may execute queries for a datasource.
type Mode string

const (
	KindPostgreSQL     Kind = "postgresql"
	ModeGenerationOnly Mode = "generation_only"
	ModeExecution      Mode = "execution"
)

var (
	idPattern            = regexp.MustCompile(`^ds_[0-9a-f]{32}$`)
	namePattern          = regexp.MustCompile(`^[a-z][a-z0-9_-]{2,63}$`)
	credentialRefPattern = regexp.MustCompile(`^(env|file|vault):[A-Za-z0-9_./-]{1,200}$`)
)

const maxDescription = 500

// Datasource is a registered datasource.
type Datasource struct {
	ID            string  `json:"id"`
	TenantID      string  `json:"tenant_id"`
	Name          string  `json:"name"`
	Kind          Kind    `json:"kind"`
	Mode          Mode    `json:"mode"`
	CredentialRef *string `json:"credential_ref"`
	// IntrospectionCredentialRef lets the gateway introspect the schema
	// (phase 03). Tenant-namespaced; see internal/credentials.
	IntrospectionCredentialRef *string `json:"introspection_credential_ref"`
	// TenantColumn, when set, scopes every compiled query to the
	// principal's tenant (phase 05). See internal/pgsql.
	TenantColumn     *string   `json:"tenant_column"`
	Description      string    `json:"description"`
	CreatedByApp     string    `json:"created_by_application"`
	CreatedBySubject string    `json:"created_by_subject"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// CreateRequest is the POST /v1/datasources body. There is deliberately no
// tenant field: the tenant comes from the authenticated principal.
type CreateRequest struct {
	Name          string  `json:"name"`
	Kind          Kind    `json:"kind"`
	Mode          Mode    `json:"mode,omitempty"`
	CredentialRef *string `json:"credential_ref,omitempty"`
	// IntrospectionCredentialRef is allowed in every mode: introspection
	// reads catalog metadata only.
	IntrospectionCredentialRef *string `json:"introspection_credential_ref,omitempty"`
	TenantColumn               *string `json:"tenant_column,omitempty"`
	Description                string  `json:"description,omitempty"`
}

// tenantColumnDetail validates a tenant column name (registry identifier
// rules). Whether the column exists is checked when queries are compiled.
func tenantColumnDetail(col *string) *apierror.Detail {
	if col == nil || schema.ValidIdentifier(*col) {
		return nil
	}
	return &apierror.Detail{Field: "tenant_column", Reason: "must be a column name of 1-63 bytes without dots or control characters"}
}

// refDetail validates a credential reference against the tenant namespace.
func refDetail(field, tenant string, ref *string) *apierror.Detail {
	if ref == nil {
		return nil
	}
	err := credentials.Check(tenant, *ref)
	if err == nil && credentialRefPattern.MatchString(*ref) {
		return nil
	}
	reason := "must be env:" + credentials.EnvPrefix(tenant) + "<NAME> or file:" + tenant + "/<name>; never a secret"
	if errors.Is(err, credentials.ErrUnsupported) {
		reason = "vault references are not supported yet"
	}
	return &apierror.Detail{Field: field, Reason: reason}
}

// Validate normalises defaults and checks every field. executionEnabled
// reflects gateway configuration; execution-mode datasources are refused
// while execution is disabled (fail closed). kinds are the available kinds.
func (c *CreateRequest) Validate(executionEnabled bool, tenant string, kinds Kinds) *apierror.Error {
	if c.Mode == "" {
		c.Mode = ModeGenerationOnly
	}
	var details []apierror.Detail
	if !namePattern.MatchString(c.Name) {
		details = append(details, apierror.Detail{Field: "name", Reason: "must match ^[a-z][a-z0-9_-]{2,63}$"})
	}
	details = append(details, kinds.check(c.Kind, c.IntrospectionCredentialRef, c.TenantColumn)...)
	switch c.Mode {
	case ModeGenerationOnly:
		if c.CredentialRef != nil {
			details = append(details, apierror.Detail{Field: "credential_ref",
				Reason: "not allowed for generation_only datasources (no credentials are needed)"})
		}
	case ModeExecution:
		if c.CredentialRef == nil || !credentialRefPattern.MatchString(*c.CredentialRef) {
			details = append(details, apierror.Detail{Field: "credential_ref",
				Reason: "required for execution mode; must be env:" + credentials.EnvPrefix(tenant) + "<NAME> or file:" + tenant + "/<name>, never a secret"})
		} else if executionEnabled {
			if d := refDetail("credential_ref", tenant, c.CredentialRef); d != nil {
				details = append(details, *d)
			}
		}
		if info, ok := kinds[c.Kind]; ok && executionEnabled && !info.Execution {
			details = append(details, apierror.Detail{Field: "mode",
				Reason: "the gateway cannot execute queries on " + string(c.Kind) + " datasources; use generation_only"})
		}
	default:
		details = append(details, apierror.Detail{Field: "mode", Reason: "must be generation_only or execution"})
	}
	if len([]rune(c.Description)) > maxDescription {
		details = append(details, apierror.Detail{Field: "description", Reason: "at most 500 characters"})
	}
	if d := refDetail("introspection_credential_ref", tenant, c.IntrospectionCredentialRef); d != nil {
		details = append(details, *d)
	}
	if d := tenantColumnDetail(c.TenantColumn); d != nil {
		details = append(details, *d)
	}
	if len(details) > 0 {
		return apierror.InvalidRequest("invalid datasource", details...)
	}
	if c.Mode == ModeExecution && !executionEnabled {
		return apierror.New(403, apierror.CodeExecutionDisabled,
			"query execution is disabled on this gateway; register the datasource in generation_only mode")
	}
	return nil
}

// UpdateRequest is the PATCH /v1/datasources/{id} body. Absent fields are
// unchanged; null clears introspection_credential_ref or tenant_column.
type UpdateRequest struct {
	Description                *string         `json:"description,omitempty"`
	IntrospectionCredentialRef json.RawMessage `json:"introspection_credential_ref,omitempty"`
	TenantColumn               json.RawMessage `json:"tenant_column,omitempty"`
}

// Update is a validated change set.
type Update struct {
	Description *string
	// SetIntrospectionRef reports whether IntrospectionRef should be
	// written (nil clears it).
	SetIntrospectionRef bool
	IntrospectionRef    *string
	// SetTenantColumn reports whether TenantColumn should be written (nil
	// clears it).
	SetTenantColumn bool
	TenantColumn    *string
}

// Validate checks the request for tenant and returns the change set.
func (u UpdateRequest) Validate(tenant string) (Update, *apierror.Error) {
	var out Update
	var details []apierror.Detail
	if u.Description == nil && u.IntrospectionCredentialRef == nil && u.TenantColumn == nil {
		return out, apierror.InvalidRequest("no updatable fields in request body",
			apierror.Detail{Field: "body", Reason: "set description, introspection_credential_ref and/or tenant_column"})
	}
	if u.Description != nil {
		if len([]rune(*u.Description)) > maxDescription {
			details = append(details, apierror.Detail{Field: "description", Reason: "at most 500 characters"})
		}
		out.Description = u.Description
	}
	if u.IntrospectionCredentialRef != nil {
		out.SetIntrospectionRef = true
		if string(u.IntrospectionCredentialRef) != "null" {
			var ref string
			if err := json.Unmarshal(u.IntrospectionCredentialRef, &ref); err != nil {
				details = append(details, apierror.Detail{Field: "introspection_credential_ref", Reason: "must be a string or null"})
			} else {
				out.IntrospectionRef = &ref
				if d := refDetail("introspection_credential_ref", tenant, &ref); d != nil {
					details = append(details, *d)
				}
			}
		}
	}
	if u.TenantColumn != nil {
		out.SetTenantColumn = true
		if string(u.TenantColumn) != "null" {
			var col string
			if err := json.Unmarshal(u.TenantColumn, &col); err != nil {
				details = append(details, apierror.Detail{Field: "tenant_column", Reason: "must be a string or null"})
			} else {
				out.TenantColumn = &col
				if d := tenantColumnDetail(&col); d != nil {
					details = append(details, *d)
				}
			}
		}
	}
	if len(details) > 0 {
		return Update{}, apierror.InvalidRequest("invalid datasource update", details...)
	}
	return out, nil
}

// CheckKind checks u against the kind of the datasource it applies to.
func (u Update) CheckKind(kind Kind, kinds Kinds) *apierror.Error {
	if u.IntrospectionRef == nil && u.TenantColumn == nil {
		return nil // clearing a setting is always allowed
	}
	if details := kinds.check(kind, u.IntrospectionRef, u.TenantColumn); len(details) > 0 {
		return apierror.InvalidRequest("invalid datasource update", details...)
	}
	return nil
}

// ValidID reports whether id has the datasource ID format.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// NewID returns a random datasource ID.
func NewID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "ds_" + hex.EncodeToString(b), nil
}

// Store errors.
var (
	ErrNotFound = errors.New("datasource not found")
	ErrConflict = errors.New("datasource name already exists for tenant")
)

// ListOptions paginates List. After is the last ID of the previous page.
type ListOptions struct {
	Limit int
	After string
}

// Store persists datasources. Every method is scoped by tenant: there is no
// way to read or write another tenant's datasource through this interface.
type Store interface {
	Create(ctx context.Context, ds Datasource) (Datasource, error)
	Get(ctx context.Context, tenantID, id string) (Datasource, error)
	List(ctx context.Context, tenantID string, opts ListOptions) (items []Datasource, next string, err error)
	Update(ctx context.Context, tenantID, id string, u Update) (Datasource, error)
}
