// Package mcp connects the chat to remote MCP servers ("connectors").
//
// Nothing is loaded in advance. The model gets two functions: one searches
// the tools of the conversation's connectors, the other calls one (see
// Toolset). A server is contacted only when the model searches or calls, and
// its tool list is cached in the database for ToolsTTL.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// Store is the persistence of connectors; *db.Store implements it.
type Store interface {
	ListConnectors(ctx context.Context) ([]db.Connector, error)
	GetConnector(ctx context.Context, id string) (db.Connector, error)
	CreateConnector(ctx context.Context, c db.Connector) (db.Connector, error)
	UpdateConnector(ctx context.Context, id string, edit func(*db.Connector) error) (db.Connector, error)
	DeleteConnector(ctx context.Context, id string) error
	PutOAuthFlow(ctx context.Context, stateHash []byte, connectorID string, secret []byte, ttl time.Duration) error
	TakeOAuthFlow(ctx context.Context, stateHash []byte) (connectorID string, secret []byte, err error)
	CreateApproval(ctx context.Context, messageID, connectorID, tool string) (string, error)
	ApprovalDecision(ctx context.Context, id string) (string, error)
	DecideApproval(ctx context.Context, id, decision string) (connectorID, tool string, err error)
	DeleteApproval(ctx context.Context, id string) error
}

// Tool modes and connector default modes.
const (
	ModeAuto  = "auto"  // connector default: read-only tools run, others ask
	ModeAllow = "allow" // run without asking
	ModeAsk   = "ask"   // ask every time
	ModeOff   = "off"   // hidden from the model
)

// ErrAuthRequired: the server wants (new) credentials.
var ErrAuthRequired = errors.New("the server requires authorization")

// Options configures a Manager. Zero values get defaults.
type Options struct {
	// Sealer encrypts secrets; nil = connectors with credentials cannot be
	// stored (servers without authentication still work).
	Sealer *Sealer
	// PrivateCIDRs are the non-public addresses connectors may reach.
	PrivateCIDRs []netip.Prefix
	// ToolsTTL is how long a cached tool list is used (1h).
	ToolsTTL time.Duration
	// ConnectTimeout bounds a handshake or tool listing (20s), CallTimeout
	// one tool call (2m), ApprovalTimeout the wait for the owner (10m).
	ConnectTimeout, CallTimeout, ApprovalTimeout time.Duration
	// PollInterval is how often a waiting call looks for its decision (1s).
	PollInterval time.Duration
}

// Manager owns the connectors.
type Manager struct {
	store Store
	opts  Options
	rt    http.RoundTripper

	mu      sync.Mutex
	refresh map[string]*sync.Mutex   // connector id -> token refresh lock
	waiters map[string]chan struct{} // approval id -> wake-up
}

// New returns a Manager. It does no network I/O.
func New(store Store, o Options) *Manager {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.ToolsTTL, time.Hour)
	def(&o.ConnectTimeout, 20*time.Second)
	def(&o.CallTimeout, 2*time.Minute)
	def(&o.ApprovalTimeout, 10*time.Minute)
	def(&o.PollInterval, time.Second)
	return &Manager{store: store, opts: o, rt: guard{o.PrivateCIDRs}.transport(),
		refresh: map[string]*sync.Mutex{}, waiters: map[string]chan struct{}{}}
}

// HasKey reports whether connectors with credentials can be stored.
func (m *Manager) HasKey() bool { return m.opts.Sealer != nil }

// secret is what Connector.Secret holds.
type secret struct {
	Headers map[string]string `json:"headers,omitempty"`
	OAuth   *oauthSecret      `json:"oauth,omitempty"`
}

func secretAD(id string) string { return "connector:" + id }

func (m *Manager) openSecret(c db.Connector) (secret, error) {
	var s secret
	if len(c.Secret) == 0 {
		return s, nil
	}
	err := m.opts.Sealer.open(c.Secret, secretAD(c.ID), &s)
	return s, err
}

func (m *Manager) setSecret(c *db.Connector, s secret) error {
	if len(s.Headers) == 0 && s.OAuth == nil {
		c.Secret = nil
		return nil
	}
	b, err := m.opts.Sealer.seal(s, secretAD(c.ID))
	if err == nil {
		c.Secret = b
	}
	return err
}

