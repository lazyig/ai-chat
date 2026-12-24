package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"ai-chat/internal/provider"
)

// The counted input and billed generation have identical context;
// guest generation is bounded without any tool calls.
func TestResponsesGuestQuota(t *testing.T) {
	var counted object
	var mu sync.Mutex
	p := newMock(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses/input_tokens":
			mu.Lock()
			defer mu.Unlock()
			if err := json.NewDecoder(r.Body).Decode(&counted); err != nil {
				t.Error(err)
			}
			if counted["max_output_tokens"] != nil || counted["stream"] != nil || counted["store"] != nil {
				t.Errorf("count body includes generation options: %v", counted)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"response.input_tokens","input_tokens":17}`)
		case "/v1/responses":
			mu.Lock()
			defer mu.Unlock()
			var b object
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Error(err)
			}
			for _, k := range []string{"model", "input", "instructions", "reasoning"} {
				if !reflect.DeepEqual(counted[k], b[k]) {
					t.Errorf("different %s", k)
				}
			}
			if b["max_output_tokens"] != float64(512) || b["tools"] != nil || b["store"] != false {
				t.Errorf("unbounded request: %v", b)
			}
			writeEvents(w, `{"type":"response.output_text.delta","delta":"done"}`, `{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":17,"output_tokens":4}}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	req := provider.Request{Model: "gpt-6.3-astra", System: "fixed", Messages: []provider.Message{{Role: "user", Content: "hi"}}, MaxTokens: 512, OutputBudget: 512, Effort: provider.EffortLow}
	n, err := p.CountInput(context.Background(), req)
	if err != nil || n != 17 {
		t.Fatalf("count=%d err=%v", n, err)
	}
	es := collect(t, p, req)
	if es[len(es)-1].Type != provider.EventDone || es[len(es)-2].Usage.OutputTokens != 4 || !es[len(es)-2].Usage.Final {
		t.Fatalf("unexpected result %#v", es)
	}
	req.Tools.WebSearch = true
	if _, err := p.Stream(context.Background(), req); err == nil {
		t.Fatal("guest hosted tool allowed")
	}
	req.Tools.WebSearch = false
	req.MaxTokens = 513
	if _, err := p.Stream(context.Background(), req); err == nil {
		t.Fatal("guest cap exceeded")
	}
}
