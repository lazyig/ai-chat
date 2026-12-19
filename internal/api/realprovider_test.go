package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/anthropic"
	"ai-chat/internal/provider/google"
)

// Fake upstreams speaking each vendor's streaming wire format. With block set,
// the handler sends one text chunk and then waits for the client to abort,
// reporting it on aborted.
func fakeAnthropic(t *testing.T, block bool, aborted chan<- struct{}) provider.Provider {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // model listing: fail -> static list
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(ev, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data)
			w.(http.Flusher).Flush()
		}
		send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":9,"output_tokens":1}}}`)
		send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial answer"}}`)
		if block {
			<-r.Context().Done()
			close(aborted)
			return
		}
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" done"}}`)
		send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`)
		send("message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(ts.Close)
	zero := 0
	return anthropic.New(anthropic.Options{APIKey: "sk-ant-test", BaseURL: ts.URL, MaxRetries: &zero})
}

func fakeGemini(t *testing.T, block bool, aborted chan<- struct{}) provider.Provider {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // model listing: fail -> static list
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(data string) {
			fmt.Fprintf(w, "data: %s\r\n\r\n", data)
			w.(http.Flusher).Flush()
		}
		send(`{"candidates":[{"content":{"parts":[{"text":"partial answer"}],"role":"model"}}],"usageMetadata":{"promptTokenCount":9}}`)
		if block {
			<-r.Context().Done()
			close(aborted)
			return
		}
		send(`{"candidates":[{"content":{"parts":[{"text":" done"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4}}`)
	}))
	t.Cleanup(ts.Close)
	p, err := google.NewAIStudio(context.Background(), "AIza-test", google.Options{BaseURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var realProviders = map[string]struct {
	make  func(*testing.T, bool, chan<- struct{}) provider.Provider
	model string
}{
	"anthropic":       {fakeAnthropic, "claude-opus-5-5"},
	"google-aistudio": {fakeGemini, "gemini-3.8-flash"},
}

func TestRealProviderComplete(t *testing.T) {
	for id, rp := range realProviders {
		t.Run(id, func(t *testing.T) {
			store := newFakeStore()
			srv, ts := newTestServer(t, store, Options{}, rp.make(t, false, nil))
			c := createConv(t, ts.URL, map[string]any{"provider": id, "model": rp.model})
			resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
			defer cancel()
			defer resp.Body.Close()
			asstID := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
			done := waitEvent(t, evs, "done")
			if got := done.data["assistant_message"].(map[string]any)["content"]; got != "partial answer done" {
				t.Fatalf("content = %v", got)
			}
			wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer wcancel()
			if err := srv.WaitStreams(wctx); err != nil {
				t.Fatal(err)
			}
			m := store.message(asstID)
			if m.Status != db.StatusComplete || m.InputTokens == nil || *m.InputTokens != 9 || *m.OutputTokens != 4 {
				t.Fatalf("stored = %+v", m)
			}
		})
	}
}

// Stopping must abort the upstream HTTP request and keep the partial text
// as an interrupted message.
func TestRealProviderStop(t *testing.T) {
	for id, rp := range realProviders {
		t.Run(id, func(t *testing.T) {
			store := newFakeStore()
			aborted := make(chan struct{})
			srv, ts := newTestServer(t, store, Options{SaveInterval: time.Hour, SaveChars: 1 << 20}, rp.make(t, true, aborted))
			c := createConv(t, ts.URL, map[string]any{"provider": id, "model": rp.model})
			resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
			asstID := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
			waitEvent(t, evs, "delta")
			if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/stop", map[string]any{"message_id": asstID}, nil); code != 200 {
				t.Fatalf("stop: %d", code)
			}
			cancel()
			resp.Body.Close()

			select {
			case <-aborted:
			case <-time.After(5 * time.Second):
				t.Fatal("upstream request was not aborted")
			}
			wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer wcancel()
			if err := srv.WaitStreams(wctx); err != nil {
				t.Fatal(err)
			}
			if m := store.message(asstID); m.Status != db.StatusInterrupted || m.Content != "partial answer" {
				t.Fatalf("stored = %+v", m)
			}
		})
	}
}

func TestMaxTokensNoticeAndEmptyResponse(t *testing.T) {
	cases := []struct {
		name       string
		events     []provider.Event
		wantStatus string
		wantErr    string
		wantKind   string
	}{
		{"truncated", []provider.Event{{Type: provider.EventDelta, Text: "cut"}, {Type: provider.EventDone, StopReason: provider.StopMaxTokens}}, db.StatusComplete, NoticeMaxTokens, ""},
		{"normal", []provider.Event{{Type: provider.EventDelta, Text: "ok"}, {Type: provider.EventDone, StopReason: "end_turn"}}, db.StatusComplete, "", ""},
		{"empty after thinking", []provider.Event{{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: 5, OutputTokens: 8}}, {Type: provider.EventDone, StopReason: provider.StopMaxTokens}}, db.StatusError, "output token limit was reached before any text", KindOutputLimit},
		{"empty", []provider.Event{{Type: provider.EventDone, StopReason: "stop"}}, db.StatusError, "empty response", KindEmpty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newFakeStore()
			p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
				for _, ev := range c.events {
					ch <- ev
				}
			}}
			srv, ts := newTestServer(t, store, Options{}, p)
			conv := createConv(t, ts.URL, nil)
			resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+conv.ID+"/messages", map[string]any{"content": "go"})
			defer cancel()
			defer resp.Body.Close()
			asstID := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
			terminal := "done"
			if c.wantStatus == db.StatusError {
				terminal = "error"
			}
			last := waitEvent(t, evs, terminal)
			if terminal == "error" && (last.data["kind"] != c.wantKind ||
				last.data["assistant_message"].(map[string]any)["error_kind"] != c.wantKind) {
				t.Fatalf("error event %v", last.data)
			}
			wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer wcancel()
			if err := srv.WaitStreams(wctx); err != nil {
				t.Fatal(err)
			}
			m := store.message(asstID)
			if m.Status != c.wantStatus || (c.wantErr == "" && m.Error != "") || !strings.Contains(m.Error, c.wantErr) || m.ErrorKind != c.wantKind {
				t.Fatalf("stored status %s error %q kind %q", m.Status, m.Error, m.ErrorKind)
			}
		})
	}
}

