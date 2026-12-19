package anthropic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// Regression tests from the phase B review (Claude reviewer + Codex).

// A max_uses validation 400 naming the tool type is not "unsupported": no
// fallback, nothing remembered.
func TestToolFallbackNotOnValidationError(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){
		apiError(400, "tools.0.web_search_20260209.max_uses: Input should be less than or equal to 10"), searchStream()}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-sonnet-5-5")))
	if r.Err == nil || api.count() != 1 || !p.Caps("claude-sonnet-5-5").WebSearchDynamic {
		t.Fatalf("err=%v requests=%d dynamic=%v", r.Err, api.count(), p.Caps("claude-sonnet-5-5").WebSearchDynamic)
	}
}

// A replay 400 (messages.* path) naming web_fetch goes to the text retry
// and leaves web fetch on.
func TestReplayErrorNamingWebFetch(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){searchStream(),
		apiError(400, "messages.1.content.0: server_tool_use block for web_fetch is not supported without a matching web_fetch_tool_result"),
		searchStream()}}
	p := newTestProvider(t, api)
	raw := rawFromTurn(t, p, searchReq("claude-sonnet-5-5"))
	req := replayReq(raw, "claude-sonnet-5-5")
	req.Tools.WebFetch = true
	r := providertest.Collect(mustStream(t, p, req))
	b3 := api.body(t, 2)
	tb, _ := json.Marshal(b3["tools"])
	mb, _ := json.Marshal(b3["messages"])
	if r.Err != nil || !strings.Contains(string(tb), "web_fetch_20260209") || strings.Contains(string(mb), "encrypted_content") || !p.Caps("claude-sonnet-5-5").WebFetch {
		t.Fatalf("err=%v tools=%s raw re-sent=%v fetch caps=%v", r.Err, tb, strings.Contains(string(mb), "encrypted_content"), p.Caps("claude-sonnet-5-5").WebFetch)
	}
}

// A replay error mentioning thinking with "Extra inputs" must not disable
// thinking/effort capabilities.
func TestReplayErrorDoesNotPoisonCaps(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){searchStream(),
		apiError(400, "messages.1.content.0.thinking.foo: Extra inputs are not permitted"), searchStream()}}
	p := newTestProvider(t, api)
	p.caps["claude-haiku-5-5"] = provider.Capabilities{ThinkingDisplay: true, WebSearch: true, Efforts: []string{"low", "high"}}
	raw := rawFromTurn(t, p, searchReq("claude-haiku-5-5"))
	req := replayReq(raw, "claude-haiku-5-5")
	req.Effort = "low"
	r := providertest.Collect(mustStream(t, p, req))
	if c := p.Caps("claude-haiku-5-5"); r.Err != nil || !c.ThinkingDisplay || len(c.Efforts) == 0 {
		t.Fatalf("err=%v caps=%+v", r.Err, c)
	}
	if b := api.body(t, 2); b["output_config"] == nil {
		t.Fatal("effort dropped after a replay error")
	}
}

// Request too long with re-sent frames: one retry as text.
func TestContextTooLongWithReplay(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){searchStream(),
		apiError(400, "prompt is too long: 1200000 tokens > 1000000 maximum"), searchStream()}}
	p := newTestProvider(t, api)
	raw := rawFromTurn(t, p, searchReq("claude-haiku-5-5"))
	r := providertest.Collect(mustStream(t, p, replayReq(raw, "claude-haiku-5-5")))
	api.mu.Lock()
	body := string(api.bodies[2])
	api.mu.Unlock()
	if r.Err != nil || api.count() != 3 || !strings.Contains(body, `"proj"`) {
		t.Fatalf("err=%v requests=%d", r.Err, api.count())
	}
}

// Search and fetch fall back independently (two 400s in a row).
func TestIndependentToolFallbacks(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){
		apiError(400, "tools.0: 'web_search_20260209' is not supported on this model"),
		apiError(400, "tools.1: web_fetch is not available for this model"),
		searchStream()}}
	p := newTestProvider(t, api)
	req := searchReq("claude-sonnet-5-5")
	req.Tools.WebFetch = true
	r := providertest.Collect(mustStream(t, p, req))
	tools := api.body(t, 2)["tools"].([]any)
	if r.Err != nil || api.count() != 3 || len(tools) != 1 || tools[0].(map[string]any)["type"] != "web_search_20250305" {
		t.Fatalf("err=%v requests=%d tools=%v", r.Err, api.count(), tools)
	}
}

// Mixed history (raw / text / raw): roles alternate, raw content intact.
func TestMixedHistory(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){searchStream()}}
	p := newTestProvider(t, api)
	raw := rawFromTurn(t, p, searchReq("claude-haiku-5-5"))
	req := searchReq("claude-haiku-5-5")
	req.Messages = []provider.Message{{Role: "user", Content: "q1"}, {Role: "assistant", Content: "p1", Raw: raw},
		{Role: "user", Content: "q2"}, {Role: "assistant", Content: "p2"}, {Role: "user", Content: "q3"},
		{Role: "assistant", Content: "p3", Raw: raw}, {Role: "user", Content: "q4"}}
	providertest.Collect(mustStream(t, p, req))
	msgs := api.body(t, 1)["messages"].([]any)
	var roles []string
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "user,assistant,user,assistant,user,assistant,user" {
		t.Fatalf("roles %v", roles)
	}
	for _, i := range []int{1, 5} {
		var types []string
		for _, b := range msgs[i].(map[string]any)["content"].([]any) {
			types = append(types, b.(map[string]any)["type"].(string))
		}
		if strings.Join(types, ",") != "server_tool_use,web_search_tool_result,text,text" {
			t.Fatalf("msg %d types %v", i, types)
		}
	}
}

