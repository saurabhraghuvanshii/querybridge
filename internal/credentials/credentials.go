// Package credentials resolves tenant-namespaced credential references for
// gateway-side schema introspection and query execution.
//
// A datasource stores only a reference; the secret (a PostgreSQL DSN) is
// provisioned by the gateway operator. References are confined to the
// registering tenant's namespace so a tenant cannot point the gateway at the
// gateway's own configuration or at another tenant's credentials:
//
//	env:QB_DSN_<TENANT>__<NAME>   e.g. env:QB_DSN_ALPHA_OUTFITTERS__SHOP
//	file:<tenant>/<name>          relative to QB_CREDENTIALS_DIR, e.g. file:alpha_outfitters/shop
//
// <TENANT> is the tenant ID upper-cased. <NAME> is [A-Z0-9]+ groups joined
// by single underscores, which keeps the split between tenant and name
// unambiguous. vault: references are recognised but not supported yet and
// fail closed.
package credentials

import (
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

// Errors. Messages never include secret values.
var (
	ErrInvalidRef  = errors.New("credentials: reference is not in the tenant's namespace")
	ErrUnsupported = errors.New("credentials: reference scheme is not supported")
	ErrUnavailable = errors.New("credentials: referenced secret is not available")
)

// MaxSecretBytes bounds secrets read from files or the environment.
const MaxSecretBytes = 4096

var (
	envNamePattern  = regexp.MustCompile(`^[A-Z0-9]+(_[A-Z0-9]+)*$`)
	fileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// EnvPrefix returns the environment variable prefix for tenant.
func EnvPrefix(tenant string) string { return "QB_DSN_" + strings.ToUpper(tenant) + "__" }

// Check validates that ref belongs to tenant's namespace and uses a
// supported scheme. It does not resolve the secret.
func Check(tenant, ref string) error {
	scheme, rest, ok := strings.Cut(ref, ":")
	if !ok || tenant == "" {
		return ErrInvalidRef
	}
	switch scheme {
	case "env":
		name, ok := strings.CutPrefix(rest, EnvPrefix(tenant))
		if !ok || !envNamePattern.MatchString(name) {
			return ErrInvalidRef
		}
		return nil
	case "file":
		dir, name, ok := strings.Cut(rest, "/")
		if !ok || dir != tenant || !fileNamePattern.MatchString(name) {
			return ErrInvalidRef
		}
		return nil
	case "vault":
		return ErrUnsupported
	default:
		return ErrInvalidRef
	}
}

// Resolver resolves references to secrets.
type Resolver struct {
	// Dir is QB_CREDENTIALS_DIR; file: references fail when empty.
	Dir string
	// LookupEnv defaults to os.LookupEnv.
	LookupEnv func(string) (string, bool)
}

// Resolve returns the secret referenced by ref after re-checking the tenant
// namespace (defence in depth: stored references are checked again on use).
func (r Resolver) Resolve(tenant, ref string) (string, error) {
	if err := Check(tenant, ref); err != nil {
		return "", err
	}
	scheme, rest, _ := strings.Cut(ref, ":")
	var secret string
	switch scheme {
	case "env":
		lookup := r.LookupEnv
		if lookup == nil {
			lookup = os.LookupEnv
		}
		v, ok := lookup(rest)
		if !ok {
			return "", ErrUnavailable
		}
		secret = v
	case "file":
		if r.Dir == "" {
			return "", ErrUnavailable
		}
		// os.Root confines the open to Dir, including through symlinks.
		root, err := os.OpenRoot(r.Dir)
		if err != nil {
			return "", ErrUnavailable
		}
		defer func() { _ = root.Close() }()
		f, err := root.Open(rest)
		if err != nil {
			return "", ErrUnavailable
		}
		defer func() { _ = f.Close() }()
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			return "", ErrUnavailable
		}
		b, err := io.ReadAll(io.LimitReader(f, MaxSecretBytes+1))
		if err != nil {
			return "", ErrUnavailable
		}
		secret = string(b)
	default:
		return "", ErrUnsupported
	}
	secret = strings.TrimSpace(secret)
	if secret == "" || len(secret) > MaxSecretBytes {
		return "", ErrUnavailable
	}
	return secret, nil
}
