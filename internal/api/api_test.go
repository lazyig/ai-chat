package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

func TestConversationCRUD(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})

	c := createConv(t, ts.URL, map[string]any{"system_prompt": "be brief"})
	if c.Provider != "mock" || c.Model != "mock-fast" || c.SystemPrompt != "be brief" {
		t.Fatalf("create defaults: %+v", c)
	}

	var list conversationPage
	if code := doJSON(t, "GET", ts.URL+"/api/conversations", nil, &list); code != 200 || len(list.Conversations) != 1 || list.NextCursor != nil {
		t.Fatalf("list: %d %+v", code, list)
	}

	var patched db.Conversation
	if code := doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"title": "  New title ", "model": "mock-slow"}, &patched); code != 200 {
		t.Fatalf("patch: %d", code)
	}
	if patched.Title != "New title" || patched.Model != "mock-slow" || patched.SystemPrompt != "be brief" {
		t.Fatalf("patched: %+v", patched)
	}
	if code := doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"model": "nope"}, nil); code != 400 {
		t.Fatalf("patch unknown model: %d", code)
	}
	if code := doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"bogus": 1}, nil); code != 400 {
		t.Fatalf("patch unknown field: %d", code)
	}

	var got convResponse
	if code := doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &got); code != 200 || got.Conversation.ID != c.ID || got.Messages == nil ||
		got.Conversation.SystemPrompt != "be brief" {
		t.Fatalf("get: %d %+v", code, got)
	}

	if code := doJSON(t, "GET", ts.URL+"/api/conversations/not-a-uuid", nil, nil); code != 404 {
		t.Fatalf("bad id: %d", code)
	}
	if code := doJSON(t, "DELETE", ts.URL+"/api/conversations/"+c.ID, nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code := doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, nil); code != 404 {
		t.Fatalf("get after delete: %d", code)
	}
	if code := doJSON(t, "GET", ts.URL+"/api/nope", nil, nil); code != 404 {
		t.Fatalf("unknown api route: %d", code)
	}
}

func TestModels(t *testing.T) {
	_, ts := newTestServer(t, newFakeStore(), Options{})
	var out struct {
		Providers []providerJSON    `json:"providers"`
		Default   map[string]string `json:"default"`
	}
	if code := doJSON(t, "GET", ts.URL+"/api/models", nil, &out); code != 200 {
		t.Fatal(code)
	}
	if len(out.Providers) != 1 || out.Providers[0].ID != "mock" || len(out.Providers[0].Models) != 2 || out.Default["model"] != "mock-fast" {
		t.Fatalf("%+v", out)
	}
}

func TestSendStreamsAndPersists(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	c := createConv(t, ts.URL, nil)

	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "Hello  mock\nworld"})
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, ct %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var names []string
	var text strings.Builder
	var asstID string
	var final map[string]any
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		if len(names) == 0 || names[len(names)-1] != ev.name {
			names = append(names, ev.name)
		}
		switch ev.name {
		case "message":
			asstID = ev.data["assistant_message"].(map[string]any)["id"].(string)
			if ev.data["user_message"].(map[string]any)["content"] != "Hello  mock\nworld" {
				t.Errorf("user message: %v", ev.data["user_message"])
			}
		case "delta":
			text.WriteString(ev.data["text"].(string))
		case "done":
			final = ev.data["assistant_message"].(map[string]any)
		}
		return true
	})
	if got := strings.Join(names, ","); got != "message,usage,delta,usage,done" {
		t.Fatalf("event order = %s", got)
	}
	if final["status"] != "complete" || final["content"] != text.String() {
		t.Fatalf("final = %v", final)
	}
	m := store.message(asstID)
	if m.Status != db.StatusComplete || m.Content != text.String() || m.OutputTokens == nil || *m.OutputTokens == 0 {
		t.Fatalf("stored = %+v", m)
	}
	conv, _ := store.GetConversation(context.Background(), db.OwnerScope(), c.ID)
	if conv.Title != "Hello mock world" {
		t.Fatalf("title = %q", conv.Title)
	}
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[1].Role != "assistant" || *msgs[1].ParentID != msgs[0].ID {
		t.Fatalf("messages = %+v", msgs)
	}
}

