package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

func TestBusyConversationReturns409AndStaleLeaseIsExpired(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{StaleAfter: time.Minute})
	c := createConv(t, ts.URL, nil)
	u := store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleUser, Content: "q"})
	live := store.addMessage(db.Message{ConversationID: c.ID, ParentID: &u.ID, Role: db.RoleAssistant, Status: db.StatusStreaming})

	// A live lease (fresh updated_at, e.g. another pod) blocks new turns.
	for path, body := range map[string]map[string]any{"/messages": {"content": "x"}, "/regenerate": {}} {
		if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+path, body, nil); code != http.StatusConflict {
			t.Fatalf("%s with live stream: %d, want 409", path, code)
		}
	}
	// An expired lease (crashed server) is marked interrupted and the turn proceeds.
	store.setMessage(live.ID, func(m *db.Message) { m.UpdatedAt = time.Now().Add(-2 * time.Minute) })
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "again"})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after expiry: %d", resp.StatusCode)
	}
	if got := store.message(live.ID).Status; got != db.StatusInterrupted {
		t.Fatalf("stale message status = %s", got)
	}
}

func TestGetConversationSweepsStaleStream(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{StaleAfter: time.Minute})
	c := createConv(t, ts.URL, nil)
	m := store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleAssistant, Status: db.StatusStreaming, Content: "half"})
	store.setMessage(m.ID, func(m *db.Message) { m.UpdatedAt = time.Now().Add(-time.Hour) })
	var got convResponse
	doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &got)
	if got.Messages[0].Status != db.StatusInterrupted {
		t.Fatalf("status = %s", got.Messages[0].Status)
	}
}

func TestHeartbeatAndTickerFlushWithoutDeltas(t *testing.T) {
	store := newFakeStore()
	var midContent string
	var midHeartbeats int
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "x"}
		time.Sleep(300 * time.Millisecond) // slow "thinking": no deltas
		store.mu.Lock()
		midHeartbeats = store.heartbeats
		for _, m := range store.msgs {
			if m.Role == db.RoleAssistant {
				midContent = m.Content
			}
		}
		store.mu.Unlock()
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{SaveInterval: 20 * time.Millisecond, SaveChars: 1 << 20, LeaseRenew: 40 * time.Millisecond}, p)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if midContent != "x" {
		t.Fatalf("dirty content not flushed by ticker: %q", midContent)
	}
	if midHeartbeats < 3 {
		t.Fatalf("heartbeats during idle period = %d, want >= 3", midHeartbeats)
	}
}

func TestLeaseLostStopsStream(t *testing.T) {
	store := newFakeStore()
	cancelled := make(chan struct{})
	_, ts := newTestServer(t, store, Options{SaveInterval: 10 * time.Millisecond, LeaseRenew: 20 * time.Millisecond}, blockingProvider(cancelled))
	c := createConv(t, ts.URL, nil)
	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer cancel()
	defer resp.Body.Close()
	asstID := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
	waitEvent(t, evs, "delta")
	// Another instance swept the message (or took over): we no longer own it.
	store.setMessage(asstID, func(m *db.Message) { m.Status = db.StatusInterrupted })
	ev := waitEvent(t, evs, "error")
	if !strings.Contains(ev.data["error"].(string), "no longer active") {
		t.Fatalf("error = %v", ev.data)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("provider not cancelled after lease loss")
	}
}

