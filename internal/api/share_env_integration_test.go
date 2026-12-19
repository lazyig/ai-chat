//go:build integration

package api

// Harness for the share link HTTP integration tests: TestMain with an
// embedded PostgreSQL (or TEST_DATABASE_URL), the shareEnv server, guests
// and their requests, and the link and usage helpers.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5/pgxpool"

	"ai-chat/internal/auth"
	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/anthropic"
	"ai-chat/internal/share"
)

var shareDSN string

func TestMain(m *testing.M) {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		shareDSN = dsn
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "aichat-api-pg-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	l, err := freeTCPPort()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().Version(embeddedpostgres.V17).Port(l).
		Database("test").Username("test").Password("test").RuntimePath(filepath.Join(dir, "runtime")).
		DataPath(filepath.Join(dir, "data")).BinariesPath(filepath.Join(dir, "bin")).Logger(nil))
	if err := pg.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "embedded postgres:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	shareDSN = fmt.Sprintf("postgres://test:test@127.0.0.1:%d/test?sslmode=disable", l)
	code := m.Run()
	_ = pg.Stop()
	os.RemoveAll(dir)
	os.Exit(code)
}

func freeTCPPort() (uint32, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return uint32(l.Addr().(*net.TCPAddr).Port), nil
}

func anthropicNew(baseURL string, retries *int) provider.Provider {
	return anthropic.New(anthropic.Options{APIKey: "sk-ant-test", BaseURL: baseURL, MaxRetries: retries})
}

// --- harness -------------------------------------------------------------------------

type shareEnv struct {
	t     *testing.T
	pool  *pgxpool.Pool
	store *db.Store
	srv   *Server
	ts    *httptest.Server
	blob  blob.Store
	prov  *guestProv
}

// guestProv is a configurable test provider: capabilities, an optional
// exact input counter and file fetcher, and a scripted stream.
type guestProv struct {
	id      string
	caps    provider.Capabilities
	count   func(req provider.Request) (int, error) // nil: no InputCounter behaviour (returns bytes/4)
	run     func(ctx context.Context, req provider.Request, ch chan<- provider.Event)
	fetch   func(ctx context.Context, id string) (io.ReadCloser, int64, string, string, error)
	mu      sync.Mutex
	reqs    []provider.Request
	streams atomic.Int32
}

func (p *guestProv) ID() string   { return p.id }
func (p *guestProv) Name() string { return p.id }
func (p *guestProv) Models() []provider.Model {
	return []provider.Model{{ID: "m1", Name: "M1"}, {ID: "m2", Name: "M2"}}
}
func (p *guestProv) Caps(string) provider.Capabilities { return p.caps }
func (p *guestProv) OutputLimit(string) int64          { return 8192 }
func (p *guestProv) last() provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reqs[len(p.reqs)-1]
}
func (p *guestProv) FetchFile(ctx context.Context, id string) (io.ReadCloser, int64, string, string, error) {
	return p.fetch(ctx, id)
}

func (p *guestProv) CountInput(ctx context.Context, req provider.Request) (int, error) {
	if p.count != nil {
		return p.count(req)
	}
	n := len(req.System)
	for _, m := range req.Messages {
		n += len(m.Content)
	}
	return max(1, n/4), nil
}

func (p *guestProv) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	p.streams.Add(1)
	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		p.run(ctx, req, ch)
	}()
	return ch, nil
}

// answer streams one text and final usage.
func answer(text string, in, out int) func(context.Context, provider.Request, chan<- provider.Event) {
	return func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		for _, ev := range []provider.Event{
			{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: in, InputFinal: true}},
			{Type: provider.EventDelta, Text: text},
			{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: in, OutputTokens: out, InputFinal: true, Final: true}},
			{Type: provider.EventDone, StopReason: "end_turn"},
		} {
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}
}

