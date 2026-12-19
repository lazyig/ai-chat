package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// seqAPI answers /v1/messages with one scripted response per request (the
// last one repeats) and records the raw request bodies.
type seqAPI struct {
	mu      sync.Mutex
	steps   []func(w http.ResponseWriter)
	bodies  [][]byte
	headers []http.Header
}

func (a *seqAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	n := len(a.bodies)
	a.bodies = append(a.bodies, b)
	a.headers = append(a.headers, r.Header.Clone())
	step := a.steps[min(n, len(a.steps)-1)]
	a.mu.Unlock()
	step(w)
}

func (a *seqAPI) body(t *testing.T, n int) map[string]any {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if n >= len(a.bodies) {
		t.Fatalf("request %d not made (%d requests)", n, len(a.bodies))
	}
	var m map[string]any
	if err := json.Unmarshal(a.bodies[n], &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (a *seqAPI) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.bodies)
}

type ev struct{ name, data string }

func stream(evs ...ev) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		sseHeaders(w)
		for _, e := range evs {
			sse(w, e.name, e.data)
		}
	}
}

func apiError(status int, msg string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		b, _ := json.Marshal(msg)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":`+string(b)+`}}`)
	}
}

func searchReq(model string) provider.Request {
	return provider.Request{Model: model, Tools: provider.Tools{WebSearch: true},
		Messages: []provider.Message{{Role: "user", Content: "who won?"}}}
}

func extra(t *testing.T, p *provider.Part) map[string]any {
	t.Helper()
	m := map[string]any{}
	if len(p.Extra) > 0 {
		if err := json.Unmarshal(p.Extra, &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func mustStream(t *testing.T, p *Provider, req provider.Request) <-chan provider.Event {
	t.Helper()
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func rawFromTurn(t *testing.T, p *Provider, req provider.Request) []byte {
	t.Helper()
	r := providertest.Collect(mustStream(t, p, req))
	if r.Done == nil || r.Done.Raw == nil {
		t.Fatalf("no raw %+v", r)
	}
	return r.Done.Raw
}

func replayReq(raw []byte, model string) provider.Request {
	req := searchReq(model)
	req.Messages = []provider.Message{{Role: "user", Content: "q1"}, {Role: "assistant", Content: "proj", Raw: raw}, {Role: "user", Content: "q2"}}
	return req
}
