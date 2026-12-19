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

// Real stream shapes (Messages API, web_search_20260209): the server tool
// call streams its input, the result block arrives whole at block start,
// cited text blocks get citations_delta before their text.
const (
	msgStart       = `{"type":"message_start","message":{"id":"msg_s1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"container":null,"usage":{"input_tokens":100,"output_tokens":1,"server_tool_use":{"web_search_requests":0}}}}`
	toolStart      = `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{},"caller":{"type":"direct"}}}`
	toolInput1     = `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\": \"nobel"}}`
	toolInput2     = `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":" physics 2026\", \"weight\": 1.50}"}}`
	stop0          = `{"type":"content_block_stop","index":0}`
	searchResult   = `{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_01","content":[{"type":"web_search_result","title":"Nobel Prize 2026","url":"https://www.nobelprize.org/2026","encrypted_content":"EqgfCioIARgBIiQ3","page_age":"October 7, 2026"},{"type":"web_search_result","title":"Bad","url":"javascript:alert(1)","encrypted_content":"Eq2"}],"caller":{"type":"direct"},"future_field":{"x":1.50}}}`
	stop1          = `{"type":"content_block_stop","index":1}`
	textStart2     = `{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`
	cite2          = `{"type":"content_block_delta","index":2,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","cited_text":"Francis Halzen","url":"https://www.nobelprize.org/2026","title":"Nobel Prize 2026","encrypted_index":"Eo8BCioIAhgB"}}}`
	cite2b         = `{"type":"content_block_delta","index":2,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","cited_text":"IceCube","url":"https://icecube.wisc.edu/","title":"IceCube","encrypted_index":"Eo9"}}}`
	text2          = `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Halzen 수상."}}`
	stop2          = `{"type":"content_block_stop","index":2}`
	textStart3     = `{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`
	text3          = `{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":" Done."}}`
	stop3          = `{"type":"content_block_stop","index":3}`
	msgDeltaSearch = `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":50,"server_tool_use":{"web_search_requests":1}}}`
	msgStop        = `{"type":"message_stop"}`
)

func searchStream() func(w http.ResponseWriter) {
	return stream(ev{"message_start", msgStart}, ev{"content_block_start", toolStart}, ev{"content_block_delta", toolInput1},
		ev{"content_block_delta", toolInput2}, ev{"content_block_stop", stop0}, ev{"content_block_start", searchResult},
		ev{"content_block_stop", stop1}, ev{"content_block_start", textStart2}, ev{"content_block_delta", cite2},
		ev{"content_block_delta", cite2b}, ev{"content_block_delta", text2}, ev{"content_block_stop", stop2},
		ev{"content_block_start", textStart3}, ev{"content_block_delta", text3}, ev{"content_block_stop", stop3},
		ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop})
}

