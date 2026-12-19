package openaicompat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ai-chat/internal/provider"
)

const testKey = "sk-compat-test-SECRET-0123456789"

func newTestProvider(t *testing.T, key string, models []string, h http.Handler) *Provider {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return New(Options{Name: "local", BaseURL: ts.URL + "/v1/", APIKey: key, Models: models})
}

func sseHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
}

// write writes raw text and flushes.
func write(w http.ResponseWriter, s string) {
	io.WriteString(w, s)
	w.(http.Flusher).Flush()
}

func basicReq() provider.Request {
	return provider.Request{
		Model:    "m1",
		Messages: []provider.Message{{Role: "user", Content: "hi"}},
	}
}

// collect drains ch, checking the terminal-event contract.
func collect(t *testing.T, ch <-chan provider.Event) (string, []provider.Event) {
	t.Helper()
	var b strings.Builder
	var evs []provider.Event
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				if len(evs) == 0 {
					t.Fatal("channel closed without events")
				}
				last := evs[len(evs)-1]
				if last.Type != provider.EventDone && last.Type != provider.EventError {
					t.Fatalf("last event %q is not terminal", last.Type)
				}
				for _, e := range evs[:len(evs)-1] {
					if e.Type == provider.EventDone || e.Type == provider.EventError {
						t.Fatalf("terminal event %q before the end", e.Type)
					}
				}
				return b.String(), evs
			}
			if ev.Type == provider.EventDelta {
				b.WriteString(ev.Text)
			}
			evs = append(evs, ev)
		case <-timeout:
			t.Fatal("timed out waiting for events")
		}
	}
}

func lastUsage(evs []provider.Event) (provider.Usage, bool) {
	var u provider.Usage
	found := false
	for _, e := range evs {
		if e.Type == provider.EventUsage {
			u, found = e.Usage, true
		}
	}
	return u, found
}

func streamOK(t *testing.T, p *Provider) (string, []provider.Event) {
	t.Helper()
	ch, err := p.Stream(context.Background(), basicReq())
	if err != nil {
		t.Fatal(err)
	}
	return collect(t, ch)
}

func TestOllamaStyle(t *testing.T) {
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		write(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`+"\n\n")
		write(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Hel"},"finish_reason":null}]}`+"\n\n")
		write(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}`+"\n\n")
		write(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":""},"finish_reason":"stop"}]}`+"\n\n")
		write(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13}}`+"\n\n")
		write(w, "data: [DONE]\n\n")
	}))
	text, evs := streamOK(t, p)
	if text != "Hello" {
		t.Fatalf("text = %q", text)
	}
	u, ok := lastUsage(evs)
	if !ok || u.InputTokens != 11 || u.OutputTokens != 2 {
		t.Fatalf("usage = %+v (found %v)", u, ok)
	}
	last := evs[len(evs)-1]
	if last.Type != provider.EventDone || last.StopReason != "stop" {
		t.Fatalf("last = %+v", last)
	}
}

func TestLlamaCppStyle(t *testing.T) {
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		write(w, ": keep-alive comment\n\n")
		write(w, "event: message\n")
		write(w, `data:{"choices":[{"index":0,"delta":{"reasoning_content":"thinking hard"},"finish_reason":null}]}`+"\n\n")
		write(w, `data:{"choices":[{"index":0,"delta":{"reasoning":"more thoughts"},"finish_reason":null}]}`+"\r\n\r\n")
		write(w, `data:{"choices":[{"index":0,"delta":{"content":"Answer"},"finish_reason":null}]}`+"\n\n")
		write(w, `data:{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":7},"timings":{"prompt_n":5,"predicted_n":7,"predicted_per_second":41.2}}`+"\n\n")
		write(w, "data:[DONE]\n\n")
	}))
	text, evs := streamOK(t, p)
	if text != "Answer" {
		t.Fatalf("text = %q (reasoning must be skipped)", text)
	}
	u, ok := lastUsage(evs)
	if !ok || u.InputTokens != 5 || u.OutputTokens != 7 {
		t.Fatalf("usage = %+v (found %v)", u, ok)
	}
	if last := evs[len(evs)-1]; last.Type != provider.EventDone {
		t.Fatalf("last = %+v", last)
	}
}

