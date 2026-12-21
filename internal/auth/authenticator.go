package auth

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// Principal headers asserted by the authenticated application.
const (
	HeaderTenant  = "QB-Tenant"
	HeaderSubject = "QB-Subject"
	HeaderRoles   = "QB-Roles"
)

const maxRoles = 32

var (
	subjectPattern = regexp.MustCompile(`^[A-Za-z0-9._:@|+-]{1,128}$`)
	rolePattern    = regexp.MustCompile(`^[a-z][a-z0-9_.:-]{0,63}$`)
)

// Principal is the server-derived identity of a request.
type Principal struct {
	ApplicationID string   `json:"application_id"`
	KeyID         string   `json:"key_id"`
	Tenant        string   `json:"tenant"`
	Subject       string   `json:"subject"`
	Roles         []string `json:"roles"`
	Scopes        []Scope  `json:"scopes"`
}

// HasScope reports whether the principal's key grants s.
func (p Principal) HasScope(s Scope) bool { return slices.Contains(p.Scopes, s) }

// CheckScope fails with 403 insufficient_scope when the key does not grant s.
func (p Principal) CheckScope(s Scope) error {
	if p.HasScope(s) {
		return nil
	}
	return apierror.New(http.StatusForbidden, apierror.CodeInsufficientScope,
		"API key lacks the required scope", apierror.Detail{Field: "scope", Reason: string(s)})
}

type ctxKey struct{}

// WithPrincipal stores p in ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext returns the authenticated principal, if any.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// Authenticator verifies API keys against an immutable in-memory key set.
type Authenticator struct {
	keys  map[string]KeyRecord
	now   func() time.Time
	dummy []byte
}

// NewAuthenticator builds an Authenticator from a validated key file. A nil
// or empty key set is allowed and rejects every request (fail closed).
func NewAuthenticator(kf KeyFile, now func() time.Time) *Authenticator {
	if now == nil {
		now = time.Now
	}
	keys := make(map[string]KeyRecord, len(kf.Keys))
	for _, k := range kf.Keys {
		keys[k.ID] = k
	}
	dummy, _ := hex.DecodeString(HashSecret("querybridge-dummy-secret"))
	return &Authenticator{keys: keys, now: now, dummy: dummy}
}

// KeyCount returns the number of loaded keys (for startup logs).
func (a *Authenticator) KeyCount() int { return len(a.keys) }

// Rejection describes a failed authentication. Err is sent to the client;
// Reason and KeyID are for server logs only (never the secret).
type Rejection struct {
	Err    *apierror.Error
	Reason string
	KeyID  string
}