func TestWebSearchStreamPartsAndRaw(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){searchStream()}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	if r.Err != nil || r.Text != "Halzen 수상. Done." {
		t.Fatalf("%+v", r)
	}
	// Haiku: no dynamic filtering until verified -> direct callers.
	tools := api.body(t, 0)["tools"].([]any)
	tool := tools[0].(map[string]any)
	if len(tools) != 1 || tool["type"] != "web_search_20260209" || tool["name"] != "web_search" || tool["max_uses"] != float64(DefaultWebSearchMaxUses) ||
		tool["allowed_callers"].([]any)[0] != "direct" {
		t.Fatalf("tools %v", tools)
	}
	var seq []string
	var done provider.Event
	for _, e := range r.Events {
		switch e.Type {
		case provider.EventPartStart, provider.EventPartEnd:
			x := extra(t, e.Part)
			seq = append(seq, string(e.Type)+":"+e.Part.Type+":"+e.Part.Status+":"+string(rune('0'+e.Index)))
			switch {
			case e.Part.Type == "tool_call" && e.Type == provider.EventPartEnd:
				if x["tool"] != "web_search" || x["input"].(map[string]any)["query"] != "nobel physics 2026" {
					t.Fatalf("tool part %v", x)
				}
			case e.Part.Type == "sources":
				web := x["web"].([]any)
				if web[0].(map[string]any)["url"] != "https://www.nobelprize.org/2026" || web[0].(map[string]any)["page_age"] != "October 7, 2026" {
					t.Fatalf("sources %v", web)
				}
				for _, w := range web {
					if strings.HasPrefix(w.(map[string]any)["url"].(string), "javascript") {
						t.Fatal("non-http source kept")
					}
				}
			case e.Part.Type == "text":
				// One cite at the block end (UTF-16: "Halzen 수상." = 10),
				// sources 0 (from the results) and 1 (cited only).
				c := x["cites"].([]any)[0].(map[string]any)
				if c["end"] != float64(10) || len(c["web"].([]any)) != 2 || c["web"].([]any)[1] != float64(1) {
					t.Fatalf("cites %v", x)
				}
			}
		case provider.EventDone:
			done = e
		}
	}
	want := "part_start:tool_call:running:0,part_end:tool_call:running:0,part_end:tool_call:done:0,part_end:sources::1,part_end:sources::1,part_end:text::2"
	if strings.Join(seq, ",") != want {
		t.Fatalf("parts\n got %s\nwant %s", strings.Join(seq, ","), want)
	}
	// Raw frames: the exact wire blocks with deltas applied.
	var env rawEnvelope
	if err := json.Unmarshal(done.Raw, &env); err != nil || env.V != 1 || env.Provider != "anthropic" || env.Account != provider.Account(testKey) ||
		len(env.Frames) != 1 || len(env.Frames[0].Blocks) != 4 || env.Frames[0].StopReason != "end_turn" {
		t.Fatalf("raw %s (%v)", done.Raw, err)
	}
	b := env.Frames[0].Blocks
	if !strings.Contains(string(b[0]), `"input":{"query":"nobel physics 2026","weight":1.50}`) ||
		!strings.Contains(string(b[1]), `"future_field":{"x":1.50}`) || !strings.Contains(string(b[2]), `"citations":[`) ||
		!strings.Contains(string(b[2]), `"encrypted_index":"Eo8BCioIAhgB"`) {
		t.Fatalf("blocks %s", b)
	}
}

func TestWebSearchDynamicOnCapableModels(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){searchStream()}}
	p := newTestProvider(t, api)
	providertest.Collect(mustStream(t, p, searchReq("claude-sonnet-5-5")))
	tool := api.body(t, 0)["tools"].([]any)[0].(map[string]any)
	if tool["type"] != "web_search_20260209" || tool["allowed_callers"] != nil {
		t.Fatalf("dynamic filtering tool %v", tool)
	}
	// Not requested / not supported: no tools.
	api2 := &seqAPI{steps: []func(http.ResponseWriter){searchStream()}}
	p2 := newTestProvider(t, api2)
	p2.caps["claude-x"] = provider.Capabilities{}
	req := searchReq("claude-x")
	providertest.Collect(mustStream(t, p2, req))
	if api2.body(t, 0)["tools"] != nil {
		t.Fatal("tools sent to a model without web search")
	}
}