// Regression: the Anthropic SDK sends the request (and waits out retries)
// inside NewStreaming. That must not block the generate loop: during a 429
// Retry-After wait longer than StaleAfter, heartbeats keep the lease alive, a
// concurrent read does not sweep the row, and the answer is saved.
func TestAnthropicRetryWaitKeepsLease(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range [][2]string{
			{"message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":9,"output_tokens":1}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"worth the wait"}}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev[0], ev[1])
		}
	}))
	defer ts.Close()
	p := anthropic.New(anthropic.Options{APIKey: "sk-ant-test", BaseURL: ts.URL})

	store := newFakeStore()
	srv, api := newTestServer(t, store, Options{StaleAfter: 600 * time.Millisecond, LeaseRenew: 100 * time.Millisecond, TitleModel: TitleOff}, p)
	c := createConv(t, api.URL, map[string]any{"provider": "anthropic", "model": "claude-opus-5-5"})
	resp, cancel, evs := startStream(t, api.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer cancel()
	defer resp.Body.Close()
	asstID := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)

	// Mid-wait (well past StaleAfter): a read runs the stale sweep.
	time.Sleep(1200 * time.Millisecond)
	if code := doJSON(t, "GET", api.URL+"/api/conversations/"+c.ID, nil, nil); code != 200 {
		t.Fatalf("get: %d", code)
	}
	if m := store.message(asstID); m.Status != db.StatusStreaming {
		t.Fatalf("row was swept during the retry wait: %s", m.Status)
	}
	store.mu.Lock()
	hb := store.heartbeats
	store.mu.Unlock()
	if hb < 3 {
		t.Fatalf("heartbeats during retry wait = %d", hb)
	}

	waitEvent(t, evs, "done")
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	if err := srv.WaitStreams(wctx); err != nil {
		t.Fatal(err)
	}
	if m := store.message(asstID); m.Status != db.StatusComplete || m.Content != "worth the wait" || calls.Load() != 2 {
		t.Fatalf("stored %s %q, upstream calls %d", m.Status, m.Content, calls.Load())
	}
}

// A conversation keeps working when its stored model drops out of the live
// listing, as long as the provider is enabled; other unlisted models are
// still rejected.
func TestUnlistedStoredModel(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "still here: " + req.Model}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	// Simulate a model that was valid when chosen but is no longer listed.
	store.mu.Lock()
	conv := store.convs[c.ID]
	conv.Provider, conv.Model = "s", "s-retired-listing"
	store.convs[c.ID] = conv
	store.mu.Unlock()

	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer cancel()
	defer resp.Body.Close()
	done := waitEvent(t, evs, "done")
	if got := done.data["assistant_message"].(map[string]any)["content"]; got != "still here: s-retired-listing" {
		t.Fatalf("content = %v", got)
	}
	// Re-saving the unchanged pair is fine; switching to another unlisted model is not.
	if code := doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"provider": "s", "model": "s-retired-listing", "title": "t"}, nil); code != 200 {
		t.Fatalf("patch unchanged: %d", code)
	}
	if code := doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"model": "s-other-unlisted"}, nil); code != 400 {
		t.Fatalf("patch to unlisted: %d", code)
	}
	resp2 := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go", "provider": "s", "model": "s-other-unlisted"})
	resp2.Body.Close()
	if resp2.StatusCode != 400 {
		t.Fatalf("send with other unlisted model: %d", resp2.StatusCode)
	}
}
