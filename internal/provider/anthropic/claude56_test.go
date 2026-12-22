package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"ai-chat/internal/provider"
)

// Claude 5.6 gets the current-generation defaults without the Models API
// (web fetch and block binding depend on the static table).
func TestStaticClaude56(t *testing.T) {
	p := newTestProvider(t, &seqAPI{})
	if p.RecommendedModel() != "claude-opus-5-6" {
		t.Fatalf("recommended %q", p.RecommendedModel())
	}
	for _, m := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
		c := p.Caps(m)
		if !c.ThinkingDisplay || !c.WebSearch || !c.WebSearchDynamic || !c.WebFetch || !c.CodeExecution || c.Fast {
			t.Fatalf("%s: caps %+v", m, c)
		}
		if n := p.MaxTokensFor(m, 0); n != defaultMaxTokens {
			t.Fatalf("%s: max_tokens %d", m, n)
		}
	}
}

// Token counting with re-sent thinking blocks: bound with drop_block, and
// counted as text when the blocks are refused (a model marked as not taking
// the thinking parameter sends none, so a changed history is a 400).
func TestCountInputReplayThinking(t *testing.T) {
	const model = "claude-opus-5-6"
	for _, unsupported := range []bool{false, true} {
		var bodies []string
		p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			if unsupported && strings.Contains(string(b), `"signature"`) {
				apiError(400, "messages.1.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation.")(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":7}`)
		}))
		if unsupported {
			p.markUnsupported(model)
		}
		raw, err := json.Marshal(rawEnvelope{V: rawVersion, Provider: "anthropic", Account: provider.Account(p.apiKey), Model: model,
			Frames: []rawFrame{{StopReason: "end_turn", Blocks: []json.RawMessage{
				json.RawMessage(`{"type":"thinking","thinking":"","signature":"sig"}`),
				json.RawMessage(`{"type":"text","text":"a"}`),
			}}}})
		if err != nil {
			t.Fatal(err)
		}
		n, err := p.CountInput(context.Background(), replayReq(raw, model))
		if err != nil || n != 7 {
			t.Fatalf("unsupported=%v: n=%d err=%v", unsupported, n, err)
		}
		last := bodies[len(bodies)-1]
		if unsupported {
			if len(bodies) != 2 || strings.Contains(last, `"signature"`) || !strings.Contains(last, "proj") {
				t.Fatalf("text retry: %d requests, last %s", len(bodies), last)
			}
		} else if len(bodies) != 1 || !strings.Contains(last, `"signature"`) || !strings.Contains(last, "drop_block") {
			t.Fatalf("replay: %d requests, last %s", len(bodies), last)
		}
	}
}