func TestVLLMStyleLengthNoUsage(t *testing.T) {
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		write(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`+"\n\n")
		write(w, `data: {"choices":[{"index":0,"delta":{"content":"cut sh"},"finish_reason":"length"}]}`+"\n\n")
		write(w, "data: [DONE]\n\n")
	}))
	text, evs := streamOK(t, p)
	if text != "cut sh" {
		t.Fatalf("text = %q", text)
	}
	if _, ok := lastUsage(evs); ok {
		t.Fatal("unexpected usage event")
	}
	last := evs[len(evs)-1]
	if last.Type != provider.EventDone || last.StopReason != provider.StopMaxTokens {
		t.Fatalf("last = %+v", last)
	}
}

func TestContentFilter(t *testing.T) {
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		write(w, `data: {"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"content_filter"}]}`+"\n\n")
		write(w, "data: [DONE]\n\n")
	}))
	_, evs := streamOK(t, p)
	last := evs[len(evs)-1]
	if last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "content filter") {
		t.Fatalf("last = %+v", last)
	}
}

func TestMidStreamError(t *testing.T) {
	for name, errJSON := range map[string]string{
		"object": `{"error":{"message":"model crashed with key ` + testKey + `","type":"server_error"}}`,
		"string": `{"error":"model crashed with key ` + testKey + `"}`,
		"vllm":   `{"object":"error","message":"model crashed with key ` + testKey + `","code":500}`,
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProvider(t, testKey, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				write(w, `data: {"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`+"\n\n")
				write(w, "data: "+errJSON+"\n\n")
				write(w, `data: {"choices":[{"index":0,"delta":{"content":"never"},"finish_reason":null}]}`+"\n\n")
			}))
			text, evs := streamOK(t, p)
			if text != "partial" {
				t.Fatalf("text = %q", text)
			}
			last := evs[len(evs)-1]
			if last.Type != provider.EventError {
				t.Fatalf("last = %+v", last)
			}
			msg := last.Err.Error()
			if !strings.HasPrefix(msg, "local: ") || !strings.Contains(msg, "model crashed") {
				t.Fatalf("err = %q", msg)
			}
			if strings.Contains(msg, testKey) || !strings.Contains(msg, "[redacted]") {
				t.Fatalf("key not redacted: %q", msg)
			}
		})
	}
}

func TestBareJSONErrorBody(t *testing.T) {
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write(w, `{"error":{"message":"model is loading"}}`)
	}))
	_, evs := streamOK(t, p)
	last := evs[len(evs)-1]
	if last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "model is loading") {
		t.Fatalf("last = %+v", last)
	}
}

func TestHTTPErrors(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   []string
	}{
		{401, `{"error":{"message":"Incorrect API key provided: ` + testKey + `"}}`, []string{"local: ", "invalid or missing API key (401)"}},
		{403, `{"error":"forbidden for ` + testKey + `"}`, []string{"local: ", "permission denied (403)", "[redacted]"}},
		{404, `{"error":{"message":"model 'm1' not found, try pulling it first; key=` + testKey + `"}}`, []string{"local: ", `model "m1" not found (404)`, "[redacted]"}},
		{429, `{"error":"slow down"}`, []string{"local: ", "(429)"}},
		{500, `{"error":{"message":"internal failure near ` + testKey + `"}}`, []string{"local: ", "server error (500)", "internal failure", "[redacted]"}},
		{503, "<html>Service Unavailable " + testKey + "</html>", []string{"local: ", "server error (503)", "[redacted]"}},
		{400, `{"detail":"temperature must be positive"}`, []string{"local: ", "invalid request (400)", "temperature must be positive"}},
		{400, `{"error":{"message":"This model's maximum context length is 4096 tokens. However, you requested 9000 tokens"}}`, []string{"local: ", "too long for this model's context window"}},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			p := newTestProvider(t, testKey, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			_, evs := streamOK(t, p)
			if len(evs) != 1 || evs[0].Type != provider.EventError {
				t.Fatalf("events = %+v", evs)
			}
			msg := evs[0].Err.Error()
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Errorf("err %q lacks %q", msg, w)
				}
			}
			if strings.Contains(msg, testKey) || strings.Contains(msg, "SECRET") {
				t.Errorf("key leaked: %q", msg)
			}
		})
	}
}

func TestRedactBeforeTruncate(t *testing.T) {
	// The key straddles the 300-rune cut: no prefix of it may survive.
	body := `{"error":"` + strings.Repeat("x", 290) + testKey + `"}`
	p := newTestProvider(t, testKey, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, body)
	}))
	_, evs := streamOK(t, p)
	msg := evs[len(evs)-1].Err.Error()
	if strings.Contains(msg, "sk-compat") || strings.Contains(msg, "SECRET") {
		t.Fatalf("key prefix leaked: %q", msg)
	}
}

func TestConnectionRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	p := New(Options{Name: "local", BaseURL: "http://user:pw@" + addr + "/v1", APIKey: testKey})
	ch, err := p.Stream(context.Background(), basicReq())
	if err != nil {
		t.Fatal(err)
	}
	_, evs := collect(t, ch)
	msg := evs[len(evs)-1].Err.Error()
	if msg != "local: cannot reach "+addr {
		t.Fatalf("err = %q", msg)
	}
}

func TestRequestShapeAndAuth(t *testing.T) {
	type captured struct {
		path, auth, accept, ctype string
		body                      map[string]any
	}
	got := make(chan captured, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c captured
		c.path, c.auth, c.accept, c.ctype = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Accept"), r.Header.Get("Content-Type")
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		json.NewDecoder(r.Body).Decode(&c.body)
		got <- c
		sseHeaders(w)
		write(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	})

	t.Run("with key and system", func(t *testing.T) {
		p := newTestProvider(t, testKey, nil, h)
		p.maxTokens = 99 // provider default, overridden below
		ch, err := p.Stream(context.Background(), provider.Request{
			Model:     "qwen2.5:0.5b",
			System:    "Be brief.",
			Messages:  []provider.Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "hello"}, {Role: "user", Content: "again"}},
			MaxTokens: 256,
		})
		if err != nil {
			t.Fatal(err)
		}
		collect(t, ch)
		c := <-got
		if c.path != "/v1/chat/completions" {
			t.Errorf("path = %q", c.path)
		}
		if c.auth != "Bearer "+testKey {
			t.Errorf("auth = %q", c.auth)
		}
		if c.ctype != "application/json" || c.accept != "text/event-stream" {
			t.Errorf("content-type %q accept %q", c.ctype, c.accept)
		}
		b := c.body
		if b["model"] != "qwen2.5:0.5b" || b["stream"] != true || b["max_tokens"] != float64(256) {
			t.Errorf("body = %v", b)
		}
		if so, _ := b["stream_options"].(map[string]any); so["include_usage"] != true {
			t.Errorf("stream_options = %v", b["stream_options"])
		}
		msgs, _ := b["messages"].([]any)
		want := [][2]string{{"system", "Be brief."}, {"user", "hi"}, {"assistant", "hello"}, {"user", "again"}}
		if len(msgs) != len(want) {
			t.Fatalf("messages = %v", msgs)
		}
		for i, w := range want {
			m := msgs[i].(map[string]any)
			if m["role"] != w[0] || m["content"] != w[1] {
				t.Errorf("message %d = %v, want %v", i, m, w)
			}
		}
	})

	t.Run("no key, no system, default max_tokens", func(t *testing.T) {
		p := newTestProvider(t, "", nil, h)
		collect(t, mustStream(t, p, basicReq()))
		c := <-got
		if c.auth != "" {
			t.Errorf("auth = %q, want none", c.auth)
		}
		if _, ok := c.body["max_tokens"]; ok {
			t.Errorf("max_tokens sent: %v", c.body)
		}
		msgs, _ := c.body["messages"].([]any)
		if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
			t.Errorf("messages = %v", msgs)
		}
	})

	t.Run("provider max_tokens default", func(t *testing.T) {
		p := newTestProvider(t, "", nil, h)
		p.maxTokens = 512
		collect(t, mustStream(t, p, basicReq()))
		if c := <-got; c.body["max_tokens"] != float64(512) {
			t.Errorf("max_tokens = %v", c.body["max_tokens"])
		}
	})
}

func mustStream(t *testing.T, p *Provider, req provider.Request) <-chan provider.Event {
	t.Helper()
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func TestStreamValidation(t *testing.T) {
	p := New(Options{Name: "local", BaseURL: "http://127.0.0.1:1/v1"})
	if _, err := p.Stream(context.Background(), provider.Request{Model: "m"}); err == nil {
		t.Error("expected error for no messages")
	}
	if _, err := p.Stream(context.Background(), provider.Request{Model: "m", Messages: []provider.Message{{Role: "tool", Content: "x"}}}); err == nil {
		t.Error("expected error for bad role")
	}
}

func TestCancellation(t *testing.T) {
	serverDone := make(chan struct{})
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-r.Context().Done():
				close(serverDone)
				return
			case <-tick.C:
				write(w, `data: {"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}`+"\n\n")
			}
		}
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := p.Stream(ctx, basicReq())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		select {
		case ev := <-ch:
			if ev.Type != provider.EventDelta {
				t.Fatalf("event %d = %+v", i, ev)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no deltas")
		}
	}
	cancel()
	deadline := time.After(2 * time.Second)
	for closed := false; !closed; {
		select {
		case ev, ok := <-ch:
			if !ok {
				closed = true
			} else if ev.Type == provider.EventDone {
				t.Fatalf("done after cancel: %+v", ev)
			}
		case <-deadline:
			t.Fatal("channel not closed promptly after cancel")
		}
	}
	select {
	case <-serverDone:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not see the request context end")
	}
}

