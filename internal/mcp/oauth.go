package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"ai-chat/internal/db"
)

// OAuth 2.1 authorization code flow with PKCE, as the MCP authorization
// spec describes it: protected resource metadata -> authorization server
// metadata -> client registration -> the user's browser -> code exchange.
// The SDK's own handler blocks until the browser returns; here the two
// halves are separate requests (StartOAuth, FinishOAuth), with the pending
// state sealed in the database.

// oauthSecret is the OAuth part of a connector's secret.
type oauthSecret struct {
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	// Manual: the owner entered the client (else it was registered
	// dynamically with Issuer, for RedirectURL, until ClientExpires).
	Manual        bool      `json:"manual,omitempty"`
	ClientExpires time.Time `json:"client_expires,omitzero"`
	AuthMethod    string    `json:"auth_method,omitempty"`

	Issuer      string   `json:"issuer,omitempty"`
	AuthURL     string   `json:"auth_url,omitempty"`
	TokenURL    string   `json:"token_url,omitempty"`
	RedirectURL string   `json:"redirect_url,omitempty"`
	Resource    string   `json:"resource,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`

	Token *oauth2.Token `json:"token,omitempty"`
}

// client is o without its token.
func (o *oauthSecret) client() *oauthSecret {
	c := *o
	c.Token = nil
	return &c
}

func (o *oauthSecret) config() *oauth2.Config {
	style := oauth2.AuthStyleAutoDetect
	switch o.AuthMethod {
	case "none", "client_secret_post":
		style = oauth2.AuthStyleInParams
	case "client_secret_basic":
		style = oauth2.AuthStyleInHeader
	}
	return &oauth2.Config{ClientID: o.ClientID, ClientSecret: o.ClientSecret, RedirectURL: o.RedirectURL, Scopes: o.Scopes,
		Endpoint: oauth2.Endpoint{AuthURL: o.AuthURL, TokenURL: o.TokenURL, AuthStyle: style}}
}

// flow is a pending authorization.
type flow struct {
	URL         string      `json:"url"` // the connector's URL when it started
	Verifier    string      `json:"verifier"`
	IssRequired bool        `json:"iss_required"`
	OAuth       oauthSecret `json:"oauth"`
}

const flowTTL = 10 * time.Minute

func flowAD(id string) string { return "flow:" + id }

// metaClient follows redirects (metadata only); apiClient, which carries
// codes and secrets, does not. Both dial through the guard.
func (m *Manager) metaClient() *http.Client {
	return &http.Client{Transport: m.rt, Timeout: m.opts.ConnectTimeout}
}

