package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/provider"
)

const testKey = "sk-ant-test-SECRET-0123456789"

func newTestProvider(t *testing.T, h http.Handler) *Provider {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	zero := 0
	return New(Options{APIKey: testKey, BaseURL: ts.URL, MaxRetries: &zero})
}

// sse writes one SSE event and flushes.
func sse(w http.ResponseWriter, event, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	w.(http.Flusher).Flush()
}

func sseHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("request-id", "req_test")
	w.WriteHeader(http.StatusOK)
}

const (
	evMessageStart = `{"type":"message_start","message":{"id":"msg_01","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":25,"cache_creation_input_tokens":0,"cache_read_input_tokens":3,"output_tokens":1}}}`
	evThinkStart   = `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`
	evThinkDelta   = `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"secret reasoning"}}`
	evSigDelta     = `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQBCgIYAh"}}`
	evBlockStop0   = `{"type":"content_block_stop","index":0}`
	evTextStart    = `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`
	evBlockStop1   = `{"type":"content_block_stop","index":1}`
	evMessageDelta = `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":42}}`
	evMessageStop  = `{"type":"message_stop"}`
)

func textDelta(s string) string {
	b, _ := json.Marshal(s)
	return `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":` + string(b) + `}}`
}

func collect(t *testing.T, ch <-chan provider.Event) (string, []provider.Event) {
	t.Helper()
	var b strings.Builder
	var evs []provider.Event
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return b.String(), evs
			}
			evs = append(evs, ev)
			if ev.Type == provider.EventDelta {
				b.WriteString(ev.Text)
			}
		case <-timeout:
			t.Fatal("stream did not finish")
		}
	}
}

func userReq(model string) provider.Request {
	return provider.Request{
		Model:  model,
		System: "Be brief.",
		Messages: []provider.Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: "hello"},
			{Role: "user", Content: "how are you?"},
		},
	}
}

func TestStreamTextUsageAndRequest(t *testing.T) {
	var body map[string]any
	var gotKey, gotPath string
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotKey = r.URL.Path, r.Header.Get("X-Api-Key")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		sse(w, "content_block_start", evThinkStart)
		sse(w, "content_block_delta", evThinkDelta)
		sse(w, "content_block_delta", evSigDelta)
		sse(w, "content_block_stop", evBlockStop0)
		sse(w, "content_block_start", evTextStart)
		sse(w, "ping", `{"type":"ping"}`)
		for _, s := range []string{"Hello", ", ", "world", "!\n\n안녕"} {
			sse(w, "content_block_delta", textDelta(s))
		}
		sse(w, "content_block_stop", evBlockStop1)
		sse(w, "message_delta", evMessageDelta)
		sse(w, "message_stop", evMessageStop)
	}))
	ch, err := p.Stream(context.Background(), userReq("claude-sonnet-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	text, evs := collect(t, ch)
	if text != "Hello, world!\n\n안녕" {
		t.Fatalf("text = %q", text)
	}
	var types []string
	for _, ev := range evs {
		types = append(types, string(ev.Type))
	}
	if got := strings.Join(types, ","); got != "usage,delta,delta,delta,delta,usage,done" {
		t.Fatalf("events = %s", got)
	}
	if u := evs[0].Usage; u.InputTokens != 28 || u.OutputTokens != 1 {
		t.Fatalf("first usage = %+v", u)
	}
	if u := evs[len(evs)-2].Usage; u.InputTokens != 28 || u.OutputTokens != 42 {
		t.Fatalf("final usage = %+v", u)
	}
	if last := evs[len(evs)-1]; last.StopReason != "end_turn" {
		t.Fatalf("stop reason = %q", last.StopReason)
	}

	if gotPath != "/v1/messages" || gotKey != testKey {
		t.Fatalf("path %q key %q", gotPath, gotKey)
	}
	if body["model"] != "claude-sonnet-5-5" || body["stream"] != true || body["max_tokens"] != float64(defaultMaxTokens) {
		t.Fatalf("body = %v", body)
	}
	sys, _ := body["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["text"] != "Be brief." {
		t.Fatalf("system = %v", body["system"])
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %v", body["messages"])
	}
	for i, want := range []string{"user", "assistant", "user"} {
		if role := msgs[i].(map[string]any)["role"]; role != want {
			t.Fatalf("message %d role = %v", i, role)
		}
	}
}

func TestNoSystemParamWhenEmpty(t *testing.T) {
	var body map[string]any
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		sse(w, "message_delta", evMessageDelta)
		sse(w, "message_stop", evMessageStop)
	}))
	req := userReq("claude-haiku-5-5")
	req.System = "  "
	ch, _ := p.Stream(context.Background(), req)
	collect(t, ch)
	if _, ok := body["system"]; ok {
		t.Fatalf("system should be omitted: %v", body["system"])
	}
}

