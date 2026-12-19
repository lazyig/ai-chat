// Package googleid verifies Google ID tokens (Sign in with Google on
// Android: Credential Manager) for the app sign-in.
package googleid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/auth/credentials/idtoken"
)

// Identity is a verified Google account.
type Identity struct {
	// Subject is the account's stable id ("sub"); the email can change.
	Subject string
	// Email is verified by Google (email_verified), lower-cased.
	Email string
	// Name is the profile name ("" if the token has none).
	Name string
}

// ErrInvalid: the token is not a valid Google ID token for this app (bad
// signature, expired, another audience or issuer, unverified email). The
// cause is in the wrapped error, for logs only.
var ErrInvalid = errors.New("googleid: invalid ID token")

// issuers are the "iss" values of Google ID tokens.
var issuers = []string{"accounts.google.com", "https://accounts.google.com"}

// maxIssuedAhead tolerates clock skew for "iat" in the future.
const maxIssuedAhead = 5 * time.Minute

// Verifier checks ID tokens issued for one of the app's OAuth client ids.
type Verifier struct {
	audiences []string
	v         *idtoken.Validator
	now       func() time.Time
}

// Options configure a Verifier.
type Options struct {
	// Audiences are the accepted "aud" values: the OAuth web client id(s)
	// the app requests the token for. Required.
	Audiences []string
	// Client fetches Google's signing keys (cached per Cache-Control).
	// Default: a client with a 10s timeout.
	Client *http.Client
	// CertsURL overrides Google's RS256 key set (tests).
	CertsURL string
	// Now overrides the clock (tests).
	Now func() time.Time
}

// New returns a Verifier.
func New(o Options) (*Verifier, error) {
	if len(o.Audiences) == 0 {
		return nil, errors.New("googleid: no audience (OAuth client id) configured")
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 10 * time.Second}
	}
	v, err := idtoken.NewValidator(&idtoken.ValidatorOptions{Client: o.Client, RS256CertsURL: o.CertsURL})
	if err != nil {
		return nil, err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Verifier{audiences: slices.Clone(o.Audiences), v: v, now: o.Now}, nil
}

// Verify checks the token's signature (Google's keys), expiry, audience,
// issuer and verified email, and returns the account. A rejected token is
// ErrInvalid (wrapping the reason); a failure to fetch Google's keys is
// returned as is.
func (v *Verifier) Verify(ctx context.Context, token string) (Identity, error) {
	if token == "" || len(token) > 8<<10 || strings.Count(token, ".") != 2 {
		return Identity{}, fmt.Errorf("%w: malformed", ErrInvalid)
	}
	// The audience is checked below (one of several client ids).
	p, err := v.v.Validate(ctx, token, "")
	if err != nil {
		if ctx.Err() != nil || isFetchError(err) {
			return Identity{}, fmt.Errorf("googleid: %w", err)
		}
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	switch {
	case !slices.Contains(v.audiences, p.Audience):
		return Identity{}, fmt.Errorf("%w: audience %q", ErrInvalid, p.Audience)
	case !slices.Contains(issuers, p.Issuer):
		return Identity{}, fmt.Errorf("%w: issuer %q", ErrInvalid, p.Issuer)
	case time.Unix(p.Expires, 0).Before(v.now()):
		return Identity{}, fmt.Errorf("%w: expired", ErrInvalid)
	case time.Unix(p.IssuedAt, 0).After(v.now().Add(maxIssuedAhead)):
		return Identity{}, fmt.Errorf("%w: issued in the future", ErrInvalid)
	case p.Subject == "":
		return Identity{}, fmt.Errorf("%w: no subject", ErrInvalid)
	}
	email, _ := p.Claims["email"].(string)
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !emailVerified(p.Claims["email_verified"]) {
		return Identity{}, fmt.Errorf("%w: no verified email", ErrInvalid)
	}
	name, _ := p.Claims["name"].(string)
	return Identity{Subject: p.Subject, Email: email, Name: name}, nil
}

// emailVerified reads email_verified (a JSON bool, or the string "true"
// in some older tokens).
func emailVerified(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "true"
	}
	return false
}

// isFetchError reports a failure to get Google's keys (not the token's
// fault: the client may retry).
func isFetchError(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue) || strings.Contains(err.Error(), "unable to retrieve cert")
}