func TestPartialPersistence(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		for _, w := range []string{"alpha ", "beta ", "gamma ", "delta"} {
			ch <- provider.Event{Type: provider.EventDelta, Text: w}
			time.Sleep(30 * time.Millisecond) // saves are asynchronous: let the persister catch up
		}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{SaveChars: 10, SaveInterval: time.Hour}, p)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	store.mu.Lock()
	progress := append([]string(nil), store.progress...)
	store.mu.Unlock()
	// Saves happen once >=10 new chars accumulate: after "alpha beta " (11) and
	// "alpha beta gamma delta" (22).
	if len(progress) != 2 || progress[0] != "alpha beta " || progress[1] != "alpha beta gamma delta" {
		t.Fatalf("progress saves = %q", progress)
	}
}

// A client that disconnects does not stop the generation: the answer is
// still generated and stored as complete.
func TestClientDisconnectKeepsGenerating(t *testing.T) {
	store := newFakeStore()
	release := make(chan struct{})
	cancelled := make(chan struct{})
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "partial "}
		select {
		case <-release:
		case <-ctx.Done():
			close(cancelled)
			return
		}
		ch <- provider.Event{Type: provider.EventDelta, Text: "answer"}
		ch <- provider.Event{Type: provider.EventDone, StopReason: "end_turn"}
	}}
	srv, ts := newTestServer(t, store, Options{SaveInterval: time.Hour, SaveChars: 1 << 20}, p)
	c := createConv(t, ts.URL, nil)

	ctx, cancel := context.WithCancel(context.Background())
	resp := postStream(t, ctx, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	var asstID string
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		if ev.name == "message" {
			asstID = ev.data["assistant_message"].(map[string]any)["id"].(string)
		}
		return ev.name != "delta" // stop after first delta
	})
	cancel()
	resp.Body.Close()

	// The handler notices the disconnect (its request context ends) and
	// keeps going.
	time.Sleep(100 * time.Millisecond)
	select {
	case <-cancelled:
		t.Fatal("the provider was cancelled by the disconnect")
	default:
	}
	close(release)
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	if err := srv.WaitStreams(wctx); err != nil {
		t.Fatal(err)
	}
	m := store.message(asstID)
	if m.Status != db.StatusComplete || m.Content != "partial answer" {
		t.Fatalf("stored = %+v", m)
	}
}

// The stop endpoint ends the generation: the provider's context is
// cancelled and the partial answer is stored as interrupted. A stop naming
// another message stops nothing.
func TestStopEndpoint(t *testing.T) {
	store := newFakeStore()
	cancelled := make(chan struct{})
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "partial answer"}
		<-ctx.Done() // upstream must observe cancellation
		close(cancelled)
	}}
	srv, ts := newTestServer(t, store, Options{SaveInterval: time.Hour, SaveChars: 1 << 20}, p)
	c := createConv(t, ts.URL, nil)

	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer cancel()
	defer resp.Body.Close()
	asstID := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
	waitEvent(t, evs, "delta")

	var out struct {
		Stopped bool `json:"stopped"`
	}
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/stop", map[string]any{"message_id": newUUID()}, &out); code != 200 || out.Stopped {
		t.Fatalf("stop of another message: %d %+v", code, out)
	}
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/stop", map[string]any{"message_id": asstID}, &out); code != 200 || !out.Stopped {
		t.Fatalf("stop: %d %+v", code, out)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("provider context was not cancelled")
	}
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	if err := srv.WaitStreams(wctx); err != nil {
		t.Fatal(err)
	}
	m := store.message(asstID)
	if m.Status != db.StatusInterrupted || m.Content != "partial answer" {
		t.Fatalf("stored = %+v", m)
	}
	// Nothing runs any more.
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/stop", nil, &out); code != 200 || out.Stopped {
		t.Fatalf("stop when idle: %d %+v", code, out)
	}
}

