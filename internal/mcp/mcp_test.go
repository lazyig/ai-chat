package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ai-chat/internal/db"
	"ai-chat/internal/mcp/mcptest"
	"ai-chat/internal/provider"
)

func ptr(s string) *string { return &s }

func testSealer(t *testing.T) *Sealer {
	t.Helper()
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	s, err := NewSealer(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var loopbackOK = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

func newManager(t *testing.T, o Options) (*Manager, *mcptest.Store) {
	t.Helper()
	if o.Sealer == nil {
		o.Sealer = testSealer(t)
	}
	if o.PrivateCIDRs == nil {
		o.PrivateCIDRs = loopbackOK
	}
	if o.PollInterval == 0 {
		o.PollInterval = 10 * time.Millisecond
	}
	st := mcptest.NewStore()
	return New(st, o), st
}

// counter counts requests and keeps the last Authorization / X-Key.
type counter struct {
	h    http.Handler
	n    atomic.Int32
	last atomic.Value
}

func (c *counter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.n.Add(1)
	c.last.Store(r.Header.Get("X-Key"))
	c.h.ServeHTTP(w, r)
}

func notesServer(t *testing.T) (*httptest.Server, *counter) {
	t.Helper()
	c := &counter{h: mcptest.Handler(mcptest.NewServer())}
	s := httptest.NewServer(c)
	t.Cleanup(s.Close)
	return s, c
}

func create(t *testing.T, m *Manager, in Input) db.Connector {
	t.Helper()
	c, err := m.Create(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// run calls a function and returns the output and the shown parts.
func run(ts *Toolset, name string, in any) (provider.ToolOutput, []*provider.Part) {
	b, _ := json.Marshal(in)
	var shown []*provider.Part
	out := ts.Call(context.Background(), provider.ToolUse{Name: name, Input: b}, func(p *provider.Part) bool {
		shown = append(shown, p)
		return true
	})
	return out, shown
}

func toolset(t *testing.T, m *Manager, ids ...string) *Toolset {
	t.Helper()
	ts, err := m.Toolset(context.Background(), "msg", ids)
	if err != nil || ts == nil {
		t.Fatalf("toolset %v %v", ts, err)
	}
	t.Cleanup(ts.Close)
	return ts
}

func TestToolsLoadLazily(t *testing.T) {
	m, _ := newManager(t, Options{})
	srv, n := notesServer(t)
	c := create(t, m, Input{Name: ptr("My Notes"), URL: ptr(srv.URL)})
	ts := toolset(t, m, c.ID)

	// Declaring the functions contacts nobody and names no tool.
	defs, _ := json.Marshal(ts.Defs())
	if n.n.Load() != 0 || bytes.Contains(defs, []byte("create_note")) || !bytes.Contains(defs, []byte("my-notes (My Notes)")) || len(ts.Defs()) != 2 {
		t.Fatalf("%d requests; defs %s", n.n.Load(), defs)
	}
	out, shown := run(ts, SearchTool, map[string]any{"query": "create a note"})
	var res struct {
		Tools []struct {
			Server, Tool string
			Schema       map[string]any `json:"input_schema"`
		}
	}
	if err := json.Unmarshal([]byte(out.Text), &res); err != nil || out.IsError {
		t.Fatalf("%v %s", err, out.Text)
	}
	if res.Tools[0].Tool != "create_note" || res.Tools[0].Server != "my-notes" || res.Tools[0].Schema["properties"] == nil {
		t.Fatalf("%s", out.Text)
	}
	if len(shown) != 2 || shown[0].Status != "running" || shown[1].Status != "done" || shown[1].Type != "mcp_call" {
		t.Fatalf("%+v", shown)
	}
	// The list is cached in the store: another turn searches offline.
	before := n.n.Load()
	if out, _ := run(toolset(t, m, c.ID), SearchTool, map[string]any{"query": "notes"}); out.IsError || n.n.Load() != before {
		t.Fatalf("%s (%d new requests)", out.Text, n.n.Load()-before)
	}
	// After the TTL it is loaded again.
	m.opts.ToolsTTL = time.Nanosecond
	if run(toolset(t, m, c.ID), SearchTool, map[string]any{"query": "notes"}); n.n.Load() == before {
		t.Fatal("expired tool list not reloaded")
	}
}

func TestNoMatchListsNames(t *testing.T) {
	m, st := newManager(t, Options{})
	srv, _ := notesServer(t)
	c := create(t, m, Input{Name: ptr("n"), URL: ptr(srv.URL)})
	var many []ToolInfo
	for i := range 100 {
		many = append(many, ToolInfo{Name: fmt.Sprintf("tool_%d", i), Description: strings.Repeat("x", 500), Schema: json.RawMessage(`{"type":"object"}`)})
	}
	b, _ := json.Marshal(many)
	now := time.Now()
	_, _ = st.UpdateConnector(context.Background(), c.ID, func(c *db.Connector) error { c.Tools, c.ToolsAt = b, &now; return nil })
	out, _ := run(toolset(t, m, c.ID), SearchTool, map[string]any{"query": "날씨"})
	var res struct {
		Note    string
		Tools   []any
		More    []string `json:"more_tools"`
		Omitted int
	}
	_ = json.Unmarshal([]byte(out.Text), &res)
	if res.Note == "" || len(res.Tools) != 0 || len(res.More) != searchBrief || res.Omitted != 100-searchBrief || len(out.Text) > 10000 {
		t.Fatalf("%d bytes %s", len(out.Text), out.Text)
	}
}

func TestCallReadOnlyAndErrors(t *testing.T) {
	m, st := newManager(t, Options{})
	srv, _ := notesServer(t)
	c := create(t, m, Input{Name: ptr("notes"), URL: ptr(srv.URL)})
	ts := toolset(t, m, c.ID)
	out, shown := run(ts, CallTool, map[string]any{"server": "notes", "tool": "get_note", "arguments": map[string]any{"number": 1}})
	if out.IsError || out.Text != "call the plumber" || st.Approvals() != 0 {
		t.Fatalf("%+v", out)
	}
	if last := shown[len(shown)-1]; last.Status != "done" || !strings.Contains(string(last.Extra), `"tool_title":"Get a note"`) {
		t.Fatalf("%s", last.Extra)
	}
	// Arguments as a JSON string (some models).
	if out, _ := run(ts, CallTool, map[string]any{"server": "notes", "tool": "get_note", "arguments": `{"number":0}`}); out.Text != "buy milk" {
		t.Fatalf("%+v", out)
	}
	for _, in := range []map[string]any{
		{"server": "notes", "tool": "get_note", "arguments": map[string]any{"number": 99}}, // the tool's own error
		{"server": "notes", "tool": "nope", "arguments": map[string]any{}},
		{"server": "other", "tool": "get_note", "arguments": map[string]any{}},
		{"server": "notes", "tool": "get_note", "arguments": []int{1}},
	} {
		if out, shown := run(ts, CallTool, in); !out.IsError || shown[len(shown)-1].Status != "error" {
			t.Fatalf("%v: %+v", in, out)
		}
	}
}

// callAsync runs create_note in the background and returns its approval id.
func callAsync(t *testing.T, ctx context.Context, ts *Toolset) (id string, done chan provider.ToolOutput) {
	t.Helper()
	ids := make(chan string, 1)
	done = make(chan provider.ToolOutput, 1)
	go func() {
		done <- ts.Call(ctx, provider.ToolUse{Name: CallTool, Input: json.RawMessage(`{"server":"notes","tool":"create_note","arguments":{"text":"hi"}}`)},
			func(p *provider.Part) bool {
				var cd card
				_ = json.Unmarshal(p.Extra, &cd)
				if p.Status == StatusWaiting {
					if cd.Input != `{"text":"hi"}` {
						t.Errorf("shown input %s", cd.Input)
					}
					ids <- cd.Approval
				}
				return true
			})
	}()
	select {
	case id = <-ids:
	case out := <-done:
		t.Fatalf("not asked: %+v", out)
	case <-time.After(5 * time.Second):
		t.Fatal("no approval request")
	}
	return id, done
}

func TestApproval(t *testing.T) {
	m, st := newManager(t, Options{})
	srv, _ := notesServer(t)
	c := create(t, m, Input{Name: ptr("notes"), URL: ptr(srv.URL)})
	ctx := context.Background()
	ts := toolset(t, m, c.ID)

	id, done := callAsync(t, ctx, ts)
	if err := m.Decide(ctx, id, false, false); err != nil {
		t.Fatal(err)
	}
	if out := <-done; !out.IsError || !strings.Contains(out.Text, "declined") {
		t.Fatalf("%+v", out)
	}
	if err := m.Decide(ctx, id, true, false); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("decided twice: %v", err)
	}
	if out, _ := run(ts, CallTool, map[string]any{"server": "notes", "tool": "list_notes", "arguments": map[string]any{}}); strings.Contains(out.Text, "hi") {
		t.Fatalf("a declined call ran: %s", out.Text)
	}

	id, done = callAsync(t, ctx, ts)
	if err := m.Decide(ctx, id, true, true); err != nil {
		t.Fatal(err)
	}
	if out := <-done; out.IsError || out.Text != "created note 2" {
		t.Fatalf("%+v", out)
	}
	// "Always" holds at once, in the same turn.
	if out, _ := run(ts, CallTool, map[string]any{"server": "notes", "tool": "create_note", "arguments": map[string]any{"text": "x"}}); out.IsError {
		t.Fatalf("%+v", out)
	}
	// Turned off: neither found nor callable.
	if _, err := m.Update(ctx, c.ID, Input{ToolModes: map[string]string{"create_note": ModeOff}}); err != nil {
		t.Fatal(err)
	}
	if out, _ := run(ts, CallTool, map[string]any{"server": "notes", "tool": "create_note", "arguments": map[string]any{"text": "x"}}); !out.IsError {
		t.Fatalf("%+v", out)
	}
	if out, _ := run(toolset(t, m, c.ID), SearchTool, map[string]any{"query": "create_note"}); strings.Contains(out.Text, `"create_note"`) {
		t.Fatalf("%s", out.Text)
	}
	// Stopping the turn ends the wait; nothing is left behind.
	_, _ = m.Update(ctx, c.ID, Input{ToolModes: map[string]string{"create_note": ""}})
	cctx, cancel := context.WithCancel(ctx)
	_, done = callAsync(t, cctx, ts)
	cancel()
	if out := <-done; !out.IsError || st.Approvals() != 0 {
		t.Fatalf("%+v, %d left", out, st.Approvals())
	}
	// Nobody answers.
	m.opts.ApprovalTimeout = 20 * time.Millisecond
	_, done = callAsync(t, ctx, ts)
	if out := <-done; !strings.Contains(out.Text, "in time") {
		t.Fatalf("%+v", out)
	}
}

func TestSecretsAndHeaders(t *testing.T) {
	m, st := newManager(t, Options{})
	srv, n := notesServer(t)
	ctx := context.Background()
	c := create(t, m, Input{Name: ptr("k"), URL: ptr(srv.URL), AuthType: ptr("headers"), Headers: map[string]string{"X-Key": "s3cret-value"}})
	if len(c.Secret) == 0 || bytes.Contains(c.Secret, []byte("s3cret")) {
		t.Fatalf("secret stored as %q", c.Secret)
	}
	if b, _ := json.Marshal(m.View(c)); bytes.Contains(b, []byte("s3cret")) || !bytes.Contains(b, []byte(`"X-Key"`)) {
		t.Fatalf("%s", b)
	}
	if _, err := m.Refresh(ctx, c.ID); err != nil || n.last.Load() != "s3cret-value" {
		t.Fatalf("%v %v", err, n.last.Load())
	}
	// Moving the connector to another origin drops the credentials.
	other, _ := notesServer(t)
	if c, err := m.Update(ctx, c.ID, Input{URL: ptr(other.URL)}); err != nil || len(c.Secret) != 0 || c.ToolsAt != nil {
		t.Fatalf("%v %+v", err, c)
	}
	if _, err := m.Refresh(ctx, c.ID); !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("%v", err)
	}
	// A sealed secret is bound to its connector.
	a := create(t, m, Input{Name: ptr("a"), URL: ptr(srv.URL), AuthType: ptr("headers"), Headers: map[string]string{"X-Key": "v"}})
	if _, err := st.UpdateConnector(ctx, c.ID, func(c *db.Connector) error { c.Secret = a.Secret; return nil }); err != nil {
		t.Fatal(err)
	}
	if moved, _ := st.GetConnector(ctx, c.ID); func() error { _, err := m.openSecret(moved); return err }() == nil {
		t.Fatal("a secret opened on another connector")
	}
	// Without a key: no credentials, but open servers work.
	m2 := New(mcptest.NewStore(), Options{PrivateCIDRs: loopbackOK})
	if _, err := m2.Create(ctx, Input{Name: ptr("a"), URL: ptr(srv.URL), AuthType: ptr("headers"), Headers: map[string]string{"X-Key": "v"}}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("%v", err)
	}
	if c, err := m2.Create(ctx, Input{Name: ptr("a"), URL: ptr(srv.URL)}); err != nil {
		t.Fatal(err)
	} else if _, err := m2.Refresh(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	for _, h := range []map[string]string{{"Host": "x"}, {"Mcp-Session-Id": "x"}, {"A b": "x"}, {"X": "a\r\nb"}} {
		if _, err := m.Create(ctx, Input{Name: ptr("a"), URL: ptr(srv.URL), AuthType: ptr("headers"), Headers: h}); err == nil {
			t.Fatalf("accepted %v", h)
		}
	}
}

func TestGuard(t *testing.T) {
	g := guard{[]netip.Prefix{netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("169.254.0.0/16")}}
	for _, c := range []struct {
		ip    string
		plain bool
		ok    bool
	}{
		{"8.8.8.8", false, true}, {"8.8.8.8", true, false}, {"2606:4700::1111", false, true},
		{"10.1.2.3", false, true}, {"10.1.2.3", true, true}, {"10.2.2.3", false, false}, {"::ffff:10.2.2.3", false, false},
		{"127.0.0.1", false, false}, {"::1", false, false}, {"192.168.0.1", false, false}, {"100.64.0.1", false, false}, {"fd12::1", false, false},
		// Link-local (metadata) stays closed even when configured.
		{"169.254.169.254", false, false}, {"::ffff:169.254.169.254", false, false}, {"fe80::1", false, false}, {"fd00:ec2::254", false, false},
		{"0.0.0.0", false, false}, {"64:ff9b::7f00:1", false, false}, {"2002:7f00:1::", false, false},
	} {
		if err := g.check(netip.MustParseAddr(c.ip), c.plain); (err == nil) != c.ok {
			t.Errorf("%s plain=%v: %v", c.ip, c.plain, err)
		}
	}
	// End to end: a private server is refused before anything is sent.
	srv, n := notesServer(t)
	m, _ := newManager(t, Options{PrivateCIDRs: []netip.Prefix{}})
	m.rt = guard{}.transport()
	c := create(t, m, Input{Name: ptr("n"), URL: ptr(srv.URL)})
	c, err := m.Refresh(context.Background(), c.ID)
	if err == nil || n.n.Load() != 0 || !strings.Contains(c.LastError, "MCP_PRIVATE_CIDRS") {
		t.Fatalf("%v (%d requests) %q", err, n.n.Load(), c.LastError)
	}
	for _, u := range []string{"ftp://x/", "https://u:p@h/", "nope", "file:///etc/passwd"} {
		if _, err := CheckURL(u); err == nil {
			t.Errorf("accepted %s", u)
		}
	}
}

func TestLegacySSE(t *testing.T) {
	ns := mcptest.NewServer()
	srv := httptest.NewServer(sdk.NewSSEHandler(func(*http.Request) *sdk.Server { return ns }, nil))
	t.Cleanup(srv.Close) // after the toolset's own cleanup: Close waits for open streams
	m, _ := newManager(t, Options{})
	c := create(t, m, Input{Name: ptr("notes"), URL: ptr(srv.URL)})
	if out, _ := run(toolset(t, m, c.ID), CallTool, map[string]any{"server": "notes", "tool": "get_note", "arguments": map[string]any{"number": 0}}); out.Text != "buy milk" {
		t.Fatalf("%+v", out)
	}
}

func TestUnreachableServer(t *testing.T) {
	m, _ := newManager(t, Options{ConnectTimeout: 100 * time.Millisecond})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // a closed connection is noticed only once the body is read
		<-r.Context().Done()
	}))
	defer srv.Close()
	good, _ := notesServer(t)
	a := create(t, m, Input{Name: ptr("slow"), URL: ptr(srv.URL + "/?key=topsecret")})
	b := create(t, m, Input{Name: ptr("notes"), URL: ptr(good.URL)})
	out, shown := run(toolset(t, m, a.ID, b.ID), SearchTool, map[string]any{"query": "notes"})
	if out.IsError || !strings.Contains(out.Text, "list_notes") || !strings.Contains(out.Text, "slow: ") || strings.Contains(out.Text, "topsecret") {
		t.Fatalf("%s", out.Text)
	}
	if !strings.Contains(string(shown[len(shown)-1].Extra), "slow: ") {
		t.Fatalf("%s", shown[len(shown)-1].Extra)
	}
}