func TestReplayRawFramesExactly(t *testing.T) {
	// Turn 1 produces raw frames (with an omitted thinking block).
	think := `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`
	sig := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQBCgIYAh=="}}`
	first := stream(ev{"message_start", msgStart}, ev{"content_block_start", think}, ev{"content_block_delta", sig},
		ev{"content_block_stop", stop0},
		ev{"content_block_start", strings.Replace(searchResult, `"index":1`, `"index":1`, 1)}, ev{"content_block_stop", stop1},
		ev{"content_block_start", textStart2}, ev{"content_block_delta", cite2}, ev{"content_block_delta", text2},
		ev{"content_block_stop", stop2}, ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop})
	api := &seqAPI{steps: []func(http.ResponseWriter){first, stream(ev{"message_start", msgStart}, ev{"content_block_start", textStart2},
		ev{"content_block_delta", text2}, ev{"content_block_stop", stop2}, ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop})}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, provider.Request{Model: "claude-haiku-5-5", Messages: []provider.Message{{Role: "user", Content: "q1"}}}))
	var raw []byte
	for _, e := range r.Events {
		if e.Type == provider.EventDone {
			raw = e.Raw
		}
	}
	if raw == nil {
		t.Fatalf("no raw: %+v", r)
	}
	// Turn 2 re-sends it verbatim.
	req := provider.Request{Model: "claude-haiku-5-5", Messages: []provider.Message{
		{Role: "user", Content: "q1"}, {Role: "assistant", Content: "projection text", Raw: raw}, {Role: "user", Content: "q2"}}}
	r = providertest.Collect(mustStream(t, p, req))
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	api.mu.Lock()
	body := string(api.bodies[1])
	api.mu.Unlock()
	var env rawEnvelope
	_ = json.Unmarshal(raw, &env)
	for _, b := range env.Frames[0].Blocks {
		if !strings.Contains(body, string(b)) {
			t.Fatalf("block not re-sent verbatim: %s\nbody %s", b, body)
		}
	}
	if strings.Contains(body, "projection text") || !strings.Contains(body, `"future_field":{"x":1.50}`) || !strings.Contains(body, `"signature":"EqQBCgIYAh=="`) {
		t.Fatalf("body %s", body)
	}
	// Re-sent thinking blocks: adaptive thinking with block binding (display
	// omitted: the user did not ask to see thinking).
	m := api.body(t, 1)
	th, _ := m["thinking"].(map[string]any)
	if th == nil || th["display"] != "omitted" || th["block_binding"].(map[string]any)["prefix_mismatch_behavior"] != "drop_block" {
		t.Fatalf("thinking %v", m["thinking"])
	}

	// Another API key's frames, or a corrupt envelope: the text projection.
	for _, bad := range [][]byte{
		[]byte(strings.Replace(string(raw), provider.Account(testKey), "0000000000000000", 1)),
		[]byte(`{"v":2}`),
	} {
		api.mu.Lock()
		api.bodies = nil
		api.mu.Unlock()
		req.Messages[1].Raw = bad
		providertest.Collect(mustStream(t, p, req))
		api.mu.Lock()
		body = string(api.bodies[0])
		api.mu.Unlock()
		if !strings.Contains(body, "projection text") || strings.Contains(body, "future_field") {
			t.Fatalf("foreign raw re-sent: %s", body)
		}
		if api.body(t, 0)["thinking"] != nil {
			t.Fatal("thinking sent without re-sent thinking blocks or display")
		}
	}
}

// pauseFrame is a frame that ends with pause_turn in container cid.
func pauseFrame(text, cid string, searches int) func(w http.ResponseWriter) {
	b, _ := json.Marshal(text)
	return stream(ev{"message_start", msgStart},
		ev{"content_block_start", toolStart}, ev{"content_block_delta", toolInput1}, ev{"content_block_delta", toolInput2},
		ev{"content_block_stop", stop0}, ev{"content_block_start", searchResult}, ev{"content_block_stop", stop1},
		ev{"content_block_start", textStart2}, ev{"content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":` + string(b) + `}}`},
		ev{"content_block_stop", stop2},
		ev{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"pause_turn","stop_sequence":null,"container":{"id":"` + cid + `","expires_at":"2099-01-01T00:00:00Z"}},"usage":{"output_tokens":10,"server_tool_use":{"web_search_requests":` + string(rune('0'+searches)) + `}}}`},
		ev{"message_stop", msgStop})
}