func TestMidStreamError(t *testing.T) {
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		sse(w, "content_block_start", evTextStart)
		sse(w, "content_block_delta", textDelta("partial "))
		sse(w, "error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"},"request_id":"req_x"}`)
	}))
	ch, _ := p.Stream(context.Background(), userReq("claude-opus-5-5"))
	text, evs := collect(t, ch)
	last := evs[len(evs)-1]
	if text != "partial " || last.Type != provider.EventError {
		t.Fatalf("text %q last %+v", text, last)
	}
	if !strings.Contains(last.Err.Error(), "overloaded (529)") {
		t.Fatalf("err = %v", last.Err)
	}
}

func TestTruncatedStreamIsError(t *testing.T) {
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		sse(w, "content_block_start", evTextStart)
		sse(w, "content_block_delta", textDelta("cut"))
		// connection closes without message_stop
	}))
	ch, _ := p.Stream(context.Background(), userReq("claude-opus-5-5"))
	_, evs := collect(t, ch)
	if last := evs[len(evs)-1]; last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "ended unexpectedly") {
		t.Fatalf("last = %+v", last)
	}
}

func TestStopReasons(t *testing.T) {
	cases := map[string]string{
		"refusal":                       "declined",
		"model_context_window_exceeded": "too long",
		"max_tokens":                    "",
	}
	for reason, wantErr := range cases {
		t.Run(reason, func(t *testing.T) {
			p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				sse(w, "message_start", evMessageStart)
				sse(w, "content_block_start", evTextStart)
				sse(w, "content_block_delta", textDelta("x"))
				sse(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"`+reason+`","stop_sequence":null},"usage":{"output_tokens":5}}`)
				sse(w, "message_stop", evMessageStop)
			}))
			ch, _ := p.Stream(context.Background(), userReq("claude-opus-5-5"))
			_, evs := collect(t, ch)
			last := evs[len(evs)-1]
			if wantErr == "" {
				if last.Type != provider.EventDone || last.StopReason != reason {
					t.Fatalf("last = %+v", last)
				}
				return
			}
			if last.Type != provider.EventError || !strings.Contains(last.Err.Error(), wantErr) {
				t.Fatalf("last = %+v", last)
			}
		})
	}
}

func TestHTTPErrors(t *testing.T) {
	cases := []struct {
		status    int
		typ, msg  string
		want      string
		forbidden string
	}{
		{401, "authentication_error", "invalid x-api-key " + testKey, "invalid API key (401)", testKey},
		{429, "rate_limit_error", "Number of request tokens has exceeded your per-minute rate limit", "rate limit exceeded (429)", ""},
		{529, "overloaded_error", "Overloaded", "overloaded (529)", ""},
		{400, "invalid_request_error", "prompt is too long: 1200000 tokens > 1000000 maximum", "too long for this model's context window", ""},
		{404, "not_found_error", "model: claude-nope", "not found (404): model: claude-nope", ""},
		{500, "api_error", "Internal server error", "server error (500)", ""},
		{400, "invalid_request_error", "messages: roles must alternate " + testKey, "invalid request: messages: roles must alternate [redacted]", testKey},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.status, c.typ), func(t *testing.T) {
			p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("request-id", "req_err")
				w.WriteHeader(c.status)
				fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":%q},"request_id":"req_err"}`, c.typ, c.msg)
			}))
			ch, err := p.Stream(context.Background(), userReq("claude-opus-5-5"))
			if err != nil {
				t.Fatal(err)
			}
			_, evs := collect(t, ch)
			if len(evs) != 1 || evs[0].Type != provider.EventError {
				t.Fatalf("events = %+v", evs)
			}
			msg := evs[0].Err.Error()
			if !strings.Contains(msg, c.want) {
				t.Fatalf("err = %q, want %q", msg, c.want)
			}
			if strings.Contains(msg, testKey) || strings.Contains(msg, "sk-ant") {
				t.Fatalf("error leaks the key: %q", msg)
			}
		})
	}
}

