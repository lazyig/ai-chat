package anthropic

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// boundServer streams web search/fetch calls with the given result JSON
// per call and records request bodies.
func boundServer(t *testing.T, calls []string) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(ev, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data)
			w.(http.Flusher).Flush()
		}
		send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"usage":{"input_tokens":100,"output_tokens":1}}}`)
		for i, res := range calls {
			name, typ := "web_search", "web_search_tool_result"
			if strings.Contains(res, "fetch") {
				name, typ = "web_fetch", "web_fetch_tool_result"
			}
			send("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"server_tool_use","id":"s%d","name":%q,"input":{}}}`, 2*i, i, name))
			send("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, 2*i))
			send("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":%q,"tool_use_id":"s%d","content":%s}}`, 2*i+1, typ, i, res))
			send("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, 2*i+1))
		}
		send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`)
		send("message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(ts.Close)
	return ts, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), bodies...) }
}

func guestReq(steps, bound int) provider.Request {
	return provider.Request{Model: "claude-haiku-5-5", MaxTokens: 1000, OutputBudget: 1000,
		Tools:          provider.Tools{WebSearch: true, WebFetch: true, WebSearchMaxUses: 2, WebFetchMaxUses: 1, ForceDirect: true, WebFetchMaxContentTokens: 4000},
		StepInputBound: bound, ToolStepLimit: steps,
		Messages: []provider.Message{{Role: "user", Content: "go"}}}
}

func pauseReason(r providertest.Result) string {
	for _, n := range r.Notices {
		if n.Kind == provider.NoticePauseLimit {
			return fmt.Sprint(n.Detail["reason"])
		}
	}
	return ""
}

func TestGuestBoundsCutTheRequest(t *testing.T) {
	small := `[{"type":"web_search_result","url":"https://a.example/","title":"a","encrypted_content":"x"}]`
	zero := 0
	for name, c := range map[string]struct {
		calls        []string
		steps, bound int
		want         string
	}{
		"tool steps":    {[]string{small, small, small}, 2, 100_000, "tool_steps"},
		"input budget":  {[]string{small, `[{"type":"web_search_result","url":"https://b.example/","title":"b","encrypted_content":"` + strings.Repeat("y", 5000) + `"}]`}, 5, 3000, "input_budget"},
		"binary fetch":  {[]string{`{"type":"web_fetch_result","url":"https://c.example/x.pdf","content":{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}},"fetch":1}`}, 5, 100_000, "binary_fetch"},
		"within bounds": {[]string{small}, 5, 100_000, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ts, bodies := boundServer(t, c.calls)
			p := New(Options{APIKey: "sk-ant-test", BaseURL: ts.URL, MaxRetries: &zero})
			ch, err := p.Stream(context.Background(), guestReq(c.steps, c.bound))
			if err != nil {
				t.Fatal(err)
			}
			r := providertest.Collect(ch)
			if got := pauseReason(r); got != c.want {
				t.Fatalf("pause reason %q, want %q (%+v)", got, c.want, r)
			}
			var u provider.Usage
			for _, ev := range r.Events {
				if ev.Type == provider.EventUsage {
					u = ev.Usage
				}
			}
			if c.want != "" && (u.Final || r.Done == nil || r.Done.StopReason != provider.StopPauseLimit) {
				t.Fatalf("a cut request must end as pause_limit with usage not final: %+v", r)
			}
			if b := bodies()[0]; !strings.Contains(b, `"max_content_tokens":4000`) {
				t.Fatalf("web fetch without max_content_tokens: %s", b)
			}
		})
	}
}