func (m *Manager) apiClient() *http.Client {
	return &http.Client{Transport: m.rt, Timeout: m.opts.ConnectTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// StartOAuth prepares an authorization and returns the URL to open in the
// owner's browser.
func (m *Manager) StartOAuth(ctx context.Context, id, redirectURL string) (string, error) {
	u, err := m.startOAuth(ctx, id, redirectURL)
	return u, remote(err)
}

func (m *Manager) startOAuth(ctx context.Context, id, redirectURL string) (string, error) {
	if m.opts.Sealer == nil {
		return "", ErrNoKey
	}
	c, err := m.store.GetConnector(ctx, id)
	if err != nil {
		return "", err
	}
	if c.AuthType != db.ConnectorAuthOAuth {
		return "", bad("the connector does not use OAuth")
	}
	sec, err := m.openSecret(c)
	if err != nil {
		sec = secret{} // a secret of another key: register again
	}
	ctx, cancel := context.WithTimeout(ctx, 2*m.opts.ConnectTimeout)
	defer cancel()

	challenge := m.challenge(ctx, c.URL)
	prm := m.resourceMetadata(ctx, c.URL, challenge["resource_metadata"])
	issuer := prm.AuthorizationServers[0]
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, m.metaClient())
	if err != nil {
		return "", fmt.Errorf("reading the authorization server's metadata: %w", err)
	}
	if asm == nil {
		// Servers of the 2025-03-26 spec without metadata: fixed paths.
		base := strings.TrimRight(issuer, "/")
		asm = &oauthex.AuthServerMeta{Issuer: issuer, AuthorizationEndpoint: base + "/authorize", TokenEndpoint: base + "/token",
			RegistrationEndpoint: base + "/register"}
	} else if !slices.Contains(asm.CodeChallengeMethodsSupported, "S256") {
		return "", errors.New("the authorization server does not support PKCE (S256)")
	}
	for _, u := range []string{asm.AuthorizationEndpoint, asm.TokenEndpoint} {
		if !webURL(u) {
			return "", errors.New("the authorization server has an invalid endpoint URL")
		}
	}

	o := oauthSecret{}
	if old := sec.OAuth; old != nil && old.ClientID != "" && (old.Manual || old.Issuer == asm.Issuer && old.RedirectURL == redirectURL &&
		(old.ClientExpires.IsZero() || time.Until(old.ClientExpires) > time.Hour)) {
		o = oauthSecret{ClientID: old.ClientID, ClientSecret: old.ClientSecret, Manual: old.Manual, ClientExpires: old.ClientExpires, AuthMethod: old.AuthMethod}
		if o.Manual {
			o.AuthMethod = authMethod(asm.TokenEndpointAuthMethodsSupported, o.ClientSecret != "")
		}
	} else if err := m.registerClient(ctx, asm, redirectURL, &o); err != nil {
		return "", err
	}
	o.Issuer, o.AuthURL, o.TokenURL, o.RedirectURL, o.Resource = asm.Issuer, asm.AuthorizationEndpoint, asm.TokenEndpoint, redirectURL, prm.Resource
	if o.Scopes = strings.Fields(challenge["scope"]); len(o.Scopes) == 0 {
		o.Scopes = slices.Clone(prm.ScopesSupported)
	}
	if slices.Contains(asm.ScopesSupported, "offline_access") && !slices.Contains(o.Scopes, "offline_access") {
		o.Scopes = append(o.Scopes, "offline_access")
	}

	f := flow{URL: c.URL, Verifier: oauth2.GenerateVerifier(), IssRequired: asm.AuthorizationResponseIssParameterSupported, OAuth: o}
	state := rand.Text()
	sealed, err := m.opts.Sealer.seal(f, flowAD(c.ID))
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(state))
	if err := m.store.PutOAuthFlow(ctx, hash[:], c.ID, sealed, flowTTL); err != nil {
		return "", err
	}
	return o.config().AuthCodeURL(state, oauth2.S256ChallengeOption(f.Verifier), oauth2.SetAuthURLParam("resource", o.Resource)), nil
}

// FinishOAuth completes the authorization the callback's parameters belong
// to and returns the connector id.
func (m *Manager) FinishOAuth(ctx context.Context, q url.Values) (string, error) {
	hash := sha256.Sum256([]byte(q.Get("state")))
	id, sealed, err := m.store.TakeOAuthFlow(ctx, hash[:])
	if errors.Is(err, db.ErrNotFound) {
		return "", errors.New("this authorization is unknown or expired; start it again")
	}
	if err != nil {
		return "", err
	}
	var f flow
	if err := m.opts.Sealer.open(sealed, flowAD(id), &f); err != nil {
		return id, err
	}
	// RFC 9207: the answer must come from the server that was asked.
	if iss := q.Get("iss"); iss != "" && iss != f.OAuth.Issuer || iss == "" && f.IssRequired {
		return id, errors.New("the answer came from another authorization server")
	}
	if e := q.Get("error"); e != "" {
		return id, fmt.Errorf("the authorization server refused: %s", clip(strings.TrimSpace(e+" "+q.Get("error_description")), 300))
	}
	if q.Get("code") == "" {
		return id, errors.New("the authorization server sent no code")
	}
	tok, err := f.OAuth.config().Exchange(context.WithValue(ctx, oauth2.HTTPClient, m.apiClient()), q.Get("code"),
		oauth2.VerifierOption(f.Verifier), oauth2.SetAuthURLParam("resource", f.OAuth.Resource))
	if err != nil {
		return id, fmt.Errorf("exchanging the code: %s", tokenErr(err))
	}
	f.OAuth.Token = tok
	_, err = m.store.UpdateConnector(ctx, id, func(c *db.Connector) error {
		if c.URL != f.URL || c.AuthType != db.ConnectorAuthOAuth {
			return errors.New("the connector was changed meanwhile; connect it again")
		}
		c.LastError = ""
		return m.setSecret(c, secret{OAuth: &f.OAuth})
	})
	return id, err
}