func TestDeleteCancelsRunningStream(t *testing.T) {
	store := newFakeStore()
	cancelled := make(chan struct{})
	srv, ts := newTestServer(t, store, Options{}, blockingProvider(cancelled))
	c := createConv(t, ts.URL, nil)
	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer cancel()
	defer resp.Body.Close()
	waitEvent(t, evs, "delta")
	if code := doJSON(t, "DELETE", ts.URL+"/api/conversations/"+c.ID, nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("stream not cancelled by delete")
	}
	if names := drain(evs); len(names) != 0 {
		t.Fatalf("unexpected events after delete: %v", names)
	}
	ctx, c2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer c2()
	if err := srv.WaitStreams(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFinalWriteFailureSendsErrorNotDone(t *testing.T) {
	store := newFakeStore()
	store.finishErr = errors.New("db down")
	_, ts := newTestServer(t, store, Options{FinalWriteTimeout: 500 * time.Millisecond})
	c := createConv(t, ts.URL, nil)
	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short]"})
	defer cancel()
	defer resp.Body.Close()
	ev := waitEvent(t, evs, "error")
	if ev.data["assistant_message"] != nil || !strings.Contains(ev.data["error"].(string), "db down") {
		t.Fatalf("error event = %v", ev.data)
	}
	for _, n := range drain(evs) {
		if n == "done" {
			t.Fatal("done sent although the final write failed")
		}
	}
}

func TestUppercaseIDIsCanonicalized(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{LocalWait: 50 * time.Millisecond}, blockingProvider(nil))
	c := createConv(t, ts.URL, nil)
	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer cancel()
	defer resp.Body.Close()
	waitEvent(t, evs, "delta")
	upper := strings.ToUpper(c.ID)
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+upper+"/messages", map[string]any{"content": "x"}, nil); code != http.StatusConflict {
		t.Fatalf("uppercase id while streaming: %d, want 409", code)
	}
	var got convResponse
	if code := doJSON(t, "GET", ts.URL+"/api/conversations/"+upper, nil, &got); code != 200 || got.Conversation.ID != c.ID {
		t.Fatalf("uppercase get: %d %q", code, got.Conversation.ID)
	}
}

func TestRegenerateDropsAllTrailingAssistantMessages(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	c := createConv(t, ts.URL, nil)
	u := store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleUser, Content: "q"})
	store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleAssistant, Content: "a1", Status: db.StatusError})
	store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleAssistant, Content: "a2"})
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/regenerate", map[string]any{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	if len(msgs) != 2 || msgs[0].ID != u.ID || msgs[1].Status != db.StatusComplete {
		t.Fatalf("messages = %+v", msgs)
	}
}

func TestProvisionalTitleRespectsClearedTitle(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	c := createConv(t, ts.URL, nil)
	send := func(text string) {
		resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": text})
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	send("[short] first question")
	conv, _ := store.GetConversation(context.Background(), db.OwnerScope(), c.ID)
	if conv.Title != "[short] first question" {
		t.Fatalf("title = %q", conv.Title)
	}
	doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"title": ""}, nil)
	send("[short] second")
	conv, _ = store.GetConversation(context.Background(), db.OwnerScope(), c.ID)
	if conv.Title != "" {
		t.Fatalf("cleared title was overwritten: %q", conv.Title)
	}
}

func TestRequireSameOrigin(t *testing.T) {
	h := RequireSameOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(299) }))
	tests := []struct {
		method, path, ct, site string
		want                   int
	}{
		{"GET", "/api/conversations", "", "", 299},
		{"GET", "/api/conversations", "", "same-origin", 299},
		{"GET", "/api/conversations", "", "none", 299},
		{"GET", "/api/conversations", "", "cross-site", 403},
		{"POST", "/api/conversations", "application/json", "same-site", 403},
		{"POST", "/api/conversations", "application/json", "", 299},
		{"POST", "/api/conversations", "application/json; charset=utf-8", "same-origin", 299},
		{"POST", "/api/conversations", "text/plain", "", 415},
		{"POST", "/api/conversations", "application/x-www-form-urlencoded", "", 415},
		{"DELETE", "/api/conversations/x", "", "", 415},
		{"PATCH", "/api/conversations/x", "application/json", "", 299},
		{"POST", "/not-api", "text/plain", "cross-site", 299},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(tt.method, tt.path, nil)
		if tt.ct != "" {
			req.Header.Set("Content-Type", tt.ct)
		}
		if tt.site != "" {
			req.Header.Set("Sec-Fetch-Site", tt.site)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("%s %s ct=%q site=%q: %d, want %d", tt.method, tt.path, tt.ct, tt.site, rec.Code, tt.want)
		}
	}
}