func TestProviderError(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "half"}
		ch <- provider.Event{Type: provider.EventError, Err: errors.New("boom")}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer resp.Body.Close()
	var errEv map[string]any
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		if ev.name == "error" {
			errEv = ev.data
		}
		return true
	})
	if errEv == nil || errEv["error"] != "boom" {
		t.Fatalf("error event = %v", errEv)
	}
	am := errEv["assistant_message"].(map[string]any)
	if am["status"] != "error" || am["content"] != "half" || am["error"] != "boom" {
		t.Fatalf("assistant = %v", am)
	}
}

func TestRegenerateReplacesLastAssistant(t *testing.T) {
	store := newFakeStore()
	n := 0
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		n++
		ch <- provider.Event{Type: provider.EventDelta, Text: strings.Repeat("x", n)}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"system_prompt": "sys"})

	for _, url := range []string{"/messages", "/regenerate"} {
		var body any = map[string]any{"content": "q"}
		if url == "/regenerate" {
			body = nil
		}
		b, _ := json.Marshal(body)
		if body == nil {
			b = nil
		}
		resp, err := http.Post(ts.URL+"/api/conversations/"+c.ID+url, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d", url, resp.StatusCode)
		}
	}
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	if len(msgs) != 2 || msgs[1].Content != "xx" || msgs[1].Status != db.StatusComplete {
		t.Fatalf("messages = %+v", msgs)
	}
	rq := p.request()
	if rq.System != "sys" || len(rq.Messages) != 1 || rq.Messages[0].Content != "q" {
		t.Fatalf("upstream request = %+v", rq)
	}

	// Regenerating an empty conversation is a 400.
	empty := createConv(t, ts.URL, nil)
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+empty.ID+"/regenerate", nil, nil); code != 400 {
		t.Fatalf("regenerate empty: %d", code)
	}
}

func TestSendValidation(t *testing.T) {
	_, ts := newTestServer(t, newFakeStore(), Options{})
	c := createConv(t, ts.URL, nil)
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "  "}, nil); code != 400 {
		t.Fatalf("empty content: %d", code)
	}
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x", "provider": "mock", "model": "zzz"}, nil); code != 400 {
		t.Fatalf("bad model: %d", code)
	}
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/00000000-0000-0000-0000-000000000000/messages", map[string]any{"content": "x"}, nil); code != 404 {
		t.Fatalf("missing conv: %d", code)
	}
}

func TestBuildHistory(t *testing.T) {
	plain := []db.Message{
		{Role: "assistant", Content: "leading greeting", Status: "complete"},
		{Role: "user", Content: "q1", Status: "complete"},
		{Role: "assistant", Content: "a1", Status: "complete"},
		{Role: "user", Content: "q2", Status: "complete"},
		{Role: "assistant", Content: "", Status: "error", Error: "boom"},
		{Role: "user", Content: "q2 again", Status: "complete"},
		{Role: "assistant", Content: "partial", Status: "interrupted"},
		{Role: "assistant", Content: "ghost", Status: "streaming"},
		{Role: "system", Content: "ignored", Status: "complete"},
		{Role: "user", Content: "q3", Status: "complete"},
	}
	msgs := make([]db.HistoryMessage, len(plain))
	for i, m := range plain {
		msgs[i] = db.HistoryMessage{Message: m}
	}
	got, omitted, err := BuildHistory(msgs, provider.Capabilities{}, HistoryOptions{})
	if err != nil || len(omitted) != 0 {
		t.Fatal(err, omitted)
	}
	want := []provider.Message{
		{Role: "user", Content: "q1"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "q2\n\nq2 again"},
		{Role: "assistant", Content: "partial"},
		{Role: "user", Content: "q3"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i].Role != want[i].Role || got[i].Content != want[i].Content || len(got[i].Attachments) != 0 {
			t.Fatalf("[%d] got %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestHealth(t *testing.T) {
	h := NewHealth()
	mux := http.NewServeMux()
	h.Register(mux)
	get := func(p string) int {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		return rec.Code
	}
	if get("/healthz") != 200 || get("/readyz") != 503 {
		t.Fatal("initial state")
	}
	h.SetReady(true)
	if get("/readyz") != 200 {
		t.Fatal("ready")
	}
	h.SetReady(false)
	if get("/readyz") != 503 || get("/healthz") != 200 {
		t.Fatal("shutting down")
	}
}