// trickle sends a delta every 20ms until cancelled (cancelled is closed then).
func trickle(cancelled chan struct{}) func(context.Context, provider.Request, chan<- provider.Event) {
	return func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		defer func() {
			if cancelled != nil {
				select {
				case <-cancelled:
				default:
					close(cancelled)
				}
			}
		}()
		select {
		case ch <- provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: 10, InputFinal: true}}:
		case <-ctx.Done():
			return
		}
		for {
			select {
			case ch <- provider.Event{Type: provider.EventDelta, Text: "tick "}:
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(20 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}
}

type envConfig struct {
	opts      func(*Options)
	providers []provider.Provider
}

func newShareEnv(t *testing.T, cfg envConfig) *shareEnv {
	t.Helper()
	ctx := context.Background()
	pool, err := db.Open(ctx, shareDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"TRUNCATE share_links, share_policies, share_audit, blob_deletions, conversations CASCADE",
		"DELETE FROM attachments", "UPDATE share_settings SET enabled = true, credit_weights = NULL",
		"UPDATE share_storage_usage SET bytes = 0", "UPDATE storage_usage SET bytes = 0",
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	store := db.NewStore(pool)
	gp := &guestProv{id: "mock", caps: provider.Capabilities{Images: true, PDF: true, ThinkingDisplay: true, Efforts: []string{"low", "high"},
		Attach: provider.AttachCaps{Text: true}}, run: answer("hello guest", 30, 7)}
	ps := cfg.providers
	if ps == nil {
		ps = []provider.Provider{gp}
	}
	st := newBlob(t)
	opts := Options{Blob: st, StaleAfter: 45 * time.Second, FinalizeTimeout: 30 * time.Second,
		Share: ShareOptions{Enabled: true, WatchInterval: 50 * time.Millisecond, WatchTimeout: time.Second, WatchFailClosed: 2 * time.Second,
			// Every test client is 127.0.0.1: the in-app IP limits are
			// raised (TestShareTokenGuessing checks the real ones).
			IPRequestsPerMinute: 100_000, ExchangesPerMinute: 10_000, SessionsPerHour: 10_000}}
	if cfg.opts != nil {
		cfg.opts(&opts)
	}
	srv := New(store, provider.NewRegistry(ps...), opts)
	e := &shareEnv{t: t, pool: pool, store: store, srv: srv, blob: st, prov: gp}
	e.ts = httptest.NewTLSServer(e.root(srv))
	t.Cleanup(func() {
		srv.StopStreams() // generation outlives a test's disconnected client
		e.ts.Close()
		wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.WaitStreams(wctx)
	})
	return e
}

func (e *shareEnv) root(s *Server) http.Handler {
	mux := http.NewServeMux()
	s.Register(mux)
	mux.Handle("/", SPAHandler(testSPA()))
	return NewRoot(RootConfig{Owner: mux, Public: s.GuestHandler(testSPA()),
		Auth:        auth.Options{Header: "X-Auth-Request-Email", AllowedEmails: []string{testOwner}},
		RouteHeader: "X-AI-Chat-Route", RouteHeaderRequired: true})
}

type resp struct {
	code int
	hdr  http.Header
	body []byte
}

func (r resp) json(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		t.Fatalf("decode %d %s: %v", r.code, r.body, err)
	}
}

func (r resp) errCode() string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.body, &e)
	return e.Code
}

func do(t *testing.T, c *http.Client, method, u string, body any, hdr map[string]string) resp {
	t.Helper()
	var rd io.Reader
	if body != nil {
		if b, ok := body.([]byte); ok {
			rd = bytes.NewReader(b)
		} else {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
	}
	req, _ := http.NewRequest(method, u, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{res.StatusCode, res.Header, b}
}

// owner calls the owner API as the gateway's owner rule would.
func (e *shareEnv) owner(method, path string, body any) resp {
	return do(e.t, e.ts.Client(), method, e.ts.URL+path, body, map[string]string{"X-Auth-Request-Email": testOwner, "X-AI-Chat-Route": "owner"})
}

type guest struct {
	c   *http.Client
	lid string
	e   *shareEnv
	// seen records every response's Cache-Control (no-store check).
	mu   sync.Mutex
	seen []string
}

func (e *shareEnv) newGuest(lid string) *guest {
	jar, _ := cookiejar.New(nil)
	return &guest{c: &http.Client{Transport: e.ts.Client().Transport, Jar: jar}, lid: lid, e: e}
}

func (g *guest) do(method, path string, body any) resp {
	r := do(g.e.t, g.c, method, g.e.ts.URL+"/api/guest/"+g.lid+path, body, map[string]string{"X-AI-Chat-Route": "public"})
	g.mu.Lock()
	g.seen = append(g.seen, method+" "+path+" "+r.hdr.Get("Cache-Control"))
	g.mu.Unlock()
	return r
}

func (g *guest) exchange(secret string) resp {
	return g.do("POST", "/session", map[string]any{"secret": secret})
}

// sse posts a turn and reads the whole stream.
func (g *guest) sse(path string, body any) (int, []sseEvent, string) {
	g.e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", g.e.ts.URL+"/api/guest/"+g.lid+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	res, err := g.c.Do(req)
	if err != nil {
		g.e.t.Fatal(err)
	}
	defer res.Body.Close()
	g.mu.Lock()
	g.seen = append(g.seen, "POST "+path+" "+res.Header.Get("Cache-Control"))
	g.mu.Unlock()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		return res.StatusCode, nil, string(raw)
	}
	var evs []sseEvent
	readSSE(g.e.t, bytes.NewReader(raw), func(ev sseEvent) bool { evs = append(evs, ev); return true })
	return 200, evs, string(raw)
}

func lastEvent(evs []sseEvent, name string) map[string]any {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].name == name {
			return evs[i].data
		}
	}
	return nil
}