func TestEOFHandling(t *testing.T) {
	t.Run("finish without DONE", func(t *testing.T) {
		p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			write(w, `data: {"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`) // no trailing newline
		}))
		text, evs := streamOK(t, p)
		if last := evs[len(evs)-1]; text != "hi" || last.Type != provider.EventDone {
			t.Fatalf("text %q last %+v", text, last)
		}
	})
	t.Run("neither", func(t *testing.T) {
		p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			write(w, `data: {"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`+"\n\n")
		}))
		text, evs := streamOK(t, p)
		last := evs[len(evs)-1]
		if text != "hi" || last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "ended unexpectedly") {
			t.Fatalf("text %q last %+v", text, last)
		}
	})
}

func ids(ms []provider.Model) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	return out
}

func TestModels(t *testing.T) {
	t.Run("listing order and auth", func(t *testing.T) {
		var mu sync.Mutex
		var auth, path string
		p := newTestProvider(t, testKey, []string{"zeta", "alias", "zeta", " "}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			auth, path = r.Header.Get("Authorization"), r.URL.Path
			mu.Unlock()
			io.WriteString(w, `{"object":"list","data":[{"id":"beta","object":"model"},{"id":"zeta"},{"id":"alpha"},{"id":""}]}`)
		}))
		if got := ids(p.Models()); strings.Join(got, ",") != "zeta,alias" {
			t.Fatalf("fallback = %v", got)
		}
		if p.RecommendedModel() != "zeta" {
			t.Fatalf("recommended = %q", p.RecommendedModel())
		}
		if err := p.ModelCache().Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if path != "/v1/models" || auth != "Bearer "+testKey {
			t.Errorf("path %q auth %q", path, auth)
		}
		mu.Unlock()
		if got := strings.Join(ids(p.Models()), ","); got != "zeta,alias,alpha,beta" {
			t.Fatalf("models = %s", got)
		}
	})
	t.Run("fallback on error", func(t *testing.T) {
		p := newTestProvider(t, testKey, []string{"m1", "m2"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			io.WriteString(w, "boom "+testKey)
		}))
		err := p.ModelCache().Refresh(context.Background())
		if err == nil || strings.Contains(err.Error(), testKey) {
			t.Fatalf("err = %v", err)
		}
		if got := strings.Join(ids(p.Models()), ","); got != "m1,m2" {
			t.Fatalf("models = %s", got)
		}
	})
	t.Run("empty listing keeps fallback", func(t *testing.T) {
		p := newTestProvider(t, "", []string{"m1"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Error("unexpected auth header")
			}
			io.WriteString(w, `{"data":[]}`)
		}))
		if err := p.ModelCache().Refresh(context.Background()); err == nil {
			t.Fatal("expected error for empty listing")
		}
		if got := strings.Join(ids(p.Models()), ","); got != "m1" {
			t.Fatalf("models = %s", got)
		}
	})
	t.Run("no configured models", func(t *testing.T) {
		p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"data":[{"id":"b"},{"id":"a"}]}`)
		}))
		if len(p.Models()) != 0 || p.RecommendedModel() != "" {
			t.Fatal("expected no fallback models")
		}
		if err := p.ModelCache().Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(ids(p.Models()), ","); got != "a,b" {
			t.Fatalf("models = %s", got)
		}
	})
}

func TestIdentity(t *testing.T) {
	p := New(Options{Name: "ollama", BaseURL: "http://localhost:11434/v1"})
	if p.ID() != "openai-compat-ollama" || IDFor("x") != "openai-compat-x" || p.Name() != "ollama" {
		t.Fatalf("id %q name %q", p.ID(), p.Name())
	}
	if !strings.Contains(p.FullName(), "ollama") {
		t.Fatalf("full name %q", p.FullName())
	}
}
