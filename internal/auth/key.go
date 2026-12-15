// Package auth authenticates integrating applications and derives the
// request principal. Identity is established only from server-verified
// inputs: an API key that maps to an application, and principal headers the
// application asserts within the tenants that key allows. Request bodies are
// never a source of identity.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

// TokenPrefix marks QueryBridge API keys so secret scanners can detect them.
const TokenPrefix = "qbk_"

const (
	keyIDBytes  = 8  // 16 hex chars
	secretBytes = 32 // 256-bit secret, 43 base64url chars
)

var (
	keyIDPattern  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	secretPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	hashPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ErrMalformedToken is returned for tokens that do not match the format.
var ErrMalformedToken = errors.New("malformed API key")

// ParseToken splits "qbk_<keyid>.<secret>" into its parts.
func ParseToken(token string) (keyID, secret string, err error) {
	rest, ok := strings.CutPrefix(token, TokenPrefix)
	if !ok {
		return "", "", ErrMalformedToken
	}
	keyID, secret, ok = strings.Cut(rest, ".")
	if !ok || !keyIDPattern.MatchString(keyID) || !secretPattern.MatchString(secret) {
		return "", "", ErrMalformedToken
	}
	return keyID, secret, nil
}

// HashSecret returns the hex SHA-256 of a secret. A fast hash is appropriate
// because secrets are 256-bit random values, not human-chosen passwords.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// GeneratedKey is a new API key. Token is shown to the operator once and is
// never stored; only SecretSHA256 is persisted.
type GeneratedKey struct {
	Token        string
	KeyID        string
	SecretSHA256 string
}

// GenerateKey creates a random API key using crypto/rand.
func GenerateKey() (GeneratedKey, error) {
	id := make([]byte, keyIDBytes)
	secret := make([]byte, secretBytes)
	if _, err := rand.Read(id); err != nil {
		return GeneratedKey{}, err
	}
	if _, err := rand.Read(secret); err != nil {
		return GeneratedKey{}, err
	}
	keyID := hex.EncodeToString(id)
	sec := base64.RawURLEncoding.EncodeToString(secret)
	return GeneratedKey{
		Token:        TokenPrefix + keyID + "." + sec,
		KeyID:        keyID,
		SecretSHA256: HashSecret(sec),
	}, nil
}