func eventsNamed(evs []sseEvent, name string) []map[string]any {
	var out []map[string]any
	for _, ev := range evs {
		if ev.name == name {
			out = append(out, ev.data)
		}
	}
	return out
}

func guestPolicy() share.Policy {
	p := share.DefaultPolicy("mock", "m1")
	p.Models.Allowed = []share.ModelRef{{Provider: "mock", Model: "m1"}, {Provider: "mock", Model: "m2"}}
	p.Limits.Rate = share.RateLimits{}
	return p
}

// createLink creates a link through the owner API and returns its id, lid
// and secret.
func (e *shareEnv) createLink(p share.Policy, extra map[string]any) (id, lid, secret string) {
	e.t.Helper()
	body := map[string]any{"label": "test", "policy": json.RawMessage(p.MustJSON())}
	for k, v := range extra {
		body[k] = v
	}
	r := e.owner("POST", "/api/share/links", body)
	if r.code != 201 {
		e.t.Fatalf("create link: %d %s", r.code, r.body)
	}
	var out struct {
		Link struct {
			ID       string `json:"id"`
			PublicID string `json:"public_id"`
		} `json:"link"`
		SharePath string `json:"share_path"`
	}
	r.json(e.t, &out)
	path, frag, ok := strings.Cut(out.SharePath, "#")
	if !ok || path != "/s/"+out.Link.PublicID {
		e.t.Fatalf("share_path %q", out.SharePath)
	}
	return out.Link.ID, out.Link.PublicID, frag
}

// joined is a guest with a session on the link.
func (e *shareEnv) joined(lid, secret string) *guest {
	e.t.Helper()
	g := e.newGuest(lid)
	if r := g.exchange(secret); r.code != 201 {
		e.t.Fatalf("exchange: %d %s", r.code, r.body)
	}
	return g
}

func (g *guest) newConversation() string {
	g.e.t.Helper()
	r := g.do("POST", "/conversations", map[string]any{})
	if r.code != 201 {
		g.e.t.Fatalf("create conversation: %d %s", r.code, r.body)
	}
	var c struct {
		ID string `json:"id"`
	}
	r.json(g.e.t, &c)
	return c.ID
}

func (e *shareEnv) waitStreams() {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.srv.WaitStreams(ctx); err != nil {
		e.t.Fatal(err)
	}
}

type usageRow struct {
	Status     string         `json:"status"`
	Outcome    *string        `json:"outcome"`
	Dispatched *bool          `json:"dispatched"`
	UsageFinal *bool          `json:"usage_final"`
	CountsTurn *bool          `json:"counts_turn"`
	Reserved   usageAmounts   `json:"reserved"`
	Charged    *usageAmounts  `json:"charged"`
	Quota      map[string]any `json:"-"`
}

// lastUsage is the newest ledger row of the link (owner O18).
func (e *shareEnv) lastUsage(linkID string) usageRow {
	e.t.Helper()
	r := e.owner("GET", "/api/share/links/"+linkID+"/usage", nil)
	var out struct {
		Turns []usageRow `json:"turns"`
	}
	r.json(e.t, &out)
	if len(out.Turns) == 0 {
		e.t.Fatalf("no usage rows: %s", r.body)
	}
	return out.Turns[0]
}