func TestPauseTurnContinuation(t *testing.T) {
	final := stream(ev{"message_start", msgStart}, ev{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		ev{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"C"}}`},
		ev{"content_block_stop", stop0}, ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop})
	api := &seqAPI{steps: []func(http.ResponseWriter){pauseFrame("A", "container_1", 2), pauseFrame("B", "container_2", 1), final}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	if r.Err != nil || r.Text != "ABC" || api.count() != 3 {
		t.Fatalf("%+v (%d requests)", r, api.count())
	}
	// Continuations: no user message added, the assistant turn holds all
	// blocks so far, the returned container, the searches left.
	for n, want := range []struct {
		blocks    int
		container string
		maxUses   float64
	}{{4 - 1, "container_1", 3}, {6, "container_2", 2}} {
		m := api.body(t, n+1)
		msgs := m["messages"].([]any)
		last := msgs[len(msgs)-1].(map[string]any)
		if len(msgs) != 2 || last["role"] != "assistant" || len(last["content"].([]any)) != want.blocks || m["container"] != want.container ||
			m["tools"].([]any)[0].(map[string]any)["max_uses"] != want.maxUses {
			t.Fatalf("continuation %d: %d msgs, last %v, container %v, tools %v", n+1, len(msgs), last["role"], m["container"], m["tools"])
		}
	}
	// App indexes stay unique across frames; usage adds up.
	seen := map[string]int{}
	var lastUsage provider.Usage
	var done provider.Event
	for _, e := range r.Events {
		switch e.Type {
		case provider.EventDelta:
			seen["delta:"+e.Text] = e.Index
		case provider.EventUsage:
			lastUsage = e.Usage
		case provider.EventDone:
			done = e
		}
	}
	if seen["delta:A"] == seen["delta:B"] || seen["delta:B"] == seen["delta:C"] || seen["delta:A"] == seen["delta:C"] {
		t.Fatalf("indexes %v", seen)
	}
	if lastUsage.InputTokens != 300 || lastUsage.OutputTokens != 70 {
		t.Fatalf("usage %+v", lastUsage)
	}
	var env rawEnvelope
	if json.Unmarshal(done.Raw, &env) != nil || len(env.Frames) != 3 || env.Frames[0].Container.ID != "container_1" || env.Frames[2].StopReason != "end_turn" {
		t.Fatalf("raw %s", done.Raw)
	}
}

func TestPauseTurnLimit(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){pauseFrame("x", "container_1", 1)}}
	ts := httptest.NewServer(api)
	t.Cleanup(ts.Close)
	zero := 0
	p := New(Options{APIKey: testKey, BaseURL: ts.URL, MaxRetries: &zero, PauseTurnMax: 2})
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	var done *provider.Event
	notice := false
	for _, e := range r.Events {
		if e.Type == provider.EventDone {
			done = &e
		}
		if e.Type == provider.EventNotice && e.Notice.Kind == provider.NoticePauseLimit {
			notice = true
		}
	}
	if api.count() != 3 || done == nil || done.StopReason != provider.StopPauseLimit || done.Raw != nil || !notice {
		t.Fatalf("requests %d, done %+v, notice %v", api.count(), done, notice)
	}
}

func TestSearchErrorBlock(t *testing.T) {
	errResult := `{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_01","content":{"type":"web_search_tool_result_error","error_code":"max_uses_exceeded"}}}`
	api := &seqAPI{steps: []func(http.ResponseWriter){stream(ev{"message_start", msgStart}, ev{"content_block_start", toolStart},
		ev{"content_block_delta", toolInput1}, ev{"content_block_delta", toolInput2}, ev{"content_block_stop", stop0},
		ev{"content_block_start", errResult}, ev{"content_block_stop", stop1}, ev{"content_block_start", textStart2},
		ev{"content_block_delta", text2}, ev{"content_block_stop", stop2}, ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop})}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-haiku-5-5")))
	var last *provider.Part
	for _, e := range r.Events {
		if e.Type == provider.EventPartEnd && e.Part.Type == "tool_call" {
			last = e.Part
		}
		if e.Type == provider.EventPartEnd && e.Part.Type == "sources" {
			t.Fatal("sources from an error result")
		}
	}
	if last == nil || last.Status != "error" || extra(t, last)["error"] != "max_uses_exceeded" || r.Err != nil {
		t.Fatalf("tool part %+v err %v", last, r.Err)
	}
}

func TestUnsupportedToolFallback(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){
		apiError(400, "tools.0: 'web_search_20260209' is not supported on this model"), searchStream()}}
	p := newTestProvider(t, api)
	req := searchReq("claude-sonnet-5-5")
	req.Tools.WebFetch = true
	r := providertest.Collect(mustStream(t, p, req))
	if r.Err != nil || api.count() != 2 {
		t.Fatalf("%v (%d requests)", r.Err, api.count())
	}
	tools := api.body(t, 1)["tools"].([]any)
	if tools[0].(map[string]any)["type"] != "web_search_20250305" || tools[0].(map[string]any)["allowed_callers"] != nil {
		t.Fatalf("fallback tools %v", tools)
	}
	if tools[1].(map[string]any)["type"] != "web_fetch_20260209" || tools[1].(map[string]any)["allowed_callers"].([]any)[0] != "direct" {
		t.Fatalf("fetch after search fallback %v", tools)
	}
	found := false
	for _, e := range r.Events {
		if e.Type == provider.EventNotice && e.Notice.Kind == provider.NoticeToolsEffective && e.Notice.Detail["web_search"] == "basic" {
			found = true
		}
	}
	if !found {
		t.Fatal("no tools_effective notice")
	}
	if p.Caps("claude-sonnet-5-5").WebSearchDynamic {
		t.Fatal("fallback not remembered in caps")
	}
	// Remembered: the next request starts with the basic tool.
	providertest.Collect(mustStream(t, p, req))
	if api.body(t, 2)["tools"].([]any)[0].(map[string]any)["type"] != "web_search_20250305" {
		t.Fatal("fallback not remembered")
	}

	// web fetch rejected: only fetch goes.
	api2 := &seqAPI{steps: []func(http.ResponseWriter){apiError(400, "tools.1.web_fetch: not available for this model"), searchStream()}}
	p2 := newTestProvider(t, api2)
	r = providertest.Collect(mustStream(t, p2, req))
	if r.Err != nil || api2.count() != 2 || len(api2.body(t, 1)["tools"].([]any)) != 1 || p2.Caps("claude-sonnet-5-5").WebFetch {
		t.Fatalf("fetch fallback: %v %d", r.Err, api2.count())
	}

	// Any other 400 is not retried; neither is an error after output.
	api3 := &seqAPI{steps: []func(http.ResponseWriter){apiError(400, "max_tokens: too large"), searchStream()}}
	p3 := newTestProvider(t, api3)
	if r = providertest.Collect(mustStream(t, p3, req)); r.Err == nil || api3.count() != 1 {
		t.Fatalf("unrelated 400 retried: %v %d", r.Err, api3.count())
	}
	midErr := stream(ev{"message_start", msgStart}, ev{"error", `{"type":"error","error":{"type":"invalid_request_error","message":"web_search_20260209 failed"}}`})
	api4 := &seqAPI{steps: []func(http.ResponseWriter){midErr, searchStream()}}
	p4 := newTestProvider(t, api4)
	if r = providertest.Collect(mustStream(t, p4, req)); r.Err == nil || api4.count() != 1 {
		t.Fatalf("error after events retried: %v %d", r.Err, api4.count())
	}
}

