package mcp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// ErrNoKey: connector secrets need MCP_ENCRYPTION_KEY.
var ErrNoKey = errors.New("MCP_ENCRYPTION_KEY is not set")

// errUnseal: the secret was written with another key (or is damaged).
var errUnseal = errors.New("the stored secret cannot be read (was MCP_ENCRYPTION_KEY changed?)")

// Sealer encrypts connector secrets with AES-256-GCM. The additional data
// binds a secret to where it is stored, so a row's secret cannot be moved
// to another connector (with another URL). A nil Sealer refuses secrets.
type Sealer struct{ aead cipher.AEAD }

const sealVersion = 1

// ParseKey decodes a 32-byte key in hex or base64.
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	for _, e := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := e.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("must be 32 random bytes in hex or base64 (openssl rand -base64 32)")
}

// NewSealer returns a sealer for a 32-byte key.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, errors.New("the key must be 32 bytes")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &Sealer{a}, nil
}

func (s *Sealer) seal(v any, ad string) ([]byte, error) {
	if s == nil {
		return nil, ErrNoKey
	}
	plain, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+s.aead.NonceSize(), 1+s.aead.NonceSize()+len(plain)+s.aead.Overhead())
	out[0] = sealVersion
	_, _ = rand.Read(out[1:])
	return s.aead.Seal(out, out[1:], plain, []byte(ad)), nil
}

func (s *Sealer) open(b []byte, ad string, v any) error {
	if s == nil {
		return ErrNoKey
	}
	n := 1 + s.aead.NonceSize()
	if len(b) < n || b[0] != sealVersion {
		return errUnseal
	}
	plain, err := s.aead.Open(nil, b[1:n], b[n:], []byte(ad))
	if err != nil {
		return errUnseal
	}
	return json.Unmarshal(plain, v)
}
