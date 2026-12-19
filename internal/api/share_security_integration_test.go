//go:build integration

package api

// Share link security regression tests (docs/share-links-design.md 7.7, 11.1).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ai-chat/internal/blob"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
	"ai-chat/internal/share"
)

// rawReq sends one raw HTTP/1.1 request (path bytes exactly as given).
func rawReq(t *testing.T, e *shareEnv, method, target string, hdrs []string) (int, string) {
	t.Helper()
	addr := e.ts.Listener.Addr().String()
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, target, addr)
	for _, h := range hdrs {
		b.WriteString(h + "\r\n")
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// Owner impersonation through the public gateway rule: the gateway sets
// X-AI-Chat-Route: public (and strips identity headers, which we forge
// anyway to model a gateway that forgot one).
func TestShareSecurityPublicPathTricks(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	ownerConv := createConvOwner(t, e)
	_, lid, _ := e.createLink(guestPolicy(), nil)
	targets := []string{
		"/api/conversations",
		"/api/guest/../conversations",
		"/api/guest/" + lid + "/../../conversations",
		"/api/guest/%2e%2e/conversations",
		"/api/guest/" + lid + "/%2e%2e/%2e%2e/conversations",
		"/api/guest/..%2fconversations",
		"/api/guest/..%2Fconversations",
		"/api/guest/..%5cconversations",
		"/api/guest/..\\conversations",
		"//api/conversations",
		"/s/../api/conversations",
		"/s/%2e%2e/api/conversations",
		"/assets/../api/conversations",
		"/assets/%2e%2e/api/conversations",
		"/share-init.js/../api/conversations",
		"/api/guest;/../conversations",
		"/api/guest/x;/../../conversations",
		"/API/conversations",
		"/api/conversations/",
		"/api/./conversations",
		"/./api/conversations",
		"/s/..;/api/conversations",
		"/api/guest%2f../conversations",
		"http://evil/api/conversations",
		"/api/conversations/" + ownerConv,
		"/api/share/links",
		"/api/share/settings",
	}
	forged := [][]string{
		{"X-AI-Chat-Route: public", "X-Auth-Request-Email: " + testOwner},
		{"X-AI-Chat-Route: public", "X-AI-Chat-Route: owner", "X-Auth-Request-Email: " + testOwner},
		{"X-AI-Chat-Route: owner", "X-AI-Chat-Route: public", "X-Auth-Request-Email: " + testOwner},
		{"X-AI-Chat-Route: owner, public", "X-Auth-Request-Email: " + testOwner},
		{"X-AI-Chat-Route:  PUBLIC ", "X-Auth-Request-Email: " + testOwner},
		{"X-AI-Chat-Route: public", "X-Auth-Request-Email: " + testOwner, "X-Forwarded-Email: " + testOwner},
	}
	for _, m := range []string{"GET", "HEAD", "OPTIONS", "POST", "DELETE"} {
		for _, tg := range targets {
			for i, h := range forged {
				hh := append([]string{"Sec-Fetch-Site: same-origin", "Content-Type: application/json", "Content-Length: 0"}, h...)
				code, body := rawReq(t, e, m, tg, hh)
				if code >= 200 && code < 300 || strings.Contains(body, ownerConv) || strings.Contains(body, `"links"`) || strings.Contains(body, `"conversations"`) {
					t.Errorf("%s %s hdr#%d: %d %.200s", m, tg, i, code, body)
				}
			}
		}
	}
	// Guest chain: forged identity on guest paths is ignored (no owner data).
	for _, tg := range []string{"/api/guest/" + lid + "/conversations", "/api/guest/" + lid + "/me"} {
		code, body := rawReq(t, e, "GET", tg, []string{"X-AI-Chat-Route: owner", "X-Auth-Request-Email: " + testOwner})
		if code != 401 {
			t.Errorf("guest path with owner identity: %s %d %s", tg, code, body)
		}
	}
}

// Guest upload bound to the owner's conversation: refused, and the storage
// reservations it took must all be returned.
func TestShareSecurityUploadForeignConversationLeak(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	linkID, lid, s := e.createLink(guestPolicy(), nil)
	g := e.joined(lid, s)
	ownerConv := createConvOwner(t, e)
	other := e.joined(lid, s)
	otherConv := other.newConversation()
	img := providertest.LabelPNG("A", 2)
	for _, conv := range []string{ownerConv, otherConv} {
		req, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+lid+"/attachments?name=a.png&conversation_id="+conv, bytes.NewReader(img))
		req.Header.Set("Content-Type", "image/png")
		req.Header.Set("X-AI-Chat-Upload", "1")
		res, err := g.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode == 201 {
			t.Errorf("upload into foreign conversation accepted: %s", b)
		}
		t.Logf("foreign upload: %d %s", res.StatusCode, b)
	}
	time.Sleep(200 * time.Millisecond)
	var lb, sb, gb int64
	ctx := context.Background()
	_ = e.pool.QueryRow(ctx, "SELECT attach_bytes FROM share_links WHERE id = $1", linkID).Scan(&lb)
	_ = e.pool.QueryRow(ctx, "SELECT bytes FROM share_storage_usage WHERE id = 1").Scan(&sb)
	_ = e.pool.QueryRow(ctx, "SELECT bytes FROM storage_usage WHERE id = 1").Scan(&gb)
	var pending int64
	_ = e.pool.QueryRow(ctx, "SELECT coalesce(sum(size_bytes),0) FROM blob_deletions").Scan(&pending)
	t.Logf("link=%d guests=%d global=%d pending-deletions=%d", lb, sb, gb, pending)
	if lb != pending || sb != pending || gb != pending {
		t.Errorf("storage reservation leaked: link=%d guests=%d global=%d (pending deletions %d)", lb, sb, gb, pending)
	}
}