func TestRawRejectedFallsBackToText(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){apiError(400, "messages.1.content.0.web_search_tool_result: unexpected field"), searchStream()}}
	p := newTestProvider(t, api)
	raw, _ := json.Marshal(rawEnvelope{V: 1, Provider: "anthropic", Account: provider.Account(testKey), Frames: []rawFrame{
		{Blocks: []json.RawMessage{json.RawMessage(`{"type":"text","text":"old"}`)}, StopReason: "end_turn"}}})
	req := provider.Request{Model: "claude-haiku-5-5", Messages: []provider.Message{
		{Role: "user", Content: "q1"}, {Role: "assistant", Content: "old projection", Raw: raw}, {Role: "user", Content: "q2"}}}
	r := providertest.Collect(mustStream(t, p, req))
	api.mu.Lock()
	defer api.mu.Unlock()
	if r.Err != nil || len(api.bodies) != 2 || !strings.Contains(string(api.bodies[1]), "old projection") {
		t.Fatalf("%v %d", r.Err, len(api.bodies))
	}
}

func TestRawDroppedOverTurnBudget(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){searchStream()}}
	p := newTestProvider(t, api)
	req := searchReq("claude-haiku-5-5")
	req.TurnBudget = 600
	r := providertest.Collect(mustStream(t, p, req))
	for _, e := range r.Events {
		if e.Type == provider.EventDone && e.Raw != nil {
			t.Fatal("raw kept over the turn budget")
		}
	}
	if r.Text != "Halzen 수상. Done." {
		t.Fatalf("text %q", r.Text)
	}
}