// A client that stops reading hits the write deadline: its events are
// dropped, and the generation neither stalls nor stops (it completes and
// is stored).
func TestStalledClientHitsWriteDeadline(t *testing.T) {
	store := newFakeStore()
	const chunks = 200
	sent := make(chan struct{})
	chunk := strings.Repeat("x", 64<<10)
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		for range chunks {
			select {
			case ch <- provider.Event{Type: provider.EventDelta, Text: chunk}:
			case <-ctx.Done():
				return
			}
		}
		close(sent)
		ch <- provider.Event{Type: provider.EventDone, StopReason: "end_turn"}
	}}
	srv, ts := newTestServer(t, store, Options{WriteTimeout: 200 * time.Millisecond, SaveInterval: time.Hour, SaveChars: 1 << 30, MaxOutputBytes: 1 << 30, TurnMaxBytes: 1 << 30}, p)
	c := createConv(t, ts.URL, nil)

	// Raw client that sends the request and never reads the response.
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"content":"go"}`
	fmt.Fprintf(conn, "POST /api/conversations/%s/messages HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", c.ID, len(body), body)

	select {
	case <-sent:
	case <-time.After(20 * time.Second):
		t.Fatal("a stalled client stalled the generation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.WaitStreams(ctx); err != nil {
		t.Fatal(err)
	}
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	if last := msgs[len(msgs)-1]; last.Status != db.StatusComplete || len(last.Content) != chunks*len(chunk) {
		t.Fatalf("status = %s, %d chars", last.Status, len(last.Content))
	}
}

// stuckWriter simulates a client whose socket is stuck: after the first
// write, Write blocks until release is closed (like a write waiting for its
// deadline), then fails.
type stuckWriter struct {
	http.ResponseWriter
	writes  int
	release <-chan struct{}
}

func (w *stuckWriter) Write(b []byte) (int, error) {
	w.writes++
	if w.writes == 1 {
		return w.ResponseWriter.Write(b)
	}
	<-w.release
	return 0, errors.New("write timeout")
}

func (w *stuckWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// A stuck client must not delay persistence: progress is still saved on
// schedule while the SSE write is blocked.
func TestStalledClientDoesNotDelayPersistence(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		for i := 0; ; i++ {
			select {
			case ch <- provider.Event{Type: provider.EventDelta, Text: fmt.Sprintf("<%d>", i)}:
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(20 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}}
	srv := New(store, provider.NewRegistry(p), Options{SaveInterval: 50 * time.Millisecond, SaveChars: 1 << 30})
	mux := http.NewServeMux()
	srv.Register(mux)
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(&stuckWriter{ResponseWriter: w, release: release}, r)
	}))
	defer ts.Close()
	c := createConv(t, ts.URL, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		resp := postStream(t, ctx, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		store.mu.Lock()
		n := len(store.progress)
		var last string
		if n > 0 {
			last = store.progress[n-1]
		}
		store.mu.Unlock()
		if n >= 3 && strings.Contains(last, "<5>") {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatalf("progress saves = %d (last %q): persistence waited on the stuck client", n, last)
		}
		time.Sleep(20 * time.Millisecond)
	}
	close(release) // the blocked write fails -> client treated as gone (generation goes on)
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/stop", nil, nil); code != http.StatusOK {
		t.Fatalf("stop: %d", code)
	}
	wctx, wcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wcancel()
	if err := srv.WaitStreams(wctx); err != nil {
		t.Fatal(err)
	}
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	if last := msgs[len(msgs)-1]; last.Status != db.StatusInterrupted || !strings.Contains(last.Content, "<5>") {
		t.Fatalf("status = %s, content %q", last.Status, last.Content)
	}
}
