package google

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/auth"
	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

const testKey = "AIzaTEST-SECRET-0123456789"

// fastRetry keeps the production attempt count but without backoff delays.
var fastRetry = &genai.HTTPRetryOptions{
	Attempts: genai.Ptr[int32](3), InitialDelay: genai.Ptr(0.0), MaxDelay: genai.Ptr(0.0), Jitter: genai.Ptr(0.0),
}

func newAIStudio(t *testing.T, h http.Handler) *Provider {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	p, err := NewAIStudio(context.Background(), testKey, Options{BaseURL: ts.URL, Retry: fastRetry})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const platformKey = "AQ.PLATFORM-EXPRESS-SECRET-0123456789"

type fakeTokens struct{}

func (fakeTokens) Token(context.Context) (*auth.Token, error) {
	return &auth.Token{Value: "fake-adc-token", Type: "Bearer", Expiry: time.Now().Add(time.Hour)}, nil
}

// newAgentPlatform builds the ADC-mode provider with injected credentials (a fake
// token source instead of real ADC discovery); the SDK's own authenticated
// transport adds the Bearer header.
func newAgentPlatform(t *testing.T, h http.Handler) *Provider {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	creds := auth.NewCredentials(&auth.CredentialsOptions{TokenProvider: fakeTokens{}})
	p, err := NewAgentPlatform(context.Background(), "my-proj", "", Options{BaseURL: ts.URL, Credentials: creds, Retry: fastRetry})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newAgentPlatformExpress(t *testing.T, h http.Handler) *Provider {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	p, err := NewAgentPlatformExpress(context.Background(), platformKey, Options{BaseURL: ts.URL, Retry: fastRetry})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func sseHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
}

// chunk writes one SSE data event the way the Gemini API does (CRLF framing).
func chunk(w http.ResponseWriter, v string) {
	fmt.Fprintf(w, "data: %s\r\n\r\n", v)
	w.(http.Flusher).Flush()
}

func textChunk(text string, thought bool) string {
	b, _ := json.Marshal(text)
	th := ""
	if thought {
		th = `,"thought":true`
	}
	return `{"candidates":[{"content":{"parts":[{"text":` + string(b) + th + `}],"role":"model"},"index":0}],"usageMetadata":{"promptTokenCount":12,"totalTokenCount":12},"modelVersion":"gemini-3.8-flash","responseId":"r1"}`
}

const finalChunk = `{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":7,"thoughtsTokenCount":5,"totalTokenCount":24},"modelVersion":"gemini-3.8-flash","responseId":"r1"}`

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

func req() provider.Request {
	return provider.Request{
		Model:  "gemini-3.8-flash",
		System: "Be brief.",
		Messages: []provider.Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: "hello"},
			{Role: "user", Content: "how are you?"},
		},
	}
}

func streamOK(w http.ResponseWriter) {
	sseHeaders(w)
	chunk(w, textChunk("I am thinking", true))
	chunk(w, textChunk("Fine", false))
	chunk(w, textChunk(", thanks", false))
	chunk(w, textChunk("! 좋아요", false))
	chunk(w, finalChunk)
}

func TestStreamAIStudio(t *testing.T) {
	var body map[string]any
	var path, key string
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key = r.URL.String(), r.Header.Get("X-Goog-Api-Key")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		streamOK(w)
	}))
	ch, err := p.Stream(context.Background(), req())
	if err != nil {
		t.Fatal(err)
	}
	text, evs := collect(t, ch)
	if text != "Fine, thanks! 좋아요" {
		t.Fatalf("text = %q (thought parts must be skipped)", text)
	}
	var types []string
	for _, ev := range evs {
		types = append(types, string(ev.Type))
	}
	if got := strings.Join(types, ","); got != "usage,delta,delta,delta,usage,done" {
		t.Fatalf("events = %s", got)
	}
	if u := evs[len(evs)-2].Usage; u.InputTokens != 12 || u.OutputTokens != 12 {
		t.Fatalf("usage = %+v", u)
	}
	if last := evs[len(evs)-1]; last.StopReason != "stop" {
		t.Fatalf("stop = %q", last.StopReason)
	}

	if path != "/v1beta/models/gemini-3.8-flash:streamGenerateContent?alt=sse" || key != testKey {
		t.Fatalf("path %q key %q", path, key)
	}
	si, _ := body["systemInstruction"].(map[string]any)
	if si == nil || si["parts"].([]any)[0].(map[string]any)["text"] != "Be brief." {
		t.Fatalf("systemInstruction = %v", body["systemInstruction"])
	}
	contents, _ := body["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("contents = %v", body["contents"])
	}
	for i, want := range []string{"user", "model", "user"} {
		if role := contents[i].(map[string]any)["role"]; role != want {
			t.Fatalf("content %d role = %v", i, role)
		}
	}
	if gc, ok := body["generationConfig"].(map[string]any); ok && gc["maxOutputTokens"] != nil {
		t.Fatalf("maxOutputTokens should be unset by default: %v", gc)
	}
}