// Many concurrent turns from many sessions at the link turn cap.
func TestShareSecurityConcurrentTurnsAtCap(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	e.prov.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		time.Sleep(30 * time.Millisecond)
		answer("x", 10, 5)(ctx, req, ch)
	}
	p := guestPolicy()
	p.Limits.Link.Turns = 3
	p.Limits.Link.Sessions = 50
	p.Limits.Concurrency = share.Concurrency{SessionStreams: 2, LinkStreams: 2}
	p.Limits.Session = share.SessionLimits{}
	linkID, lid, s := e.createLink(p, nil)
	type gc struct {
		g    *guest
		conv string
	}
	var gs []gc
	for i := 0; i < 12; i++ {
		g := e.joined(lid, s)
		gs = append(gs, gc{g, g.newConversation()})
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	done := 0
	for _, x := range gs {
		wg.Add(1)
		go func(x gc) {
			defer wg.Done()
			b, _ := json.Marshal(map[string]any{"content": "hi"})
			req, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+lid+"/conversations/"+x.conv+"/messages", bytes.NewReader(b))
			req.Header.Set("Content-Type", "application/json")
			res, err := x.g.c.Do(req)
			if err != nil {
				return
			}
			raw, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode == 200 && strings.Contains(string(raw), "event: done") {
				mu.Lock()
				done++
				mu.Unlock()
			}
		}(x)
	}
	wg.Wait()
	e.waitStreams()
	var used int64
	_ = e.pool.QueryRow(context.Background(), "SELECT turns_used FROM share_links WHERE id = $1", linkID).Scan(&used)
	t.Logf("done=%d turns_used=%d", done, used)
	if done > 3 || used > 3 {
		t.Errorf("cap bypass: done=%d used=%d", done, used)
	}
}