// Empty text blocks are not re-sent in continuations nor stored.
func TestEmptyTextBlockDropped(t *testing.T) {
	emptyText := `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	frame := stream(ev{"message_start", msgStart}, ev{"content_block_start", emptyText}, ev{"content_block_stop", stop0},
		ev{"content_block_start", strings.Replace(textStart2, `"index":2`, `"index":1`, 1)},
		ev{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"x"}}`},
		ev{"content_block_stop", stop1},
		ev{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"pause_turn"},"usage":{"output_tokens":1}}`}, ev{"message_stop", msgStop})
	api := &seqAPI{steps: []func(http.ResponseWriter){frame, searchStream()}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	msgs := api.body(t, 1)["messages"].([]any)
	content := msgs[len(msgs)-1].(map[string]any)["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["text"] != "x" {
		t.Fatalf("continuation content %v", content)
	}
	var env rawEnvelope
	_ = json.Unmarshal(r.Done.Raw, &env)
	if len(env.Frames[0].Blocks) != 1 {
		t.Fatalf("stored frame %s", env.Frames[0].Blocks)
	}
}

// Codex P1: a continuation re-sending thinking blocks binds them even when
// the turn started without thinking parameters.
func TestContinuationBindsThinking(t *testing.T) {
	think := `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`
	sig := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQBCgIYAh=="}}`
	frame := stream(ev{"message_start", msgStart}, ev{"content_block_start", think}, ev{"content_block_delta", sig}, ev{"content_block_stop", stop0},
		ev{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"pause_turn"},"usage":{"output_tokens":1}}`}, ev{"message_stop", msgStop})
	api := &seqAPI{steps: []func(http.ResponseWriter){frame, searchStream()}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if api.body(t, 0)["thinking"] != nil {
		t.Fatal("first request had thinking parameters")
	}
	th, _ := api.body(t, 1)["thinking"].(map[string]any)
	if th == nil || th["display"] != "omitted" || th["block_binding"].(map[string]any)["prefix_mismatch_behavior"] != "drop_block" {
		t.Fatalf("continuation thinking %v", api.body(t, 1)["thinking"])
	}
	api.mu.Lock()
	beta := api.headers[1].Get("anthropic-beta")
	api.mu.Unlock()
	if beta != "thinking-binding-controls-2026-08-01" {
		t.Fatalf("beta %q", beta)
	}
}

// Codex P2: an exhausted tool quota is not replenished by a continuation.
func TestQuotaExhaustedStopsContinuation(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){pauseFrame("A", "container_1", 1), searchStream()}}
	ts := httptest.NewServer(api)
	t.Cleanup(ts.Close)
	zero := 0
	p := New(Options{APIKey: testKey, BaseURL: ts.URL, MaxRetries: &zero, WebSearchMaxUses: 1})
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	if api.count() != 1 || r.Done == nil || r.Done.StopReason != provider.StopPauseLimit || r.Done.Raw != nil ||
		len(r.Notices) == 0 || r.Notices[len(r.Notices)-1].Detail["reason"] != "tool_quota" {
		t.Fatalf("requests=%d done=%+v notices=%+v", api.count(), r.Done, r.Notices)
	}
}

// Claude LOW: frames dropped over the turn budget end a pause with their
// own kind.
func TestPauseTooLarge(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){pauseFrame("A", "container_1", 1)}}
	p := newTestProvider(t, api)
	req := searchReq("claude-haiku-5-5")
	req.TurnBudget = 600
	r := providertest.Collect(mustStream(t, p, req))
	if api.count() != 1 || r.Done == nil || r.Done.StopReason != provider.StopPauseTooLarge {
		t.Fatalf("requests=%d done=%+v", api.count(), r.Done)
	}
}

// The sources part is re-sent only when it changed.
func TestSourcesReemittedOnlyOnChange(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){stream(ev{"message_start", msgStart}, ev{"content_block_start", toolStart},
		ev{"content_block_delta", toolInput1}, ev{"content_block_delta", toolInput2}, ev{"content_block_stop", stop0},
		ev{"content_block_start", searchResult}, ev{"content_block_stop", stop1},
		ev{"content_block_start", textStart2}, ev{"content_block_delta", cite2}, ev{"content_block_delta", text2}, ev{"content_block_stop", stop2},
		ev{"content_block_start", textStart3}, ev{"content_block_delta", strings.Replace(cite2, `"index":2`, `"index":3`, 1)},
		ev{"content_block_delta", text3}, ev{"content_block_stop", stop3},
		ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop})}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	n := 0
	for _, e := range r.Events {
		if e.Type == provider.EventPartEnd && e.Part.Type == "sources" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("sources sent %d times", n)
	}
}