// Input creates or edits a connector; nil fields stay as they are.
type Input struct {
	Name, URL, Description, AuthType, DefaultMode *string
	// Headers replaces the custom headers (auth type headers).
	Headers map[string]string
	// ClientID / ClientSecret: a pre-registered OAuth client, for servers
	// without dynamic client registration.
	ClientID, ClientSecret *string
	// ToolModes sets (or, with "", clears) the mode of single tools.
	ToolModes map[string]string
}

// InputError is a validation error for the user.
type InputError struct{ Msg string }

func (e *InputError) Error() string { return e.Msg }

func bad(msg string) error { return &InputError{msg} }

// ServerError is a failure of the remote server (or on the way to it),
// with a text fit for the user.
type ServerError struct{ err error }

func (e *ServerError) Error() string { return cleanErr(e.err) }
func (e *ServerError) Unwrap() error { return e.err }

// remote marks err as the remote side's unless it already says more.
func remote(err error) error {
	var ie *InputError
	if err == nil || errors.Is(err, ErrAuthRequired) || errors.Is(err, ErrNoKey) || errors.Is(err, db.ErrNotFound) || errors.As(err, &ie) {
		return err
	}
	return &ServerError{err}
}

// ErrorText is a text for err that is safe to show.
func ErrorText(err error) string { return cleanErr(err) }

const (
	maxName        = 80
	maxDescription = 1000
	maxConnectors  = 50
)

// apply validates in and applies it to c (which has its id).
func (m *Manager) apply(c *db.Connector, in Input) error {
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || utf8.RuneCountInString(n) > maxName {
			return bad("name: 1 to 80 characters")
		}
		c.Name = n
	}
	if in.Description != nil {
		if c.Description = strings.TrimSpace(*in.Description); utf8.RuneCountInString(c.Description) > maxDescription {
			return bad("description: at most 1000 characters")
		}
	}
	if in.DefaultMode != nil {
		switch *in.DefaultMode {
		case ModeAuto, ModeAsk, ModeAllow:
			c.DefaultMode = *in.DefaultMode
		default:
			return bad("default_mode: auto, ask or allow")
		}
	}
	for t, mode := range in.ToolModes {
		switch mode {
		case "":
			delete(c.ToolModes, t)
		case ModeAllow, ModeAsk, ModeOff:
			if len(t) > 200 || len(c.ToolModes) >= maxTools {
				return bad("tool_modes: too many or too long")
			}
			c.ToolModes[t] = mode
		default:
			return bad("tool_modes: allow, ask, off or empty")
		}
	}
	s, serr := m.openSecret(*c)
	dirty := false
	if in.URL != nil {
		u, err := CheckURL(*in.URL)
		if err != nil {
			return bad(err.Error())
		}
		if u != c.URL {
			// Another server: its tools and the per-tool permissions are
			// not this one's, and credentials never move to another host.
			if origin(u) != origin(c.URL) || serr != nil {
				s, serr = secret{}, nil
			} else if s.OAuth != nil {
				s.OAuth = s.OAuth.client()
			}
			if c.URL != "" {
				c.ToolModes = map[string]string{}
			}
			c.URL, c.Tools, c.ToolsAt, c.ServerInfo, c.LastError, dirty = u, nil, nil, nil, "", true
		}
	}
	if in.AuthType != nil && *in.AuthType != c.AuthType {
		switch *in.AuthType {
		case db.ConnectorAuthNone, db.ConnectorAuthHeaders, db.ConnectorAuthOAuth:
		default:
			return bad("auth_type: none, headers or oauth")
		}
		c.AuthType, c.LastError, s, serr, dirty = *in.AuthType, "", secret{}, nil, true
	}
	if in.Headers != nil {
		if c.AuthType != db.ConnectorAuthHeaders {
			return bad("headers need auth_type headers")
		}
		h, err := checkHeaders(in.Headers)
		if err != nil {
			return err
		}
		s, serr, dirty = secret{Headers: h}, nil, true
	}
	if in.ClientID != nil || in.ClientSecret != nil {
		if c.AuthType != db.ConnectorAuthOAuth {
			return bad("client_id needs auth_type oauth")
		}
		o := &oauthSecret{}
		if in.ClientID != nil {
			o.ClientID = strings.TrimSpace(*in.ClientID)
		}
		if in.ClientSecret != nil {
			o.ClientSecret = strings.TrimSpace(*in.ClientSecret)
		}
		o.Manual = o.ClientID != ""
		if !o.Manual && o.ClientSecret != "" {
			return bad("client_secret without client_id")
		}
		s, serr, dirty = secret{}, nil, true
		if o.Manual {
			s.OAuth = o
		}
	}
	if c.AuthType != db.ConnectorAuthNone && m.opts.Sealer == nil {
		return ErrNoKey
	}
	if !dirty {
		return nil
	}
	if serr != nil {
		return serr
	}
	return m.setSecret(c, s)
}