// genai 1.78+ defaults the Gemini API to v1; the AI Studio client must stay
// on v1beta, even when GOOGLE_GENAI_API_VERSION says otherwise.
func TestAIStudioPinsV1Beta(t *testing.T) {
	t.Setenv("GOOGLE_GENAI_API_VERSION", "v1")
	p := newAIStudio(t, http.NotFoundHandler())
	if got := p.client.ClientConfig().HTTPOptions.APIVersion; got != "v1beta" {
		t.Fatalf("APIVersion = %q, want v1beta", got)
	}
}

func TestStreamAgentPlatform(t *testing.T) {
	var path, authz, apiKey string
	var body map[string]any
	p := newAgentPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authz, apiKey = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Goog-Api-Key")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		streamOK(w)
	}))
	if p.ID() != AgentPlatformID || p.Name() != "Agent Platform" {
		t.Fatalf("id/name = %s/%s", p.ID(), p.Name())
	}
	r := req()
	r.MaxTokens = 2048
	ch, _ := p.Stream(context.Background(), r)
	text, evs := collect(t, ch)
	if text != "Fine, thanks! 좋아요" || evs[len(evs)-1].Type != provider.EventDone {
		t.Fatalf("text %q events %+v", text, evs)
	}
	if path != "/v1beta1/projects/my-proj/locations/global/publishers/google/models/gemini-3.8-flash:streamGenerateContent" {
		t.Fatalf("path = %q", path)
	}
	if authz != "Bearer fake-adc-token" || apiKey != "" {
		t.Fatalf("ADC mode auth: Authorization %q, x-goog-api-key %q", authz, apiKey)
	}
	gc, _ := body["generationConfig"].(map[string]any)
	if gc["maxOutputTokens"] != float64(2048) {
		t.Fatalf("generationConfig = %v", body["generationConfig"])
	}
	// Thinking model: thought summaries requested (activity during reasoning).
	if tc, _ := gc["thinkingConfig"].(map[string]any); tc["includeThoughts"] != true {
		t.Fatalf("thinkingConfig = %v", gc["thinkingConfig"])
	}
}

func TestThinks(t *testing.T) {
	for id, want := range map[string]bool{"gemini-2.5-flash": true, "gemini-3.8-flash": true, "gemini-3.5-flash-lite": true,
		"gemini-2.0-flash": false, "gemma-3-27b": false, "custom": false} {
		if thinks(id) != want {
			t.Errorf("thinks(%q) = %v", id, !want)
		}
	}
}

func TestStreamAgentPlatformExpress(t *testing.T) {
	var path, query, authz, apiKey string
	p := newAgentPlatformExpress(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		authz, apiKey = r.Header.Get("Authorization"), r.Header.Get("X-Goog-Api-Key")
		streamOK(w)
	}))
	if p.ID() != AgentPlatformID {
		t.Fatalf("id = %s", p.ID())
	}
	ch, _ := p.Stream(context.Background(), req())
	text, evs := collect(t, ch)
	if text != "Fine, thanks! 좋아요" || evs[len(evs)-1].Type != provider.EventDone {
		t.Fatalf("text %q events %+v", text, evs)
	}
	// Express mode: no project/location prefix, key in the header (not the
	// query string), no Bearer token.
	if path != "/v1beta1/publishers/google/models/gemini-3.8-flash:streamGenerateContent" || query != "alt=sse" {
		t.Fatalf("path = %q query = %q", path, query)
	}
	if apiKey != platformKey || authz != "" {
		t.Fatalf("express auth: x-goog-api-key set=%v, Authorization %q", apiKey == platformKey, authz)
	}
}

