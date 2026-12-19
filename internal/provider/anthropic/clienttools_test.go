package anthropic

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

// toolUseStream: thinking, text, then two calls of "add".
func toolUseStream(w http.ResponseWriter) {
	d := func(i, delta string) ev {
		return ev{"content_block_delta", `{"type":"content_block_delta","index":` + i + `,"delta":` + delta + `}`}
	}
	start := func(i, block string) ev {
		return ev{"content_block_start", `{"type":"content_block_start","index":` + i + `,"content_block":` + block + `}`}
	}
	stop := func(i string) ev { return ev{"content_block_stop", `{"type":"content_block_stop","index":` + i + `}`} }
	stream(ev{"message_start", msgStart},
		start("0", `{"type":"thinking","thinking":"","signature":""}`), d("0", `{"type":"signature_delta","signature":"SIG"}`), stop("0"),
		start("1", `{"type":"text","text":""}`), d("1", `{"type":"text_delta","text":"Let me see. "}`), stop("1"),
		start("2", `{"type":"tool_use","id":"toolu_1","name":"add","input":{}}`), d("2", `{"type":"input_json_delta","partial_json":"{\"a\""}`),
		d("2", `{"type":"input_json_delta","partial_json":": 1}"}`), stop("2"),
		start("3", `{"type":"tool_use","id":"toolu_2","name":"add","input":{}}`), stop("3"),
		ev{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":20}}`}, ev{"message_stop", msgStop})(w)
}

var plainAnswer = stream(ev{"message_start", msgStart},
	ev{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
	ev{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"It is 3."}}`}, ev{"content_block_stop", stop0},
	ev{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`}, ev{"message_stop", msgStop})

func toolReq(ct provider.ClientTools) provider.Request {
	return provider.Request{Model: "claude-opus-5-5", ClientTools: ct, Messages: []provider.Message{{Role: "user", Content: "1+2?"}}}
}

func TestClientToolLoopAndReplay(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){toolUseStream, plainAnswer}}
	p := newTestProvider(t, api)
	ct := &providertest.Tools{}
	r := providertest.Collect(mustStream(t, p, toolReq(ct)))
	if r.Err != nil || r.Text != "Let me see. It is 3." || js(ct.Calls) != js([]string{`add{"a": 1}`, `add{}`}) {
		t.Fatalf("%v %q %v", r.Err, r.Text, ct.Calls)
	}
	if d := js(api.body(t, 0)["tools"]); d != `[{"description":"Adds numbers.","input_schema":{"properties":{"a":{"type":"integer"}},"required":["a"],"type":"object"},"name":"add"}]` {
		t.Fatalf("%s", d)
	}
	ms := api.body(t, 1)["messages"].([]any)
	asst, user := ms[1].(map[string]any), ms[2].(map[string]any)
	if len(ms) != 3 || asst["role"] != "assistant" || user["role"] != "user" {
		t.Fatalf("%s", js(ms))
	}
	blocks := asst["content"].([]any)
	if len(blocks) != 4 || blocks[0].(map[string]any)["signature"] != "SIG" || js(blocks[2].(map[string]any)["input"]) != `{"a":1}` || js(blocks[3].(map[string]any)["input"]) != `{}` {
		t.Fatalf("%s", js(blocks))
	}
	res := user["content"].([]any)
	if len(res) != 2 || res[0].(map[string]any)["tool_use_id"] != "toolu_1" || !strings.Contains(js(res[0]), "sum=3") || res[1].(map[string]any)["tool_use_id"] != "toolu_2" {
		t.Fatalf("%s", js(res))
	}
	var u provider.Usage
	for _, e := range r.Events {
		if e.Type == provider.EventUsage {
			if u.Final {
				t.Fatal("usage after the final one")
			}
			u = e.Usage
		}
	}
	if u.InputTokens != 200 || u.OutputTokens != 25 || !u.Final {
		t.Fatalf("%+v", u)
	}

	// The stored answer is re-sent with its calls and results...
	var env rawEnvelope
	if err := json.Unmarshal(r.Done.Raw, &env); err != nil || env.V != rawVersionClient || len(env.Frames) != 2 {
		t.Fatalf("%v %s", err, r.Done.Raw)
	}
	again := func(ct provider.ClientTools) []any {
		n := api.count()
		rq := toolReq(ct)
		rq.Messages = []provider.Message{{Role: "user", Content: "1+2?"}, {Role: "assistant", Content: "Let me see. It is 3.", Raw: r.Done.Raw}, {Role: "user", Content: "sure?"}}
		if r := providertest.Collect(mustStream(t, p, rq)); r.Err != nil {
			t.Fatal(r.Err)
		}
		return api.body(t, n)["messages"].([]any)
	}
	if ms := again(&providertest.Tools{}); len(ms) != 5 || !strings.Contains(js(ms[2]), "toolu_1") || !strings.Contains(js(ms[3]), "It is 3.") {
		t.Fatalf("%s", js(ms))
	}
	// ... but as text once the functions are no longer declared.
	if ms := again(nil); len(ms) != 3 || strings.Contains(js(ms), "toolu_1") {
		t.Fatalf("%s", js(ms))
	}
}

func TestClientToolRoundsAreBounded(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){toolUseStream}}
	r := providertest.Collect(mustStream(t, newTestProvider(t, api), toolReq(&providertest.Tools{})))
	if r.Done.StopReason != provider.StopPauseLimit || api.count() != provider.MaxToolRounds+1 || js(api.body(t, provider.MaxToolRounds)["tool_choice"]) != `{"type":"none"}` {
		t.Fatalf("%q after %d requests", r.Done.StopReason, api.count())
	}
	if api.body(t, provider.MaxToolRounds-1)["tool_choice"] != nil {
		t.Fatal("calls forbidden too early")
	}
}