// challenge asks the server without credentials and returns the parameters
// of its Bearer challenge (empty if it sends none).
func (m *Manager) challenge(ctx context.Context, u string) map[string]string {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"ai-chat","version":"1.0.0"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := m.apiClient().Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	cs, err := oauthex.ParseWWWAuthenticate(res.Header.Values("WWW-Authenticate"))
	if err != nil {
		return nil
	}
	for _, c := range cs {
		if strings.EqualFold(c.Scheme, "bearer") {
			return c.Params
		}
	}
	return nil
}

// resourceMetadata finds the server's protected resource metadata
// (RFC 9728): where the challenge says, else at the well-known paths; a
// server without it is its own authorization server.
func (m *Manager) resourceMetadata(ctx context.Context, server, hinted string) *oauthex.ProtectedResourceMetadata {
	u, _ := url.Parse(server)
	root := u.Scheme + "://" + u.Host
	urls := []string{root + "/.well-known/oauth-protected-resource" + strings.TrimRight(u.Path, "/"), root + "/.well-known/oauth-protected-resource"}
	if hinted != "" {
		urls = append([]string{hinted}, urls...)
	}
	for _, mu := range urls {
		if !webURL(mu) {
			continue
		}
		var prm oauthex.ProtectedResourceMetadata
		if err := m.getJSON(ctx, mu, &prm); err != nil || len(prm.AuthorizationServers) == 0 || !webURL(prm.AuthorizationServers[0]) {
			continue
		}
		// The metadata must be about this server: the same origin and a
		// path above (or at) the connector's.
		r, err := url.Parse(prm.Resource)
		if err != nil || origin(prm.Resource) != origin(server) || !strings.HasPrefix(strings.TrimRight(u.Path, "/")+"/", strings.TrimRight(r.Path, "/")+"/") {
			continue
		}
		return &prm
	}
	return &oauthex.ProtectedResourceMetadata{AuthorizationServers: []string{root}, Resource: server}
}

func (m *Manager) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	res, err := m.metaClient().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if mt, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); res.StatusCode != http.StatusOK || mt != "application/json" {
		return fmt.Errorf("status %d, %s", res.StatusCode, mt)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(v)
}

// registerClient registers this app with the authorization server
// (RFC 7591).
func (m *Manager) registerClient(ctx context.Context, asm *oauthex.AuthServerMeta, redirectURL string, o *oauthSecret) error {
	if asm.RegistrationEndpoint == "" {
		return bad("this server has no automatic client registration: create an OAuth client there (redirect URL " + redirectURL + ") and enter its client ID")
	}
	method := authMethod(asm.TokenEndpointAuthMethodsSupported, true)
	if slices.Contains(asm.TokenEndpointAuthMethodsSupported, "none") {
		method = "none" // a public client with PKCE: no secret to keep
	}
	appType := "web"
	if u, err := url.Parse(redirectURL); err == nil && loopback(u.Hostname()) {
		appType = "native"
	}
	r, err := oauthex.RegisterClient(ctx, asm.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		ClientName: "AI Chat", RedirectURIs: []string{redirectURL}, GrantTypes: []string{"authorization_code", "refresh_token"},
		ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: method, ApplicationType: appType}, m.apiClient())
	if err != nil {
		return fmt.Errorf("registering with the authorization server: %w", err)
	}
	o.ClientID, o.ClientSecret, o.ClientExpires, o.AuthMethod = r.ClientID, r.ClientSecret, r.ClientSecretExpiresAt, r.TokenEndpointAuthMethod
	if o.AuthMethod == "" {
		o.AuthMethod = method
	}
	return nil
}