func TestMidStreamError(t *testing.T) {
	t.Run("error object", func(t *testing.T) {
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			chunk(w, textChunk("partial ", false))
			// The SDK recognises a bare JSON error object as a stream error.
			fmt.Fprint(w, `{"error":{"code":503,"message":"The model is overloaded. Please try again later.","status":"UNAVAILABLE"}}`+"\r\n\r\n")
		}))
		ch, _ := p.Stream(context.Background(), req())
		text, evs := collect(t, ch)
		last := evs[len(evs)-1]
		if text != "partial " || last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "overloaded or unavailable (503)") {
			t.Fatalf("text %q last %+v", text, last)
		}
	})
	t.Run("data error", func(t *testing.T) {
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			chunk(w, textChunk("partial ", false))
			chunk(w, `{"error":{"code":500,"message":"Internal error encountered.","status":"INTERNAL"}}`)
		}))
		ch, _ := p.Stream(context.Background(), req())
		text, evs := collect(t, ch)
		last := evs[len(evs)-1]
		// genai 1.76+ surfaces an error object in an SSE data line as an
		// APIError, so it maps like an HTTP error with that code.
		if text != "partial " || last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "server error (500)") {
			t.Fatalf("text %q last %+v", text, last)
		}
	})
}

func TestFinishReasons(t *testing.T) {
	cases := map[string]string{"SAFETY": "blocked (SAFETY)", "MAX_TOKENS": "", "RECITATION": "blocked"}
	for reason, wantErr := range cases {
		t.Run(reason, func(t *testing.T) {
			p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sseHeaders(w)
				chunk(w, textChunk("x", false))
				chunk(w, `{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"finishReason":"`+reason+`","index":0}]}`)
			}))
			ch, _ := p.Stream(context.Background(), req())
			_, evs := collect(t, ch)
			last := evs[len(evs)-1]
			if wantErr == "" {
				if last.Type != provider.EventDone || last.StopReason != "max_tokens" {
					t.Fatalf("last = %+v", last)
				}
				return
			}
			if last.Type != provider.EventError || !strings.Contains(last.Err.Error(), wantErr) {
				t.Fatalf("last = %+v", last)
			}
		})
	}
	t.Run("prompt blocked", func(t *testing.T) {
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sseHeaders(w)
			chunk(w, `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":5}}`)
		}))
		ch, _ := p.Stream(context.Background(), req())
		_, evs := collect(t, ch)
		if last := evs[len(evs)-1]; last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "prompt was blocked (PROHIBITED_CONTENT)") {
			t.Fatalf("last = %+v", last)
		}
	})
}

func TestHTTPErrors(t *testing.T) {
	cases := []struct {
		code        int
		status, msg string
		platform    bool
		want        string
		express     bool
	}{
		{400, "INVALID_ARGUMENT", "API key not valid. Please pass a valid API key.", false, "invalid credentials (400); check GEMINI_API_KEY", false},
		{401, "UNAUTHENTICATED", "Request had invalid authentication credentials.", true, "invalid credentials (401); check the Agent Platform credentials", false},
		{429, "RESOURCE_EXHAUSTED", "Resource has been exhausted (e.g. check quota).", false, "rate limit or quota exceeded (429)", false},
		{400, "INVALID_ARGUMENT", "The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).", false, "too long for this model's context window", false},
		{404, "NOT_FOUND", "models/gemini-nope is not found for API version v1beta", false, "model not found (404)", false},
		{403, "PERMISSION_DENIED", "Vertex AI API has not been used in project my-proj", true, "permission denied (403)", false},
		{500, "INTERNAL", "Internal error " + testKey, false, "server error (500)", false},
		{401, "UNAUTHENTICATED", "API key not valid. Please pass a valid API key. " + platformKey, true, "invalid credentials (401); check AGENT_PLATFORM_API_KEY", true},
		{401, "UNAUTHENTICATED", "API keys are not supported by this API. Expected OAuth2 access token or other authentication credentials that assert a principal.", true, "not available with an API key (express mode)", true},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.code, c.status), func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.code)
				fmt.Fprintf(w, `{"error":{"code":%d,"message":%q,"status":%q}}`, c.code, c.msg, c.status)
			})
			p := newAIStudio(t, h)
			if c.express {
				p = newAgentPlatformExpress(t, h)
			} else if c.platform {
				p = newAgentPlatform(t, h)
			}
			ch, err := p.Stream(context.Background(), req())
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
			if strings.Contains(msg, testKey) || strings.Contains(msg, platformKey) {
				t.Fatalf("leaks key: %q", msg)
			}
		})
	}
}

func TestCancelClosesUpstream(t *testing.T) {
	upstreamDone := make(chan struct{})
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		chunk(w, textChunk("first", false))
		<-r.Context().Done()
		close(upstreamDone)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := p.Stream(ctx, req())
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
	for ev := range ch {
		if ev.Type == provider.EventDone {
			t.Fatal("unexpected done after cancel")
		}
	}
}