// checkHeaders validates custom headers.
func checkHeaders(in map[string]string) (map[string]string, error) {
	if len(in) > 20 {
		return nil, bad("headers: at most 20")
	}
	out := map[string]string{}
	for k, v := range in {
		k, v = http.CanonicalHeaderKey(strings.TrimSpace(k)), strings.TrimSpace(v)
		if k == "" && v == "" {
			continue
		}
		if !validHeaderName(k) || v == "" || len(v) > 8192 || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }) {
			return nil, bad("headers: invalid name or value")
		}
		switch {
		case k == "Host", k == "Content-Length", k == "Content-Type", k == "Accept", k == "Connection", k == "Transfer-Encoding",
			strings.HasPrefix(k, "Mcp-"):
			return nil, bad("headers: " + k + " cannot be set")
		}
		out[k] = v
	}
	return out, nil
}

func validHeaderName(k string) bool {
	if k == "" || len(k) > 100 {
		return false
	}
	for _, r := range k {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// slugOf derives the model-facing identifier from a name or host.
func slugOf(name, rawURL string) string {
	clean := func(s string) string {
		var b strings.Builder
		for _, r := range strings.ToLower(s) {
			switch {
			case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
				b.WriteRune(r)
			case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
				b.WriteByte('-')
			}
		}
		out := strings.Trim(b.String(), "-")
		return strings.Trim(out[:min(len(out), 30)], "-")
	}
	if s := clean(name); s != "" {
		return s
	}
	host := strings.TrimPrefix(strings.TrimPrefix(origin(rawURL), "https://"), "http://")
	host = strings.TrimPrefix(strings.TrimPrefix(host, "www."), "mcp.")
	if s := clean(host); s != "" {
		return s
	}
	return "connector"
}

// Create stores a new connector. It does not contact the server.
func (m *Manager) Create(ctx context.Context, in Input) (db.Connector, error) {
	var zero db.Connector
	if in.Name == nil || in.URL == nil {
		return zero, bad("name and url are required")
	}
	c := db.Connector{AuthType: db.ConnectorAuthNone, DefaultMode: ModeAuto, ToolModes: map[string]string{}}
	// Validate before anything is written (the secret is sealed below, once
	// the id it is bound to is known).
	probe := c
	if err := m.apply(&probe, in); err != nil {
		return zero, err
	}
	all, err := m.store.ListConnectors(ctx)
	if err != nil {
		return zero, err
	}
	if len(all) >= maxConnectors {
		return zero, bad("too many connectors")
	}
	taken := map[string]bool{}
	for _, x := range all {
		taken[x.Slug] = true
	}
	probe.Secret = nil
	base := slugOf(probe.Name, probe.URL)
	for n := 1; ; n++ {
		probe.Slug = base
		if n > 1 {
			probe.Slug = base + "-" + itoa(n)
		}
		if taken[probe.Slug] {
			continue
		}
		c, err = m.store.CreateConnector(ctx, probe)
		if errors.Is(err, db.ErrConflict) && n < 100 {
			continue
		}
		break
	}
	if err != nil {
		return zero, err
	}
	if in.Headers == nil && in.ClientID == nil {
		return c, nil
	}
	out, err := m.store.UpdateConnector(ctx, c.ID, func(c *db.Connector) error {
		return m.apply(c, Input{Headers: in.Headers, ClientID: in.ClientID, ClientSecret: in.ClientSecret})
	})
	if err != nil {
		_ = m.store.DeleteConnector(context.WithoutCancel(ctx), c.ID)
	}
	return out, err
}

// Update edits a connector.
func (m *Manager) Update(ctx context.Context, id string, in Input) (db.Connector, error) {
	return m.store.UpdateConnector(ctx, id, func(c *db.Connector) error { return m.apply(c, in) })
}

// Disconnect forgets the OAuth tokens (the client registration stays).
func (m *Manager) Disconnect(ctx context.Context, id string) (db.Connector, error) {
	return m.store.UpdateConnector(ctx, id, func(c *db.Connector) error {
		s, err := m.openSecret(*c)
		if err != nil {
			s = secret{}
		}
		if s.OAuth != nil {
			s.OAuth = s.OAuth.client()
		}
		return m.setSecret(c, s)
	})
}

// View is a connector as shown to the owner: no secret values.
type View struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Slug        string            `json:"slug"`
	URL         string            `json:"url"`
	Description string            `json:"description"`
	AuthType    string            `json:"auth_type"`
	DefaultMode string            `json:"default_mode"`
	ToolModes   map[string]string `json:"tool_modes"`
	// Authorized: the credentials its auth type needs are stored.
	Authorized  bool     `json:"authorized"`
	HeaderNames []string `json:"header_names"`
	// ClientID is the pre-registered OAuth client ("" = registered
	// automatically).
	ClientID string `json:"client_id"`
	// Info and Tools are cached (null until the server was first used).
	Info      *ServerInfo `json:"info"`
	Tools     []ToolView  `json:"tools"`
	ToolsAt   *time.Time  `json:"tools_at"`
	LastError string      `json:"last_error"`
	CreatedAt time.Time   `json:"created_at"`
}

// ToolView is a tool in the settings (without its schema).
type ToolView struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only"`
}

