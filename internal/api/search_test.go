package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/anthropic"
	"ai-chat/internal/provider/google"
)

// recordingUpstream is a fake vendor endpoint that records request bodies.
type recordingUpstream struct {
	mu     sync.Mutex
	bodies []string
}

func (u *recordingUpstream) record(r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.bodies = append(u.bodies, string(b))
	u.mu.Unlock()
}

func (u *recordingUpstream) last() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.bodies) == 0 {
		return ""
	}
	return u.bodies[len(u.bodies)-1]
}

// fakeAnthropicSearch answers every request with a web search turn in the
// real stream shape (server_tool_use, web_search_tool_result, cited text).
func fakeAnthropicSearch(t *testing.T, up *recordingUpstream) provider.Provider {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		up.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(ev, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data)
			w.(http.Flusher).Flush()
		}
		send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"usage":{"input_tokens":9,"output_tokens":1}}}`)
		send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"ai chat\"}"}}`)
		send("content_block_stop", `{"type":"content_block_stop","index":0}`)
		send("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","title":"Example","url":"https://example.com/","encrypted_content":"Eq1"}],"future_field":1.50}}`)
		send("content_block_stop", `{"type":"content_block_stop","index":1}`)
		send("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","cited_text":"x","url":"https://example.com/","title":"Example","encrypted_index":"Eo1"}}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"found it"}}`)
		send("content_block_stop", `{"type":"content_block_stop","index":2}`)
		send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4,"server_tool_use":{"web_search_requests":1}}}`)
		send("message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(ts.Close)
	zero := 0
	return anthropic.New(anthropic.Options{APIKey: "sk-ant-test", BaseURL: ts.URL, MaxRetries: &zero})
}

func fakeGeminiRecording(t *testing.T, up *recordingUpstream) provider.Provider {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		up.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\r\n\r\n", `{"candidates":[{"content":{"parts":[{"text":"gemini says"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4}}`)
	}))
	t.Cleanup(ts.Close)
	p, err := google.NewAIStudio(context.Background(), "AIza-test", google.Options{BaseURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWebSearchTurnStoresRawAndReplays(t *testing.T) {
	store := newFakeStore()
	aUp, gUp := &recordingUpstream{}, &recordingUpstream{}
	_, ts := newTestServer(t, store, Options{}, fakeAnthropicSearch(t, aUp), fakeGeminiRecording(t, gUp))
	c := createConv(t, ts.URL, map[string]any{"provider": "anthropic", "model": "claude-haiku-5-5", "settings": map[string]any{"web_search": true}})

	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "search it"})
	done := evs["done"]
	if done == nil {
		t.Fatalf("turn: %v", evs)
	}
	if !strings.Contains(aUp.last(), `"type":"web_search_20260209"`) {
		t.Fatalf("no web search tool: %s", aUp.last())
	}
	m := done["assistant_message"].(map[string]any)
	var types []string
	for _, p := range m["parts"].([]any) {
		pm := p.(map[string]any)
		types = append(types, pm["type"].(string))
		if pm["type"] == "text" && pm["cites"] == nil {
			t.Fatalf("text without cites: %v", pm)
		}
		if pm["type"] == "tool_call" && (pm["status"] != "done" || pm["input"].(map[string]any)["query"] != "ai chat") {
			t.Fatalf("tool call %v", pm)
		}
	}
	if strings.Join(types, ",") != "tool_call,sources,text" || m["content"] != "found it" {
		t.Fatalf("parts %v content %v", types, m["content"])
	}
	asstID := m["id"].(string)
	store.mu.Lock()
	raw := store.raw[asstID]
	store.mu.Unlock()
	if !strings.Contains(string(raw), `"future_field":1.50`) {
		t.Fatalf("raw not stored: %s", raw)
	}

	// Next turn, same provider: the raw blocks are re-sent verbatim.
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "more"})
	if b := aUp.last(); !strings.Contains(b, `"future_field":1.50`) || !strings.Contains(b, `"encrypted_index":"Eo1"`) {
		t.Fatalf("raw not re-sent: %s", b)
	}
	// Another provider gets the text projection (with the sources list).
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "and you?", "provider": "google-aistudio", "model": "gemini-3.8-flash"})
	if b := gUp.last(); strings.Contains(b, "future_field") || !strings.Contains(b, "found it") || !strings.Contains(b, "https://example.com/") {
		t.Fatalf("provider switch body: %s", b)
	}
	// Web search off: no tools.
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x", "provider": "anthropic", "model": "claude-haiku-5-5",
		"settings": map[string]any{"web_search": false}})
	if strings.Contains(aUp.last(), `"tools"`) {
		t.Fatalf("tools with web search off: %s", aUp.last())
	}
}

func TestToolsFromSettings(t *testing.T) {
	store := newFakeStore()
	p := &capsProvider{scriptProvider: &scriptProvider{id: "s", run: replyWith("ok")},
		caps: provider.Capabilities{WebSearch: true, WebFetch: true}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	for _, tc := range []struct {
		set              map[string]any
		search, fetch    bool
		capSearch, capWF bool
	}{
		{map[string]any{"web_search": true}, true, false, true, true},
		{map[string]any{"web_search": true, "web_fetch": true}, true, true, true, true},
		{map[string]any{"web_search": false, "web_fetch": true}, false, false, true, true}, // fetch is a sub-option
		{map[string]any{"web_search": true, "web_fetch": true}, true, false, true, false},
		{map[string]any{"web_search": true, "web_fetch": true}, false, false, false, true},
	} {
		p.caps.WebSearch, p.caps.WebFetch = tc.capSearch, tc.capWF
		streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q", "settings": tc.set})
		if rq := p.request(); rq.Tools.WebSearch != tc.search || rq.Tools.WebFetch != tc.fetch {
			t.Errorf("%v caps(%v,%v): tools %+v", tc.set, tc.capSearch, tc.capWF, rq.Tools)
		}
	}
}

func TestPauseLimitOutcome(t *testing.T) {
	store := newFakeStore()
	visible := true
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventPartStart, Index: 0, Part: &provider.Part{Type: "tool_call", Status: "running", Extra: json.RawMessage(`{"tool":"web_search"}`)}}
		if visible {
			ch <- provider.Event{Type: provider.EventDelta, Index: 1, Text: "partial"}
		}
		ch <- provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticePauseLimit}}
		// Raw on a pause_limit is ignored even if an adapter sent it.
		ch <- provider.Event{Type: provider.EventDone, StopReason: provider.StopPauseLimit, Raw: []byte(`{"v":1}`)}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	e := evs["error"]
	if e == nil || e["kind"] != KindPauseLimit || evs["notice"]["kind"] != provider.NoticePauseLimit {
		t.Fatalf("events %v", evs)
	}
	m := e["assistant_message"].(map[string]any)
	if m["status"] != db.StatusInterrupted || m["error"] != "pause_limit" || m["content"] != "partial" {
		t.Fatalf("saved %v", m)
	}
	// The running tool call is stored as incomplete; no raw frames.
	parts := m["parts"].([]any)
	if parts[0].(map[string]any)["status"] != "incomplete" {
		t.Fatalf("parts %v", parts)
	}
	store.mu.Lock()
	raw := store.raw[m["id"].(string)]
	store.mu.Unlock()
	if raw != nil {
		t.Fatal("raw kept for pause_limit")
	}
	// With visible output it keeps its turn (regenerate succeeds); without,
	// the previous answer comes back.
	_, evs = streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/regenerate", nil)
	if evs["error"]["restored"] != false {
		t.Fatalf("visible pause_limit restored: %v", evs["error"])
	}
	visible = false
	_, evs = streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/regenerate", nil)
	if evs["error"]["restored"] != true {
		t.Fatalf("invisible pause_limit not restored: %v", evs["error"])
	}
}

func TestToolOnlyAnswerIsError(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventPartEnd, Index: 0, Part: &provider.Part{Type: "tool_call", Status: "done", Extra: json.RawMessage(`{"tool":"web_search"}`)}}
		ch <- provider.Event{Type: provider.EventPartEnd, Index: 1, Part: &provider.Part{Type: "sources", Extra: json.RawMessage(`{"web":[{"url":"https://a","title":"A"}]}`)}}
		ch <- provider.Event{Type: provider.EventDone, Raw: []byte(`{"v":1}`)}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if e := evs["error"]; e == nil || !strings.Contains(e["error"].(string), "tools") {
		t.Fatalf("tool-only answer: %v", evs)
	}
}

func TestRawOverTurnBudgetIsDropped(t *testing.T) {
	store := newFakeStore()
	big := `{"v":1,"pad":"` + strings.Repeat("x", 70<<10) + `"}`
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "ok"}
		ch <- provider.Event{Type: provider.EventDone, Raw: []byte(big)}
	}}
	_, ts := newTestServer(t, store, Options{TurnMaxBytes: 64 << 10}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if evs["done"] == nil {
		t.Fatalf("%v", evs)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if raw := store.raw[evs["done"]["assistant_message"].(map[string]any)["id"].(string)]; raw != nil {
		t.Fatal("raw over the turn budget stored")
	}
}

func TestSearchSuggestionEndpoint(t *testing.T) {
	store := newFakeStore()
	const html = `<style>.chip{color:red}</style><div class="container"><a class="chip" href="https://www.google.com/search?q=x">x</a></div>`
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		extra, _ := json.Marshal(map[string]any{"web": []any{map[string]any{"url": "https://a", "title": "A"}}, "suggestion_ref": 0,
			provider.SearchEntryPointKey: html})
		ch <- provider.Event{Type: provider.EventDelta, Index: 0, Text: "grounded"}
		ch <- provider.Event{Type: provider.EventPartEnd, Index: 1, Part: &provider.Part{Type: "sources", Extra: extra}}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), SearchEntryPointKeyForTest) || !strings.Contains(string(body), `"suggestion_ref":0`) {
		t.Fatalf("entry point leaked into SSE (or missing ref): %s", body)
	}
	var got convResponse
	raw := getRaw(t, ts.URL+"/api/conversations/"+c.ID)
	if strings.Contains(raw, SearchEntryPointKeyForTest) {
		t.Fatalf("entry point leaked into the conversation: %s", raw)
	}
	_ = json.Unmarshal([]byte(raw), &got)
	id := got.Messages[1].ID
	res, err := http.Get(ts.URL + "/api/messages/" + id + "/search-suggestion")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	h := res.Header
	if res.StatusCode != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/html") || h.Get("Content-Security-Policy") != SuggestionCSP ||
		h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(string(b), html) || !strings.Contains(string(b), `<base target="_blank">`) {
		t.Fatalf("suggestion: %d %v %s", res.StatusCode, h, b)
	}
	if !strings.Contains(SuggestionCSP, "sandbox allow-popups allow-popups-to-escape-sandbox") || !strings.Contains(SuggestionCSP, "default-src 'none'") ||
		strings.Contains(SuggestionCSP, "script-src") {
		t.Fatal("CSP")
	}
	// The user message has no suggestions; unknown ids 404.
	for _, u := range []string{"/api/messages/" + got.Messages[0].ID + "/search-suggestion", "/api/messages/" + uuid() + "/search-suggestion"} {
		res, _ := http.Get(ts.URL + u)
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Errorf("%s: %d", u, res.StatusCode)
		}
	}
	if !strings.Contains(ContentSecurityPolicy, "frame-src 'self'") {
		t.Fatal("SPA CSP must allow same-origin frames")
	}
}

const SearchEntryPointKeyForTest = provider.SearchEntryPointKey

func getRaw(t *testing.T, url string) string {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func TestBuildHistoryRaw(t *testing.T) {
	a := db.Message{ID: "a", Role: db.RoleAssistant, Content: "ans", Status: db.StatusComplete, Provider: "anthropic"}
	u := db.Message{ID: "u", Role: db.RoleUser, Content: "q"}
	raw := []byte(`{"v":1}`)
	h := func(m db.Message) []db.HistoryMessage {
		return []db.HistoryMessage{{Message: u}, {Message: m, ProviderRaw: raw}, {Message: db.Message{ID: "u2", Role: db.RoleUser, Content: "q2"}}}
	}
	for _, tc := range []struct {
		name    string
		m       db.Message
		target  string
		wantRaw bool
	}{
		{"same provider", a, "anthropic", true},
		{"other provider", a, "google-aistudio", false},
		{"cut at max_tokens", func() db.Message { m := a; m.Error = "max_tokens"; return m }(), "anthropic", false},
		{"interrupted", func() db.Message { m := a; m.Status = db.StatusInterrupted; return m }(), "anthropic", false},
	} {
		out, _, err := BuildHistory(h(tc.m), provider.Capabilities{}, HistoryOptions{Provider: tc.target})
		if err != nil || len(out) != 3 {
			t.Fatalf("%s: %v %d", tc.name, err, len(out))
		}
		if (out[1].Raw != nil) != tc.wantRaw || out[1].Content != "ans" {
			t.Errorf("%s: raw=%v content=%q", tc.name, out[1].Raw != nil, out[1].Content)
		}
	}
	// Merged assistant messages are sent as text.
	hm := []db.HistoryMessage{{Message: u}, {Message: a, ProviderRaw: raw}, {Message: a, ProviderRaw: raw}}
	out, _, _ := BuildHistory(hm, provider.Capabilities{}, HistoryOptions{Provider: "anthropic"})
	if len(out) != 2 || out[1].Raw != nil {
		t.Fatalf("merged: %+v", out)
	}
}
