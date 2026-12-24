package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-chat/internal/provider/openai"
)

// Exercise the real Responses adapter through the API send/regenerate/edit
// routes, backed by the same store harness used by the other providers.
func TestOpenAIStatelessReplacement(t *testing.T) {
	up := &recordingUpstream{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"gpt-6.3-astra"}]}`)
			return
		}
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		up.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []string{
			`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"unique reply"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","content":[{"type":"output_text","text":"unique reply","annotations":[{"type":"url_citation","url":"https://example.com","title":"Example","end_index":12}]}]}}`,
			`{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":4,"output_tokens":2}}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	t.Cleanup(server.Close)
	p := openai.New(openai.Options{APIKey: "fake-key", BaseURL: server.URL + "/v1", HTTPClient: server.Client()})
	_, ts := newTestServer(t, newFakeStore(), Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "openai", "model": "gpt-6.3-astra", "settings": map[string]any{"web_search": true}})
	base := ts.URL + "/api/conversations/" + c.ID
	_, events := streamTurn(t, base+"/messages", map[string]any{"content": "original question"})
	if events["done"] == nil {
		t.Fatalf("send: %v", events)
	}
	m := events["done"]["assistant_message"].(map[string]any)
	if m["content"] != "unique reply" {
		t.Fatalf("text: %v", m)
	}
	var cites bool
	for _, part := range m["parts"].([]any) {
		v := part.(map[string]any)
		if v["type"] == "text" && v["cites"] != nil {
			cites = true
		}
	}
	if !cites {
		t.Fatal("citation not persisted")
	}
	var conv convResponse
	doJSON(t, "GET", base, nil, &conv)
	_, events = streamTurn(t, base+"/regenerate", nil)
	if events["done"] == nil {
		t.Fatalf("regenerate: %v", events)
	}
	if got := up.last(); strings.Contains(got, "unique reply") || !strings.Contains(got, "original question") || !strings.Contains(got, `"store":false`) {
		t.Fatalf("regeneration has wrong input: %s", got)
	}
	_, events = streamTurn(t, base+"/edit", map[string]any{"message_id": conv.Messages[0].ID, "content": "edited question"})
	if events["done"] == nil {
		t.Fatalf("edit: %v", events)
	}
	if got := up.last(); strings.Contains(got, "unique reply") || strings.Contains(got, "original question") || !strings.Contains(got, "edited question") {
		t.Fatalf("edit has wrong input: %s", got)
	}
}