func TestModelList(t *testing.T) {
	t.Run("aistudio", func(t *testing.T) {
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/models") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("pageToken") == "" {
				fmt.Fprint(w, `{"models":[
					{"name":"models/gemini-3.5-flash-lite","displayName":"Gemini 3.5 Flash-Lite","supportedGenerationMethods":["generateContent","countTokens"]},
					{"name":"models/embedding-001","displayName":"Embedding 001","supportedGenerationMethods":["embedContent"]},
					{"name":"models/gemini-3.8-flash-tts","displayName":"Gemini 3.8 Flash TTS","supportedGenerationMethods":["generateContent"]},
					{"name":"models/gemini-flash-latest","displayName":"Gemini Flash Latest","supportedGenerationMethods":["generateContent"]},
					{"name":"models/gemini-2.5-flash-preview-09-2025","displayName":"Gemini 2.5 Flash Preview Sep 2025","supportedGenerationMethods":["generateContent"]}
				],"nextPageToken":"p2"}`)
				return
			}
			fmt.Fprint(w, `{"models":[
				{"name":"models/gemini-3.8-flash","displayName":"Gemini 3.8 Flash","supportedGenerationMethods":["generateContent","countTokens"]},
				{"name":"models/gemini-3.1-pro-preview","displayName":"Gemini 3.1 Pro Preview","supportedGenerationMethods":["generateContent"]},
				{"name":"models/gemini-4-argon","displayName":"Gemini 4 Argon","supportedGenerationMethods":["generateContent"]},
				{"name":"models/gemini-3.8-flash-nogen","supportedGenerationMethods":["countTokens"]},
				{"name":"models/gemma-4-31b-it","displayName":"Gemma 4 31B","supportedGenerationMethods":["generateContent"]}
			]}`)
		}))
		if err := p.ModelCache().Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, m := range p.Models() {
			ids = append(ids, m.ID+"="+m.Name)
		}
		want := "gemini-4-argon=Gemini 4 Argon,gemini-3.8-flash=Gemini 3.8 Flash,gemini-3.5-flash-lite=Gemini 3.5 Flash-Lite,gemini-3.1-pro-preview=Gemini 3.1 Pro Preview"
		if got := strings.Join(ids, ","); got != want {
			t.Fatalf("models:\n got %s\nwant %s", got, want)
		}
	})
	t.Run("agent platform names", func(t *testing.T) {
		p := newAgentPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"publisherModels":[
				{"name":"publishers/google/models/gemini-3.8-flash","versionId":"001"},
				{"name":"publishers/google/models/gemini-2.0-flash"},
				{"name":"publishers/google/models/gemini-1.5-pro"},
				{"name":"publishers/google/models/imagen-4.0-generate-001"}
			]}`)
		}))
		if err := p.ModelCache().Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := p.Models()
		if len(got) != 1 || got[0] != (provider.Model{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash"}) {
			t.Fatalf("models = %+v", got)
		}
	})
	t.Run("agent platform express", func(t *testing.T) {
		// Express mode serves the verified static list without calling the
		// listing (which rejects API keys).
		var calls int
		p := newAgentPlatformExpress(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			http.Error(w, "unexpected", http.StatusTeapot)
		}))
		if err := p.ModelCache().Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := p.Models()
		if calls != 0 || len(got) != len(AgentPlatformStaticModels) || p.RecommendedModel() != "gemini-3.8-flash" {
			t.Fatalf("calls %d models %+v rec %s", calls, got, p.RecommendedModel())
		}
		for _, m := range got {
			if m.ID == "gemini-4-argon" {
				t.Fatal("gemini-4-argon is not available in express mode")
			}
		}
	})
	t.Run("agent platform adc fallback", func(t *testing.T) {
		p := newAgentPlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":403,"message":"Permission denied on resource","status":"PERMISSION_DENIED"}}`)
		}))
		if err := p.ModelCache().Refresh(context.Background()); err == nil {
			t.Fatal("expected error")
		}
		if got := p.Models(); len(got) != len(AgentPlatformStaticModels) || got[0].ID != AgentPlatformStaticModels[0].ID {
			t.Fatalf("models = %+v", got)
		}
	})
	t.Run("fallback", func(t *testing.T) {
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":403,"message":"Method doesn't allow unregistered callers","status":"PERMISSION_DENIED"}}`)
		}))
		if err := p.ModelCache().Refresh(context.Background()); err == nil {
			t.Fatal("expected error")
		}
		got := p.Models()
		if len(got) != len(StaticModels) || p.RecommendedModel() != Recommended || p.ModelCache().Live() {
			t.Fatalf("models = %+v", got)
		}
	})
}

