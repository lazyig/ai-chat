//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/openai"
	"ai-chat/internal/share"
)

// The same app quota transaction protects an OpenAI guest turn, including
// exact framing tokens and a refused count before any generation is sent.
func TestShareOpenAIExactReservation(t *testing.T) {
	var countFailed atomic.Bool
	countFailed.Store(true)
	var streams atomic.Int32
	var mu sync.Mutex
	var counted map[string]any
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"gpt-6.3-astra"}]}`)
		case "/v1/responses/input_tokens":
			if countFailed.Load() {
				http.Error(w, "count unavailable", 503)
				return
			}
			mu.Lock()
			if err := json.NewDecoder(r.Body).Decode(&counted); err != nil {
				t.Error(err)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"response.input_tokens","input_tokens":200}`)
		case "/v1/responses":
			streams.Add(1)
			var b map[string]any
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Error(err)
			}
			mu.Lock()
			for _, k := range []string{"model", "input", "instructions", "reasoning"} {
				if !reflect.DeepEqual(counted[k], b[k]) {
					t.Errorf("%s differs from counted input", k)
				}
			}
			mu.Unlock()
			if b["max_output_tokens"] != float64(800) || b["tools"] != nil || b["store"] != false {
				t.Errorf("generation exceeded reservation: %v", b)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello guest\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[],\"usage\":{\"input_tokens\":200,\"output_tokens\":7}}}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	p := openai.New(openai.Options{APIKey: "test-key", BaseURL: up.URL + "/v1", HTTPClient: up.Client()})
	e := newShareEnv(t, envConfig{providers: []provider.Provider{p}})
	tbl := share.WeightTable{Models: []share.ModelWeight{{Pattern: "openai:*", InputPerMTok: share.CreditUnit, OutputPerMTok: share.CreditUnit}}}
	if r := e.owner("PUT", "/api/share/credit-weights", map[string]any{"weights": json.RawMessage(tbl.MustJSON())}); r.code != 200 {
		t.Fatalf("weights: %d %s", r.code, r.body)
	}
	policy := guestPolicy()
	policy.Models.Allowed = []share.ModelRef{{Provider: "openai", Model: "gpt-6.3-astra"}}
	policy.Models.Default = policy.Models.Allowed[0]
	policy.Models.GuestCanChoose = false
	policy.Features.AttachmentTypes = []string{share.AttachText}
	policy.Features.WebSearch, policy.Features.WebFetch, policy.Features.CodeExecution = false, false, false
	policy.SystemPrompt = "Fixed system prompt"
	// The count must succeed even without a credit limit; no byte fallback.
	policy.Limits.Link.Credits = nil
	id, lid, secret := e.createLink(policy, nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	_, evs, raw := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "hi"})
	e.waitStreams()
	if ev := lastEvent(evs, "error"); ev == nil || ev["kind"] != KindInputCountFailed {
		t.Fatalf("count failure: %s", raw)
	}
	if row := e.lastUsage(id); row.Charged == nil || row.Charged.Credits != 0 || (row.Dispatched != nil && *row.Dispatched) || streams.Load() != 0 {
		t.Fatalf("charged or dispatched after count failure: %+v", row)
	}
	countFailed.Store(false)
	credits := share.Credits(1000)
	policy.Limits.Link.Credits = &credits
	id, lid, secret = e.createLink(policy, nil)
	g = e.joined(lid, secret)
	cid = g.newConversation()
	_, evs, raw = g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "hi"})
	e.waitStreams()
	if lastEvent(evs, "done") == nil || streams.Load() != 1 {
		t.Fatalf("successful guest turn: %s", raw)
	}
	row := e.lastUsage(id)
	if row.Charged == nil || row.Charged.Credits != 207 {
		t.Fatalf("wrong exact settlement: %+v", row)
	}
}