// authServer is an MCP server behind OAuth together with its
// authorization server.
type authServer struct {
	*httptest.Server
	mu        sync.Mutex
	challenge string // PKCE
	access    string
	refresh   string
	issued    int
	registers int
	noRefresh bool // refuse refresh tokens
	expiresIn int
}

func newAuthServer(t *testing.T) *authServer {
	a := &authServer{expiresIn: 3600}
	mux := http.NewServeMux()
	js := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /meta", func(w http.ResponseWriter, r *http.Request) {
		js(w, 200, map[string]any{"resource": a.URL + "/mcp", "authorization_servers": []string{a.URL}, "scopes_supported": []string{"notes"}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		js(w, 200, map[string]any{"issuer": a.URL, "authorization_endpoint": a.URL + "/authorize", "token_endpoint": a.URL + "/token",
			"registration_endpoint": a.URL + "/register", "code_challenge_methods_supported": []string{"S256"}, "response_types_supported": []string{"code"},
			"token_endpoint_auth_methods_supported": []string{"none"}, "scopes_supported": []string{"notes", "offline_access"},
			"authorization_response_iss_parameter_supported": true})
	})
	mux.HandleFunc("POST /register", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		a.mu.Lock()
		a.registers++
		a.mu.Unlock()
		m["client_id"] = "client-1"
		js(w, 201, m)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		a.mu.Lock()
		defer a.mu.Unlock()
		ok := r.Form.Get("client_id") == "client-1"
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			ok = ok && r.Form.Get("code") == "the-code" && base64.RawURLEncoding.EncodeToString(sum[:]) == a.challenge && r.Form.Get("resource") == a.URL+"/mcp"
		case "refresh_token":
			ok = ok && !a.noRefresh && r.Form.Get("refresh_token") == a.refresh
		default:
			ok = false
		}
		if !ok {
			js(w, 400, map[string]any{"error": "invalid_grant"})
			return
		}
		a.issued++
		a.access, a.refresh = fmt.Sprintf("access-%d", a.issued), fmt.Sprintf("refresh-%d", a.issued)
		js(w, 200, map[string]any{"access_token": a.access, "refresh_token": a.refresh, "token_type": "Bearer", "expires_in": a.expiresIn})
	})
	h := mcptest.Handler(mcptest.NewServer())
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		ok := a.access != "" && r.Header.Get("Authorization") == "Bearer "+a.access
		a.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+a.URL+`/meta"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
	a.Server = httptest.NewServer(mux)
	t.Cleanup(a.Close)
	return a
}

// authorize plays the browser: it follows the authorization URL.
func (a *authServer) authorize(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("resource") != a.URL+"/mcp" || q.Get("scope") != "notes offline_access" ||
		q.Get("redirect_uri") != "https://chat.example/connectors/callback" || q.Get("client_id") != "client-1" {
		t.Fatalf("authorization request %s", raw)
	}
	a.mu.Lock()
	a.challenge = q.Get("code_challenge")
	a.mu.Unlock()
	return url.Values{"state": {q.Get("state")}, "code": {"the-code"}, "iss": {a.URL}}
}

func TestOAuth(t *testing.T) {
	m, st := newManager(t, Options{})
	a := newAuthServer(t)
	ctx := context.Background()
	const cb = "https://chat.example/connectors/callback"
	c := create(t, m, Input{Name: ptr("notes"), URL: ptr(a.URL + "/mcp"), AuthType: ptr("oauth")})
	if m.View(c).Authorized {
		t.Fatal("authorized without a token")
	}
	if _, err := m.Refresh(ctx, c.ID); !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("%v", err)
	}
	u, err := m.StartOAuth(ctx, c.ID, cb)
	if err != nil {
		t.Fatal(err)
	}
	q := a.authorize(t, u)
	// An answer of another authorization server (mix-up) is refused, and
	// the flow is spent.
	evil := url.Values{"state": q["state"], "code": q["code"], "iss": {"https://evil.example"}}
	if _, err := m.FinishOAuth(ctx, evil); err == nil {
		t.Fatal("mix-up accepted")
	}
	if _, err := m.FinishOAuth(ctx, q); err == nil {
		t.Fatal("state used twice")
	}
	u, err = m.StartOAuth(ctx, c.ID, cb)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := m.FinishOAuth(ctx, a.authorize(t, u)); err != nil || id != c.ID {
		t.Fatalf("%v %v", id, err)
	}
	c, err = m.Refresh(ctx, c.ID)
	if err != nil || !m.View(c).Authorized || len(m.View(c).Tools) != 3 {
		t.Fatalf("%v %+v", err, m.View(c))
	}
	if bytes.Contains(c.Secret, []byte("access-1")) {
		t.Fatal("token stored in the clear")
	}

	// The server revokes the access token: renewed once, transparently,
	// also in the middle of a session and by several turns at a time.
	ts := toolset(t, m, c.ID)
	get := map[string]any{"server": "notes", "tool": "get_note", "arguments": map[string]any{"number": 0}}
	if out, _ := run(ts, CallTool, get); out.IsError {
		t.Fatalf("%+v", out)
	}
	a.mu.Lock()
	a.access = "revoked"
	a.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range []*Toolset{ts, toolset(t, m, c.ID), toolset(t, m, c.ID)} {
		wg.Go(func() {
			if out, _ := run(s, CallTool, get); out.Text != "buy milk" {
				t.Errorf("after a renewal: %+v", out)
			}
		})
	}
	wg.Wait()
	if a.issued != 2 {
		t.Fatalf("%d tokens issued, want 2", a.issued)
	}

	// The refresh token is refused: the owner has to connect again.
	a.mu.Lock()
	a.access, a.noRefresh = "revoked", true
	a.mu.Unlock()
	if out, _ := run(toolset(t, m, c.ID), CallTool, get); !out.IsError || !strings.Contains(out.Text, "not authorized") {
		t.Fatalf("%+v", out)
	}
	c, _ = st.GetConnector(ctx, c.ID)
	if v := m.View(c); v.Authorized || v.LastError == "" {
		t.Fatalf("%+v", v)
	}
	// The registered client is used again only for the same redirect URL.
	n := a.registers
	if _, err := m.StartOAuth(ctx, c.ID, cb); err != nil || a.registers != n {
		t.Fatalf("%v, registered %d times", err, a.registers)
	}
	if _, err := m.StartOAuth(ctx, c.ID, "https://other.example/connectors/callback"); err != nil || a.registers != n+1 {
		t.Fatalf("%v, registered %d times", err, a.registers)
	}
}

func TestSlugs(t *testing.T) {
	m, _ := newManager(t, Options{})
	for _, c := range []struct{ name, url, want string }{
		{"Git Hub!", "https://x.example", "git-hub"}, {"git hub", "https://x.example", "git-hub-2"},
		{"노션", "https://mcp.notion.com/mcp", "notion-com"},
	} {
		if got := create(t, m, Input{Name: &c.name, URL: &c.url}); got.Slug != c.want {
			t.Errorf("%s: %s", c.name, got.Slug)
		}
	}
}