func TestWebFetchResult(t *testing.T) {
	fetchStart := `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_f","name":"web_fetch","input":{},"caller":{"type":"direct"}}}`
	fetchIn := `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"url\":\"https://example.com/a\"}"}}`
	fetchRes := `{"type":"content_block_start","index":1,"content_block":{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_f","content":{"type":"web_fetch_result","url":"https://example.com/a","retrieved_at":"2026-10-21T00:00:00Z","content":{"type":"document","source":{"type":"text","media_type":"text/plain","data":"hello"},"title":"Example A"}}}}`
	api := &seqAPI{steps: []func(http.ResponseWriter){stream(ev{"message_start", msgStart}, ev{"content_block_start", fetchStart},
		ev{"content_block_delta", fetchIn}, ev{"content_block_stop", stop0}, ev{"content_block_start", fetchRes}, ev{"content_block_stop", stop1},
		ev{"content_block_start", textStart2}, ev{"content_block_delta", text2}, ev{"content_block_stop", stop2},
		ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop})}}
	p := newTestProvider(t, api)
	req := searchReq("claude-haiku-5-5")
	req.Tools.WebFetch = true
	r := providertest.Collect(mustStream(t, p, req))
	tools := api.body(t, 0)["tools"].([]any)
	if len(tools) != 2 || tools[1].(map[string]any)["type"] != "web_fetch_20260209" || tools[1].(map[string]any)["max_uses"] != float64(DefaultWebFetchMaxUses) {
		t.Fatalf("tools %v", tools)
	}
	var call, src map[string]any
	for _, e := range r.Events {
		if e.Type == provider.EventPartEnd && e.Part.Type == "tool_call" {
			call = extra(t, e.Part)
			call["status"] = e.Part.Status
		}
		if e.Type == provider.EventPartEnd && e.Part.Type == "sources" {
			src = extra(t, e.Part)
		}
	}
	if call["tool"] != "web_fetch" || call["status"] != "done" || call["input"].(map[string]any)["url"] != "https://example.com/a" {
		t.Fatalf("call %v", call)
	}
	if w := src["web"].([]any)[0].(map[string]any); w["url"] != "https://example.com/a" || w["title"] != "Example A" {
		t.Fatalf("sources %v", src)
	}
	// Web fetch is a sub-option: without web search it is not sent.
	req.Tools.WebSearch = false
	providertest.Collect(mustStream(t, p, req))
	if api.body(t, 1)["tools"] != nil {
		t.Fatal("web fetch without web search")
	}
}