// Authenticate derives the principal from r.
func (a *Authenticator) Authenticate(r *http.Request) (Principal, *Rejection) {
	authz := r.Header.Values("Authorization")
	if len(authz) != 1 {
		return Principal{}, &Rejection{Err: apierror.Unauthenticated(), Reason: "missing or repeated Authorization header"}
	}
	scheme, token, ok := strings.Cut(authz[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return Principal{}, &Rejection{Err: apierror.Unauthenticated(), Reason: "not a bearer token"}
	}
	keyID, secret, err := ParseToken(strings.TrimSpace(token))
	if err != nil {
		return Principal{}, &Rejection{Err: apierror.Unauthenticated(), Reason: "malformed token"}
	}

	rec, found := a.keys[keyID]
	stored := a.dummy
	if found {
		stored, _ = hex.DecodeString(rec.SecretSHA256)
	}
	presented, _ := hex.DecodeString(HashSecret(secret))
	// Compare even for unknown IDs so timing does not reveal key existence.
	match := subtle.ConstantTimeCompare(presented, stored) == 1
	switch {
	case !found:
		return Principal{}, &Rejection{Err: apierror.Unauthenticated(), Reason: "unknown key id", KeyID: keyID}
	case !match:
		return Principal{}, &Rejection{Err: apierror.Unauthenticated(), Reason: "secret mismatch", KeyID: keyID}
	case rec.Disabled:
		return Principal{}, &Rejection{Err: apierror.Unauthenticated(), Reason: "key disabled", KeyID: keyID}
	case rec.ExpiresAt != nil && !a.now().Before(*rec.ExpiresAt):
		return Principal{}, &Rejection{Err: apierror.Unauthenticated(), Reason: "key expired", KeyID: keyID}
	}

	tenant, perr := singleHeader(r, HeaderTenant)
	if perr != nil {
		return Principal{}, &Rejection{Err: perr, Reason: "bad tenant header", KeyID: keyID}
	}
	if !TenantPattern.MatchString(tenant) {
		return Principal{}, &Rejection{Err: invalidPrincipal(HeaderTenant, "must match ^[a-z][a-z0-9_]{2,31}$"),
			Reason: "bad tenant format", KeyID: keyID}
	}
	if !slices.Contains(rec.Tenants, tenant) {
		return Principal{}, &Rejection{
			Err:    apierror.New(http.StatusForbidden, apierror.CodeTenantNotAllowed, "tenant is not allowed for this API key"),
			Reason: "tenant not allowed", KeyID: keyID,
		}
	}
	subject, perr := singleHeader(r, HeaderSubject)
	if perr != nil {
		return Principal{}, &Rejection{Err: perr, Reason: "bad subject header", KeyID: keyID}
	}
	if !subjectPattern.MatchString(subject) {
		return Principal{}, &Rejection{Err: invalidPrincipal(HeaderSubject, "must be 1-128 chars of [A-Za-z0-9._:@|+-]"),
			Reason: "bad subject format", KeyID: keyID}
	}
	roles, perr := parseRoles(r)
	if perr != nil {
		return Principal{}, &Rejection{Err: perr, Reason: "bad roles header", KeyID: keyID}
	}

	return Principal{
		ApplicationID: rec.ApplicationID,
		KeyID:         rec.ID,
		Tenant:        tenant,
		Subject:       subject,
		Roles:         roles,
		Scopes:        slices.Clone(rec.Scopes),
	}, nil
}

func invalidPrincipal(field, reason string) *apierror.Error {
	return apierror.New(http.StatusBadRequest, apierror.CodeInvalidPrincipal, "invalid principal headers",
		apierror.Detail{Field: field, Reason: reason})
}

// singleHeader requires exactly one non-empty value: repeated headers are
// rejected so proxies and the gateway cannot disagree on which one wins.
func singleHeader(r *http.Request, name string) (string, *apierror.Error) {
	vals := r.Header.Values(name)
	switch {
	case len(vals) == 0 || strings.TrimSpace(vals[0]) == "":
		return "", invalidPrincipal(name, "header is required")
	case len(vals) > 1:
		return "", invalidPrincipal(name, "header must not be repeated")
	}
	return strings.TrimSpace(vals[0]), nil
}

func parseRoles(r *http.Request) ([]string, *apierror.Error) {
	vals := r.Header.Values(HeaderRoles)
	if len(vals) > 1 {
		return nil, invalidPrincipal(HeaderRoles, "header must not be repeated")
	}
	roles := []string{}
	if len(vals) == 0 || strings.TrimSpace(vals[0]) == "" {
		return roles, nil
	}
	for raw := range strings.SplitSeq(vals[0], ",") {
		role := strings.TrimSpace(raw)
		if !rolePattern.MatchString(role) {
			return nil, invalidPrincipal(HeaderRoles, "each role must match ^[a-z][a-z0-9_.:-]{0,63}$")
		}
		if !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	if len(roles) > maxRoles {
		return nil, invalidPrincipal(HeaderRoles, "at most 32 roles")
	}
	slices.Sort(roles)
	return roles, nil
}

// Middleware authenticates every request and stores the principal in the
// request context. Failures are logged with the key ID (never the secret).
func Middleware(a *Authenticator, logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, span := telemetry.Start(r.Context(), telemetry.StageAuthentication)
		p, rej := a.Authenticate(r)
		if rej != nil {
			span.End(rej.Err)
			logger.WarnContext(r.Context(), "request rejected by authentication",
				"request_id", r.Header.Get("X-Request-Id"),
				"route", telemetry.Route(r.Context()),
				"code", string(rej.Err.Code),
				"reason", rej.Reason,
				"key_id", rej.KeyID)
			apierror.Write(w, r, logger, rej.Err)
			return
		}
		span.End(nil)
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

// RequireScope rejects principals whose key lacks scope.
func RequireScope(scope Scope, logger *slog.Logger, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := FromContext(r.Context())
		if !ok {
			apierror.Write(w, r, logger, apierror.Unauthenticated())
			return
		}
		if err := p.CheckScope(scope); err != nil {
			apierror.Write(w, r, logger, err)
			return
		}
		next(w, r)
	}
}