// authMethod picks the token endpoint authentication of a client.
func authMethod(supported []string, hasSecret bool) string {
	switch {
	case !hasSecret:
		return "none"
	case slices.Contains(supported, "client_secret_post"):
		return "client_secret_post"
	}
	return "client_secret_basic" // the default of RFC 8414
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// webURL: https, or http on this machine (development).
func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http" && loopback(u.Hostname()))
}

// expiring reports a token that is about to expire.
func expiring(t *oauth2.Token) bool {
	return !t.Expiry.IsZero() && time.Until(t.Expiry) < time.Minute
}

// token returns a usable token of a connector other than stale, renewing it
// if needed. Refresh tokens may be single use, so renewals of a connector
// run one at a time and look at the stored token first.
func (m *Manager) token(ctx context.Context, id, stale string) (*oauth2.Token, error) {
	m.mu.Lock()
	l := m.refresh[id]
	if l == nil {
		l = &sync.Mutex{}
		m.refresh[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	defer l.Unlock()

	// Not cancelled with the turn: a renewal cut short could lose the
	// rotated refresh token.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.opts.ConnectTimeout+10*time.Second)
	defer cancel()
	stored := func() (*oauthSecret, error) {
		c, err := m.store.GetConnector(ctx, id)
		if err != nil {
			return nil, err
		}
		s, err := m.openSecret(c)
		if err != nil {
			return nil, err
		}
		if s.OAuth == nil || s.OAuth.Token == nil {
			return nil, ErrAuthRequired
		}
		return s.OAuth, nil
	}
	o, err := stored()
	if err != nil {
		return nil, err
	}
	if o.Token.AccessToken != stale && !expiring(o.Token) {
		return o.Token, nil
	}
	if o.Token.RefreshToken == "" {
		return nil, ErrAuthRequired
	}
	used := o.Token.RefreshToken
	t, err := o.config().TokenSource(context.WithValue(ctx, oauth2.HTTPClient, m.apiClient()), &oauth2.Token{RefreshToken: used}).Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if !errors.As(err, &re) || re.Response == nil || re.Response.StatusCode >= 500 || re.Response.StatusCode == http.StatusTooManyRequests {
			return nil, fmt.Errorf("renewing the access: %s", tokenErr(err))
		}
		// Refused. Another process may have renewed it meanwhile.
		if now, err := stored(); err == nil && now.Token.RefreshToken != used {
			return now.Token, nil
		}
		_, _ = m.store.UpdateConnector(ctx, id, func(c *db.Connector) error {
			s, err := m.openSecret(*c)
			if err != nil || s.OAuth == nil || s.OAuth.Token == nil || s.OAuth.Token.RefreshToken != used {
				return nil
			}
			s.OAuth, c.LastError = s.OAuth.client(), ErrAuthRequired.Error()
			return m.setSecret(c, s)
		})
		return nil, ErrAuthRequired
	}
	_, err = m.store.UpdateConnector(ctx, id, func(c *db.Connector) error {
		s, err := m.openSecret(*c)
		if err != nil {
			return err
		}
		if s.OAuth == nil || s.OAuth.ClientID != o.ClientID {
			return ErrAuthRequired // disconnected meanwhile
		}
		s.OAuth.Token = t
		return m.setSecret(c, s)
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

// tokenErr is a token endpoint error without the response body, which may
// hold secrets.
func tokenErr(err error) string {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		s := re.ErrorCode
		if re.Response != nil {
			s = strings.TrimSpace(fmt.Sprintf("status %d %s", re.Response.StatusCode, s))
		}
		return clip(strings.TrimSpace(s+" "+re.ErrorDescription), 200)
	}
	return cleanErr(err)
}
