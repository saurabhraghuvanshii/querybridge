package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// Scope is a permission granted to an API key.
type Scope string

// Scopes. Part of the public v1 contract.
const (
	ScopeDatasourcesRead  Scope = "datasources:read"
	ScopeDatasourcesWrite Scope = "datasources:write"
	ScopeQueryGenerate    Scope = "query:generate"
	ScopeQueryExecute     Scope = "query:execute"
	ScopeSchemaRead       Scope = "schema:read"
	ScopeSchemaWrite      Scope = "schema:write"
	ScopePolicyRead       Scope = "policy:read"
	ScopePolicyWrite      Scope = "policy:write"
	ScopeAnalysisRun      Scope = "analysis:run"
)

// AllScopes lists every known scope.
func AllScopes() []Scope {
	return []Scope{ScopeDatasourcesRead, ScopeDatasourcesWrite, ScopeQueryGenerate, ScopeQueryExecute,
		ScopeSchemaRead, ScopeSchemaWrite, ScopePolicyRead, ScopePolicyWrite, ScopeAnalysisRun}
}

// KeyFileVersion is the only supported key file format version.
const KeyFileVersion = 1

var (
	// TenantPattern matches tenant identifiers (shared with the fixture schema).
	TenantPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{2,31}$`)
	appIDPattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{2,63}$`)
)

// KeyRecord is one API key entry. It holds only a hash of the secret, so a
// leaked key file does not reveal usable credentials.
type KeyRecord struct {
	ID            string     `json:"id"`
	ApplicationID string     `json:"application_id"`
	SecretSHA256  string     `json:"secret_sha256"`
	Tenants       []string   `json:"tenants"`
	Scopes        []Scope    `json:"scopes"`
	Disabled      bool       `json:"disabled,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	Description   string     `json:"description,omitempty"`
}

// KeyFile is the on-disk key store format.
type KeyFile struct {
	Version int         `json:"version"`
	Keys    []KeyRecord `json:"keys"`
}

// ErrInvalidKeyFile wraps every key file validation failure.
var ErrInvalidKeyFile = errors.New("invalid API key file")

const maxKeyFileBytes = 1 << 20

// LoadKeyFile reads and validates a key file. Unknown fields are rejected.
func LoadKeyFile(path string) (KeyFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return KeyFile{}, fmt.Errorf("%w: %v", ErrInvalidKeyFile, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return KeyFile{}, fmt.Errorf("%w: %v", ErrInvalidKeyFile, err)
	}
	if len(data) > maxKeyFileBytes {
		return KeyFile{}, fmt.Errorf("%w: file exceeds 1 MiB", ErrInvalidKeyFile)
	}
	return ParseKeyFile(data)
}

// ParseKeyFile decodes and validates key file content.
func ParseKeyFile(data []byte) (KeyFile, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var kf KeyFile
	if err := dec.Decode(&kf); err != nil {
		return KeyFile{}, fmt.Errorf("%w: %v", ErrInvalidKeyFile, err)
	}
	if dec.More() {
		return KeyFile{}, fmt.Errorf("%w: trailing data", ErrInvalidKeyFile)
	}
	if err := kf.Validate(); err != nil {
		return KeyFile{}, err
	}
	return kf, nil
}

// Validate checks structural rules. Errors identify the key by ID only.
func (kf KeyFile) Validate() error {
	if kf.Version != KeyFileVersion {
		return fmt.Errorf("%w: version must be %d", ErrInvalidKeyFile, KeyFileVersion)
	}
	seen := map[string]bool{}
	for i, k := range kf.Keys {
		where := fmt.Sprintf("keys[%d]", i)
		if !keyIDPattern.MatchString(k.ID) {
			return fmt.Errorf("%w: %s.id must be 16 lowercase hex chars", ErrInvalidKeyFile, where)
		}
		where = fmt.Sprintf("key %s", k.ID)
		if seen[k.ID] {
			return fmt.Errorf("%w: duplicate %s", ErrInvalidKeyFile, where)
		}
		seen[k.ID] = true
		if !appIDPattern.MatchString(k.ApplicationID) {
			return fmt.Errorf("%w: %s: invalid application_id", ErrInvalidKeyFile, where)
		}
		if !hashPattern.MatchString(k.SecretSHA256) {
			return fmt.Errorf("%w: %s: secret_sha256 must be 64 lowercase hex chars", ErrInvalidKeyFile, where)
		}
		if len(k.Tenants) == 0 {
			// No wildcard tenants: every key must list its tenants explicitly.
			return fmt.Errorf("%w: %s: at least one tenant is required", ErrInvalidKeyFile, where)
		}
		for _, t := range k.Tenants {
			if !TenantPattern.MatchString(t) {
				return fmt.Errorf("%w: %s: invalid tenant %q", ErrInvalidKeyFile, where, t)
			}
		}
		if len(k.Scopes) == 0 {
			return fmt.Errorf("%w: %s: at least one scope is required", ErrInvalidKeyFile, where)
		}
		for _, s := range k.Scopes {
			if !slices.Contains(AllScopes(), s) {
				return fmt.Errorf("%w: %s: unknown scope %q", ErrInvalidKeyFile, where, s)
			}
		}
	}
	return nil
}

// WriteKeyFile atomically writes kf to path (temp file + rename). The file
// holds only hashes, so it is world-readable (0644) to allow a non-root
// container user to read a bind-mounted copy.
func WriteKeyFile(path string, kf KeyFile) error {
	if err := kf.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(kf, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".api-keys-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