// Anthropic server tools run inside ONE request: each tool call starts a
// new sampling step over the growing context, so the frame's billed input
// can grow far beyond the true-up count without any continuation. The
// fake upstream behaves like the API: with web search declared it streams
// search calls with large results and finally bills 180k input. The turn
// must be cut by the step bound and settled within the reservation, and a
// turn the remaining budget cannot cover gets no tools.
func TestShareSecurityInFrameToolInputOvershoot(t *testing.T) {
	const countN, billedIn = 500, 180_000
	var requests sync.WaitGroup
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"input_tokens":%d}`, countN)
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		defer requests.Done()
		body, _ := io.ReadAll(r.Body)
		tools := strings.Contains(string(body), `"web_search`)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(ev, data string) bool {
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data); err != nil {
				return false
			}
			w.(http.Flusher).Flush()
			return r.Context().Err() == nil
		}
		send("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"usage":{"input_tokens":%d,"output_tokens":1}}}`, countN))
		billed, searches := countN, 0
		if tools {
			big := strings.Repeat("result text ", 3000) // ~36 KB per search result
			for i := 0; i < 6; i++ {
				idx := 2 * i
				if !send("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"server_tool_use","id":"srvtoolu_%d","name":"web_search","input":{}}}`, idx, i)) ||
					!send("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"q%d\"}"}}`, idx, i)) ||
					!send("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, idx)) ||
					!send("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_%d","content":[{"type":"web_search_result","url":"https://example.com/%d","title":"t","encrypted_content":%q}]}}`, idx+1, i, i, big)) ||
					!send("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, idx+1)) {
					return // the client cut the request
				}
				time.Sleep(20 * time.Millisecond)
				searches++
			}
			billed = billedIn
		}
		send("content_block_start", `{"type":"content_block_start","index":20,"content_block":{"type":"text","text":""}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":20,"delta":{"type":"text_delta","text":"answer"}}`)
		send("content_block_stop", `{"type":"content_block_stop","index":20}`)
		send("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":%d,"output_tokens":100,"server_tool_use":{"web_search_requests":%d,"web_fetch_requests":0}}}`, billed, searches))
		send("message_stop", `{"type":"message_stop"}`)
	}))
	defer up.Close()
	zero := 0
	e := newShareEnv(t, envConfig{providers: []provider.Provider{anthropicNew(up.URL, &zero)}})
	p := anthropicPolicy()
	p.Limits.Link.InputTokens = 20_000
	p.Limits.Turn.MaxInputTokens = 8_000
	p.Limits.Concurrency = share.Concurrency{SessionStreams: 2, LinkStreams: 2}
	linkID, lid, s := e.createLink(p, nil)
	g := e.joined(lid, s)
	g2 := e.joined(lid, s)
	c1, c2 := g.newConversation(), g2.newConversation()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var allEvents [][]sseEvent
	for _, x := range []struct {
		g *guest
		c string
	}{{g, c1}, {g2, c2}} {
		wg.Add(1)
		go func(gg *guest, c string) {
			defer wg.Done()
			_, evs, _ := gg.sse("/conversations/"+c+"/messages", map[string]any{"content": "search a lot", "settings": map[string]any{"web_search": true}})
			mu.Lock()
			allEvents = append(allEvents, evs)
			mu.Unlock()
		}(x.g, x.c)
	}
	wg.Wait()
	e.waitStreams()
	requests.Wait()
	var inUsed int64
	_ = e.pool.QueryRow(context.Background(), "SELECT in_used FROM share_links WHERE id = $1", linkID).Scan(&inUsed)
	t.Logf("link input used %d (limit %d, turn cap %d)", inUsed, p.Limits.Link.InputTokens, p.Limits.Turn.MaxInputTokens)
	if inUsed > p.Limits.Link.InputTokens {
		t.Errorf("link input cap overshot: used %d > limit %d", inUsed, p.Limits.Link.InputTokens)
	}
	cutSeen, limited := false, false
	for _, evs := range allEvents {
		for _, n := range eventsNamed(evs, "notice") {
			d, _ := n["detail"].(map[string]any)
			if n["kind"] == provider.NoticePauseLimit && (d["reason"] == "input_budget" || d["reason"] == "tool_steps") {
				cutSeen = true
			}
			if n["kind"] == NoticeToolsLimited {
				limited = true
			}
		}
	}
	if !cutSeen {
		t.Errorf("no turn was cut by the step bound: %v", allEvents)
	}
	if !limited {
		t.Errorf("no tools_limited notice although the budget covers one turn's tools only")
	}
}

// IPv6: every address of one /64 is its own limiter key.
func TestShareSecurityIPv6LimiterBypass(t *testing.T) {
	tb := newTokenBuckets(5, time.Hour, limiterKeys)
	allowed := 0
	for i := 0; i < 100; i++ {
		r := httptest.NewRequest("POST", "/api/guest/x/session", nil)
		r.RemoteAddr = fmt.Sprintf("[2001:db8:1:2::%x]:443", i+1)
		if ok, _ := tb.allow(limitKey(r, nil, 64)); ok {
			allowed++
		}
	}
	t.Logf("sessions allowed from one /64 in an hour: %d (limit 5)", allowed)
	if allowed > 5 {
		t.Errorf("per-IP limit bypassed from one /64: %d allowed", allowed)
	}
}

// A revoked session's guest simply exchanges the secret again.
func TestShareSecurityRevokedSessionRejoins(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	l1, lid, s := e.createLink(guestPolicy(), nil)
	a := e.joined(lid, s)
	var sess struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
	}
	e.owner("GET", "/api/share/links/"+l1+"/sessions", nil).json(t, &sess)
	e.owner("POST", "/api/share/links/"+l1+"/sessions/"+sess.Sessions[0].ID+"/revoke", map[string]any{})
	if r := a.do("GET", "/me", nil); r.code != 403 {
		t.Fatalf("revoked: %d", r.code)
	}
	r := a.exchange(s)
	if r.code != 403 || r.errCode() != CodeSessionRevoked {
		t.Errorf("revoked guest re-exchanged: %d %s", r.code, r.body)
	}
	// Rotation is the eviction: the old secret is dead for everyone.
	if r := e.owner("POST", "/api/share/links/"+l1+"/rotate", map[string]any{"end_sessions": true}); r.code != 200 {
		t.Fatalf("rotate %d", r.code)
	}
	if r := e.newGuest(lid).exchange(s); r.code != 404 {
		t.Errorf("old secret after rotation: %d", r.code)
	}
}

// Generated files are reserved before they reach S3: with no link
// storage left nothing is stored and nothing stays reserved (review #4).
func TestShareGeneratedFileReservedBeforePut(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	img := providertest.LabelPNG("GEN", 4)
	e.prov.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: 3, InputFinal: true}}
		ch <- provider.Event{Type: provider.EventDelta, Text: "files"}
		for i := 0; i < 3; i++ {
			ch <- provider.Event{Type: provider.EventFile, Index: 1 + i, File: &provider.GeneratedFile{Name: fmt.Sprintf("g%d.png", i), MIME: "image/png", Data: img}}
		}
		ch <- provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: 3, OutputTokens: 2, InputFinal: true, Final: true}}
		ch <- provider.Event{Type: provider.EventDone, StopReason: "end_turn"}
	}
	p := guestPolicy()
	p.Limits.Link.AttachBytes = 0
	linkID, lid, s := e.createLink(p, nil)
	g := e.joined(lid, s)
	_, evs, _ := g.sse("/conversations/"+g.newConversation()+"/messages", map[string]any{"content": "make files"})
	e.waitStreams()
	if len(eventsNamed(evs, "file")) != 0 {
		t.Fatalf("files stored over the link quota: %v", eventsNamed(evs, "file"))
	}
	n := 0
	_ = e.blob.List(context.Background(), "gen/", func(blob.ObjectInfo) error { n++; return nil })
	if n != 0 {
		t.Fatalf("%d generated objects reached storage before the reservation", n)
	}
	var lb, sb, gb int64
	ctx := context.Background()
	_ = e.pool.QueryRow(ctx, "SELECT attach_bytes FROM share_links WHERE id = $1", linkID).Scan(&lb)
	_ = e.pool.QueryRow(ctx, "SELECT bytes FROM share_storage_usage WHERE id = 1").Scan(&sb)
	_ = e.pool.QueryRow(ctx, "SELECT bytes FROM storage_usage WHERE id = 1").Scan(&gb)
	if lb != 0 || sb != 0 || gb != 0 {
		t.Fatalf("reservations left: link=%d guests=%d global=%d", lb, sb, gb)
	}
	// With room the files are stored and counted toward the link.
	p.Limits.Link.AttachBytes = 10 << 20
	linkID, lid, s = e.createLink(p, nil)
	g = e.joined(lid, s)
	_, evs, _ = g.sse("/conversations/"+g.newConversation()+"/messages", map[string]any{"content": "make files"})
	e.waitStreams()
	_ = e.pool.QueryRow(ctx, "SELECT attach_bytes FROM share_links WHERE id = $1", linkID).Scan(&lb)
	if len(eventsNamed(evs, "file")) != 3 || lb != 3*int64(len(img)) {
		t.Fatalf("stored %d files, link bytes %d", len(eventsNamed(evs, "file")), lb)
	}
}

// Display names lose control and format characters (bidi overrides,
// zero-width).
func TestShareDisplayNameFormatCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"Alex\u202eevil":  "Alexevil",
		"a\u200bb\u200dc": "abc",
		" \u2066x\u2069 ": "x",
	} {
		got, ok := cleanDisplayName(in)
		if !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	if _, ok := cleanDisplayName("\u200b\u202e"); ok {
		t.Error("a name of format characters only was accepted")
	}
}

// Slow request bodies hold no guest database slot (review follow-up):
// four exchanges that never finish their body occupy nothing, and a
// normal guest request still answers at once.
func TestShareSlowBodiesDoNotStarveGuestSlots(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	_, lid, s := e.createLink(guestPolicy(), nil)
	g := e.joined(lid, s)
	addr := e.ts.Listener.Addr().String()
	for i := 0; i < 2*e.srv.opts.Share.GuestDBConcurrency; i++ {
		c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "POST /api/guest/%s/session HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 200\r\n\r\n{\"secret\":", lid, addr)
	}
	time.Sleep(300 * time.Millisecond) // the handlers are reading the bodies
	start := time.Now()
	r := g.do("GET", "/me", nil)
	if r.code != 200 {
		t.Fatalf("guest request during slow bodies: %d %s", r.code, r.body)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("guest request waited %s for a slot", took)
	}
	r = g.do("GET", "/conversations", nil)
	if r.code != 200 {
		t.Fatalf("list: %d", r.code)
	}
}

// Guest database slots are held per call: with all slots taken, a guest
// call waits and then fails 429 busy instead of using the owner's share.
func TestShareGuestDBSlotsBound(t *testing.T) {
	e := newShareEnv(t, envConfig{opts: func(o *Options) { o.Share.GuestDBConcurrency = 1 }})
	_, lid, s := e.createLink(guestPolicy(), nil)
	g := e.joined(lid, s)
	e.srv.guestDB <- struct{}{} // hold the only slot
	released := make(chan struct{})
	go func() {
		time.Sleep(300 * time.Millisecond)
		<-e.srv.guestDB
		close(released)
	}()
	start := time.Now()
	if r := g.do("GET", "/me", nil); r.code != 200 {
		t.Fatalf("me: %d %s", r.code, r.body)
	}
	if took := time.Since(start); took < 250*time.Millisecond {
		t.Fatalf("the guest call did not wait for the slot (%s)", took)
	}
	<-released
	// The owner never waits for guest slots.
	e.srv.guestDB <- struct{}{}
	defer func() { <-e.srv.guestDB }()
	start = time.Now()
	if r := e.owner("GET", "/api/conversations", nil); r.code != 200 || time.Since(start) > time.Second {
		t.Fatalf("owner blocked by guest slots: %d after %s", r.code, time.Since(start))
	}
}