func TestConstruction(t *testing.T) {
	if _, err := NewAIStudio(context.Background(), "", Options{}); err == nil {
		t.Fatal("empty key must fail")
	}
	if _, err := NewAgentPlatform(context.Background(), "", "global", Options{}); err == nil {
		t.Fatal("empty project must fail")
	}
	if _, err := NewAgentPlatformExpress(context.Background(), "", Options{}); err == nil {
		t.Fatal("empty Agent Platform API key must fail")
	}
}

func TestPrettyName(t *testing.T) {
	if got := prettyName("gemini-3.8-flash-lite"); got != "Gemini 3.8 Flash Lite" {
		t.Fatal(got)
	}
}

// TestRealListingShape replays the Gemini API model listing captured on
// 2026-10-20 (names, display names and methods only).
func TestRealListingShape(t *testing.T) {
	fixture, err := os.ReadFile("testdata/gemini_models_2026-10.json")
	if err != nil {
		t.Fatal(err)
	}
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(fixture)
	}))
	if err := p.ModelCache().Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range p.Models() {
		ids = append(ids, m.ID)
	}
	want := []string{
		"gemini-4-argon", "gemini-3.8-flash", "gemini-3.7-flash", "gemini-3.6-flash",
		"gemini-3.5-flash", "gemini-3.5-flash-lite", "gemini-3.1-flash-lite",
		"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite",
		"gemini-3.1-pro-preview", "gemini-3.1-flash-lite-preview", "gemini-3-flash-preview",
	}
	if got := strings.Join(ids, ","); got != strings.Join(want, ",") {
		t.Fatalf("models:\n got %s\nwant %s", got, strings.Join(want, ","))
	}
	if got := p.RecommendedModel(); got != "gemini-3.8-flash" {
		t.Fatalf("recommended = %s", got)
	}
}

// Transient errors before the first chunk are retried (3 attempts); errors
// after streaming started are not (text would be duplicated).
func TestRetries(t *testing.T) {
	t.Run("503 then success", func(t *testing.T) {
		var calls atomic.Int32
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) < 3 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"error":{"code":503,"message":"This model is currently experiencing high demand.","status":"UNAVAILABLE"}}`)
				return
			}
			streamOK(w)
		}))
		ch, _ := p.Stream(context.Background(), req())
		text, evs := collect(t, ch)
		if text != "Fine, thanks! 좋아요" || evs[len(evs)-1].Type != provider.EventDone || calls.Load() != 3 {
			t.Fatalf("text %q calls %d last %+v", text, calls.Load(), evs[len(evs)-1])
		}
	})
	t.Run("gives up after 3 attempts", func(t *testing.T) {
		var calls atomic.Int32
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"code":429,"message":"Resource exhausted","status":"RESOURCE_EXHAUSTED"}}`)
		}))
		ch, _ := p.Stream(context.Background(), req())
		_, evs := collect(t, ch)
		if calls.Load() != 3 || evs[len(evs)-1].Type != provider.EventError {
			t.Fatalf("calls %d events %+v", calls.Load(), evs)
		}
	})
	t.Run("no retry after first chunk", func(t *testing.T) {
		var calls atomic.Int32
		p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			sseHeaders(w)
			chunk(w, textChunk("partial ", false))
			fmt.Fprint(w, `{"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`+"\r\n\r\n")
		}))
		ch, _ := p.Stream(context.Background(), req())
		text, evs := collect(t, ch)
		if calls.Load() != 1 || text != "partial " || evs[len(evs)-1].Type != provider.EventError {
			t.Fatalf("calls %d text %q", calls.Load(), text)
		}
	})
}

// A key that straddles the 300-rune truncation point must not leak a prefix.
func TestRedactBeforeTruncate(t *testing.T) {
	msg := strings.Repeat("x", 295) + testKey
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"code":400,"message":%q,"status":"INVALID_ARGUMENT"}}`, msg)
	}))
	ch, _ := p.Stream(context.Background(), req())
	_, evs := collect(t, ch)
	got := evs[len(evs)-1].Err.Error()
	if strings.Contains(got, testKey[:5]) {
		t.Fatalf("key prefix leaked: %q", got[len(got)-40:])
	}
}