func TestCancelClosesUpstream(t *testing.T) {
	upstreamDone := make(chan struct{})
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		sse(w, "content_block_start", evTextStart)
		sse(w, "content_block_delta", textDelta("first"))
		<-r.Context().Done() // the client must abort the request
		close(upstreamDone)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := p.Stream(ctx, userReq("claude-opus-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Type == provider.EventDelta {
			break
		}
	}
	cancel()
	select {
	case <-upstreamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream request was not cancelled")
	}
	for ev := range ch { // channel must close; no terminal event required after cancel
		if ev.Type == provider.EventDone {
			t.Fatalf("unexpected done after cancel")
		}
	}
}

func TestModelsAPIAndFallback(t *testing.T) {
	t.Run("api", func(t *testing.T) {
		var calls int
		p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			calls++
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[
				{"type":"model","id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5","created_at":"2026-09-28T00:00:00Z","lifecycle":"active","max_tokens":128000},
				{"type":"model","id":"claude-opus-5-5","display_name":"Claude Opus 5.5","created_at":"2026-09-01T00:00:00Z","lifecycle":"active","max_tokens":128000,"max_input_tokens":1000000},
				{"type":"model","id":"claude-old-1","display_name":"Claude Old","created_at":"2024-01-01T00:00:00Z","lifecycle":"deprecated","max_tokens":8192},
				{"type":"model","id":"claude-small-9","display_name":"Claude Small","created_at":"2026-01-01T00:00:00Z","lifecycle":"active","max_tokens":8192}
			],"has_more":false,"first_id":"claude-opus-5-5","last_id":"claude-small-9"}`)
		}))
		if got := p.Models(); len(got) != len(StaticModels) {
			t.Fatalf("before refresh should serve the static list, got %+v", got)
		}
		if err := p.ModelCache().Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := p.Models()
		// Current-generation models first (static order), then the rest in API order.
		// Deprecated models are kept, last.
		if len(got) != 4 || got[0] != (provider.Model{ID: "claude-opus-5-5", Name: "Claude Opus 5.5"}) || got[1].ID != "claude-sonnet-5-5" || got[2].ID != "claude-small-9" || got[3].ID != "claude-old-1" {
			t.Fatalf("models = %+v", got)
		}
		if !p.ModelCache().Live() || calls != 1 {
			t.Fatalf("live=%v calls=%d", p.ModelCache().Live(), calls)
		}
		// max_tokens: default for static models, clamped to the API limit.
		if n := p.MaxTokensFor("claude-opus-5-5", 0); n != defaultMaxTokens {
			t.Fatalf("opus max tokens = %d", n)
		}
		if n := p.MaxTokensFor("claude-small-9", 0); n != 8192 {
			t.Fatalf("small max tokens = %d", n)
		}
		if n := p.MaxTokensFor("claude-small-9", 100000); n != 8192 {
			t.Fatalf("requested max tokens should clamp, got %d", n)
		}
		if n := p.MaxTokensFor("claude-unknown", 0); n != unknownMaxTokens {
			t.Fatalf("unknown max tokens = %d", n)
		}
	})
	t.Run("fallback", func(t *testing.T) {
		p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
		}))
		err := p.ModelCache().Refresh(context.Background())
		if err == nil || !strings.Contains(err.Error(), "invalid API key") {
			t.Fatalf("err = %v", err)
		}
		got := p.Models()
		if len(got) != len(StaticModels) || got[0].ID != Recommended || p.ModelCache().Live() {
			t.Fatalf("models = %+v", got)
		}
	})
}

func TestConfiguredMaxTokens(t *testing.T) {
	p := New(Options{APIKey: testKey, MaxTokens: 4096})
	if n := p.MaxTokensFor("claude-opus-5-5", 0); n != 4096 {
		t.Fatalf("configured = %d", n)
	}
	if n := p.MaxTokensFor("claude-opus-5-5", 1000); n != 1000 {
		t.Fatalf("request override = %d", n)
	}
}

func TestStreamRejectsEmpty(t *testing.T) {
	p := New(Options{APIKey: testKey})
	if _, err := p.Stream(context.Background(), provider.Request{Model: "claude-opus-5-5"}); err == nil {
		t.Fatal("expected error")
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	var calls int
	var first, second time.Time
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			first = time.Now()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "3600") // an hour: must be capped
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		second = time.Now()
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		sse(w, "content_block_start", evTextStart)
		sse(w, "content_block_delta", textDelta("ok"))
		sse(w, "message_delta", evMessageDelta)
		sse(w, "message_stop", evMessageStop)
	}))
	defer ts.Close()
	p := New(Options{APIKey: testKey, BaseURL: ts.URL, MaxRetryAfter: 300 * time.Millisecond})
	ch, err := p.Stream(context.Background(), userReq("claude-opus-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	text, evs := collect(t, ch)
	if text != "ok" || evs[len(evs)-1].Type != provider.EventDone || calls != 2 {
		t.Fatalf("text %q calls %d", text, calls)
	}
	if wait := second.Sub(first); wait > 3*time.Second {
		t.Fatalf("waited %s; Retry-After was not capped", wait)
	}
}

func TestStreamReturnsBeforeRequest(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer ts.Close()
	defer close(release)
	zero := 0
	p := New(Options{APIKey: testKey, BaseURL: ts.URL, MaxRetries: &zero})
	done := make(chan struct{})
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if _, err := p.Stream(ctx, userReq("claude-opus-5-5")); err != nil {
			t.Error(err)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stream blocked on the upstream request")
	}
}

func TestRedactBeforeTruncate(t *testing.T) {
	msg := strings.Repeat("x", 295) + testKey
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, msg)
	}))
	ch, _ := p.Stream(context.Background(), userReq("claude-opus-5-5"))
	_, evs := collect(t, ch)
	got := evs[len(evs)-1].Err.Error()
	if strings.Contains(got, testKey[:6]) {
		t.Fatalf("key prefix leaked: %q", got[len(got)-40:])
	}
}

// usage.speed (the speed the API applied) reaches the usage events; the
// last reported value wins, and a stream without it leaves Speed empty.
func TestUsageSpeed(t *testing.T) {
	fastStart := strings.Replace(evMessageStart, `"output_tokens":1}`, `"output_tokens":1,"speed":"fast"}`, 1)
	cases := []struct {
		name, start, delta, want string
	}{
		{"fast", fastStart, evMessageDelta, "fast"},
		{"none", evMessageStart, evMessageDelta, ""},
		{"delta", evMessageStart, strings.Replace(evMessageDelta, `"output_tokens":42}`, `"output_tokens":42,"speed":"standard"}`, 1), "standard"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				sse(w, "message_start", c.start)
				sse(w, "content_block_start", evTextStart)
				sse(w, "content_block_delta", textDelta("hi"))
				sse(w, "content_block_stop", evBlockStop1)
				sse(w, "message_delta", c.delta)
				sse(w, "message_stop", evMessageStop)
			}))
			ch, err := p.Stream(context.Background(), userReq("claude-opus-5-5"))
			if err != nil {
				t.Fatal(err)
			}
			_, evs := collect(t, ch)
			var last provider.Usage
			n := 0
			for _, ev := range evs {
				if ev.Type == provider.EventUsage {
					last, n = ev.Usage, n+1
				}
			}
			if n == 0 {
				t.Fatal("no usage event")
			}
			if last.Speed != c.want {
				t.Fatalf("speed = %q, want %q", last.Speed, c.want)
			}
		})
	}
}

func TestErrorKinds(t *testing.T) {
	cases := map[int]string{401: provider.KindAuth, 429: provider.KindRateLimit, 529: provider.KindOverloaded, 500: provider.KindProvider}
	for status, kind := range cases {
		p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			io.WriteString(w, `{"type":"error","error":{"type":"x","message":"m"}}`)
		}))
		ch, err := p.Stream(context.Background(), userReq("claude-opus-5-5"))
		if err != nil {
			t.Fatal(err)
		}
		_, evs := collect(t, ch)
		var pe *provider.Error
		if e := evs[len(evs)-1].Err; !errors.As(e, &pe) || pe.Kind != kind {
			t.Errorf("%d: %#v", status, e)
		}
	}
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 300000 tokens > 200000 maximum"}}`)
	}))
	ch, _ := p.Stream(context.Background(), userReq("claude-opus-5-5"))
	_, evs := collect(t, ch)
	if provider.KindOf(evs[len(evs)-1].Err) != provider.KindContextTooLong {
		t.Fatalf("context too long: %v", evs[len(evs)-1].Err)
	}
}
