package share

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"strings"
)

// Link tokens (design 1.4): the public id lid (12 lower-case base32
// characters, 60 random bits) names the link; the secret (32 random bytes,
// base64url without padding = 43 characters) proves possession. Only
// sha256(secret) is stored. Guest session cookies use the same secret
// format.

const (
	// LIDLen is the length of a public link id.
	LIDLen = 12
	// SecretLen is the length of an encoded secret.
	SecretLen = 43
)

var lidEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// NewLID returns a random public link id.
func NewLID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return lidEncoding.EncodeToString(b[:])[:LIDLen]
}

// ValidLID reports whether s is a well-formed public link id.
func ValidLID(s string) bool {
	if len(s) != LIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

// NewSecret returns a random secret (link secret or session cookie value).
func NewSecret() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// ValidSecret reports whether s has the secret format.
func ValidSecret(s string) bool {
	if len(s) != SecretLen || strings.ContainsAny(s, "=+/") {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil
}

// Hash is sha256(secret).
func Hash(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// HashMatches compares sha256(secret) with a stored hash in constant time.
func HashMatches(secret string, stored []byte) bool {
	h := Hash(secret)
	return len(stored) == len(h) && subtle.ConstantTimeCompare(h, stored) == 1
}