// View converts c for the owner.
func (m *Manager) View(c db.Connector) View {
	v := View{ID: c.ID, Name: c.Name, Slug: c.Slug, URL: c.URL, Description: c.Description, AuthType: c.AuthType,
		DefaultMode: c.DefaultMode, ToolModes: c.ToolModes, HeaderNames: []string{}, Tools: []ToolView{}, ToolsAt: c.ToolsAt,
		LastError: c.LastError, CreatedAt: c.CreatedAt, Info: serverInfo(c)}
	s, err := m.openSecret(c)
	if err != nil && v.LastError == "" {
		v.LastError = err.Error()
	}
	for k := range s.Headers {
		v.HeaderNames = append(v.HeaderNames, k)
	}
	switch c.AuthType {
	case db.ConnectorAuthNone:
		v.Authorized = true
	case db.ConnectorAuthHeaders:
		v.Authorized = len(s.Headers) > 0
	case db.ConnectorAuthOAuth:
		if o := s.OAuth; o != nil {
			v.Authorized = o.Token != nil
			if o.Manual {
				v.ClientID = o.ClientID
			}
		}
	}
	for _, t := range cachedTools(c) {
		v.Tools = append(v.Tools, ToolView{Name: t.Name, Title: t.Title, Description: clip(t.Description, 300), ReadOnly: t.ReadOnly})
	}
	return v
}

// ServerInfo is the cached handshake result.
type ServerInfo struct {
	Name         string `json:"name"`
	Title        string `json:"title,omitempty"`
	Version      string `json:"version,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

func serverInfo(c db.Connector) *ServerInfo {
	var i ServerInfo
	if len(c.ServerInfo) == 0 || json.Unmarshal(c.ServerInfo, &i) != nil {
		return nil
	}
	return &i
}

func cachedTools(c db.Connector) []ToolInfo {
	var ts []ToolInfo
	if len(c.Tools) > 0 {
		_ = json.Unmarshal(c.Tools, &ts)
	}
	return ts
}

// toolMode is what happens when the model calls t of c.
func toolMode(c db.Connector, t ToolInfo) string {
	if mode := c.ToolModes[t.Name]; mode != "" {
		return mode
	}
	switch {
	case c.DefaultMode == ModeAllow, c.DefaultMode == ModeAuto && t.ReadOnly:
		return ModeAllow
	}
	return ModeAsk
}

// cleanErr is an error text safe to show and store: query strings (which
// may carry keys) removed, shortened.
func cleanErr(err error) string {
	switch {
	case errors.Is(err, ErrAuthRequired):
		return ErrAuthRequired.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "the server did not answer in time"
	}
	return provider.Truncate(provider.StripURLQuery(strings.Join(strings.Fields(err.Error()), " ")), 300)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
