package googleid

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// keys is a test signer with a JWKS endpoint.
type keys struct {
	priv *rsa.PrivateKey
	kid  string
	ts   *httptest.Server
	fail bool
}

func newKeys(t *testing.T) *keys {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	k := &keys{priv: priv, kid: "k1"}
	k.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if k.fail {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		b64 := base64.RawURLEncoding.EncodeToString
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": k.kid,
			"n": b64(priv.N.Bytes()), "e": b64(big.NewInt(int64(priv.E)).Bytes()),
		}}})
	}))
	t.Cleanup(k.ts.Close)
	return k
}

func (k *keys) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	b64 := base64.RawURLEncoding.EncodeToString
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": k.kid})
	c, _ := json.Marshal(claims)
	head := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(head))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return head + "." + b64(sig)
}

func claims(mod func(map[string]any)) map[string]any {
	now := time.Now()
	c := map[string]any{
		"iss": "https://accounts.google.com", "aud": "web-client", "sub": "1234567890",
		"email": "Person@Example.com", "email_verified": true, "name": "Person",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	}
	if mod != nil {
		mod(c)
	}
	return c
}

func TestVerify(t *testing.T) {
	k := newKeys(t)
	v, err := New(Options{Audiences: []string{"other-client", "web-client"}, CertsURL: k.ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := v.Verify(ctx, k.sign(t, claims(nil)))
	if err != nil {
		t.Fatal(err)
	}
	if id != (Identity{Subject: "1234567890", Email: "person@example.com", Name: "Person"}) {
		t.Fatalf("identity = %+v", id)
	}
	if _, err := v.Verify(ctx, k.sign(t, claims(func(c map[string]any) { c["iss"] = "accounts.google.com"; c["email_verified"] = "true" }))); err != nil {
		t.Fatalf("short issuer, string email_verified: %v", err)
	}

	bad := map[string]func(map[string]any){
		"other audience":   func(c map[string]any) { c["aud"] = "someone-else" },
		"other issuer":     func(c map[string]any) { c["iss"] = "https://evil.example" },
		"expired":          func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() },
		"future iat":       func(c map[string]any) { c["iat"] = time.Now().Add(time.Hour).Unix() },
		"no subject":       func(c map[string]any) { delete(c, "sub") },
		"no email":         func(c map[string]any) { delete(c, "email") },
		"unverified email": func(c map[string]any) { c["email_verified"] = false },
	}
	for name, mod := range bad {
		if _, err := v.Verify(ctx, k.sign(t, claims(mod))); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	// A token signed by another key, a tampered payload, garbage.
	other := newKeys(t)
	if _, err := v.Verify(ctx, other.sign(t, claims(nil))); !errors.Is(err, ErrInvalid) {
		t.Errorf("foreign key: %v", err)
	}
	tok := k.sign(t, claims(nil))
	parts := strings.Split(tok, ".")
	forged, _ := json.Marshal(claims(func(c map[string]any) { c["sub"] = "victim" }))
	if _, err := v.Verify(ctx, parts[0]+"."+base64.RawURLEncoding.EncodeToString(forged)+"."+parts[2]); !errors.Is(err, ErrInvalid) {
		t.Errorf("tampered: %v", err)
	}
	for _, g := range []string{"", "a.b", "a.b.c", strings.Repeat("x.", 5000) + "x"} {
		if _, err := v.Verify(ctx, g); !errors.Is(err, ErrInvalid) {
			t.Errorf("garbage %q: %v", g[:min(len(g), 10)], err)
		}
	}
}

func TestVerifyKeyFetchFailureIsNotInvalid(t *testing.T) {
	k := newKeys(t)
	k.fail = true
	v, err := New(Options{Audiences: []string{"web-client"}, CertsURL: k.ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.Verify(context.Background(), k.sign(t, claims(nil)))
	if err == nil || errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want a fetch error", err)
	}
}

func TestNewNeedsAudience(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("no audience accepted")
	}
}
