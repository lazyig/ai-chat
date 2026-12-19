package openaicompat

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// toolServer answers with one scripted body per request (the last repeats).
func toolServer(t *testing.T, bodies *[]map[string]any, steps ...string) *Provider {
	t.Helper()
	return newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Errorf("request body: %v", err)
		}
		*bodies = append(*bodies, m)
		s := steps[min(len(*bodies), len(steps))-1]
		if msg, ok := strings.CutPrefix(s, "400 "); ok {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":`+msg+`}}`)
			return
		}
		sseHeaders(w)
		write(w, s)
	}))
}

const (
	callChunks = `data: {"choices":[{"delta":{"role":"assistant","content":"Let me see. "}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"add","arguments":"{\"a\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"add","arguments":"{oops"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}

data: [DONE]

`
	answerChunks = `data: {"choices":[{"delta":{"content":"It is 3."},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":4}}

data: [DONE]

`
)

func toolReq(ct provider.ClientTools) provider.Request {
	r := basicReq()
	r.System, r.ClientTools = "sys", ct
	return r
}

func TestClientToolLoop(t *testing.T) {
	var bodies []map[string]any
	p := toolServer(t, &bodies, callChunks, answerChunks)
	ct := &providertest.Tools{}
	text, evs := collect(t, mustStream(t, p, toolReq(ct)))
	if text != "Let me see. It is 3." || len(ct.Calls) != 2 || ct.Calls[0] != `add{"a":1}` || len(bodies) != 2 {
		t.Fatalf("%q %v (%d requests)", text, ct.Calls, len(bodies))
	}
	fn := bodies[0]["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "add" || fn["parameters"].(map[string]any)["type"] != "object" {
		t.Fatalf("%v", fn)
	}
	b, _ := json.Marshal(bodies[1]["messages"].([]any)[2:])
	// The invalid arguments go back as {} (chat templates parse them).
	want := `[{"content":"Let me see. ","role":"assistant","tool_calls":[{"function":{"arguments":"{\"a\":1}","name":"add"},"id":"c1","type":"function"},` +
		`{"function":{"arguments":"{}","name":"add"},"id":"c2","type":"function"}]},` +
		`{"content":"sum=3","role":"tool","tool_call_id":"c1"},{"content":"invalid arguments","role":"tool","tool_call_id":"c2"}]`
	if string(b) != want {
		t.Fatalf("sent back\n%s\nwant\n%s", b, want)
	}
	// Parts: text 0, calls 1 and 2, text 3.
	idx := map[int]string{}
	for _, e := range evs {
		if e.Type == provider.EventDelta || e.Type == provider.EventPartEnd {
			idx[e.Index] += string(e.Type) + " "
		}
	}
	if len(idx) != 4 || idx[0] != "delta " || idx[3] != "delta " {
		t.Fatalf("%v", idx)
	}
	if u, _ := lastUsage(evs); u.InputTokens != 40 || u.OutputTokens != 9 || !u.Final {
		t.Fatalf("%+v", u)
	}
	for _, e := range evs {
		if e.Type == provider.EventUsage && e.Usage.InputTokens == 10 && e.Usage.Final {
			t.Fatal("the usage of a tool round is marked final")
		}
	}
}

// Dialects: complete calls under one index, no id, object arguments, and
// finish_reason "stop".
func TestToolCallDialects(t *testing.T) {
	var bodies []map[string]any
	p := toolServer(t, &bodies, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"add","arguments":"{\"a\":1}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"add","arguments":"{\"a\":2}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"add","arguments":{"a":3}}}]},"finish_reason":"stop"}]}

`, answerChunks)
	ct := &providertest.Tools{}
	if text, _ := collect(t, mustStream(t, p, toolReq(ct))); text != "It is 3." || strings.Join(ct.Calls, " ") != `add{"a":1} add{"a":2} add{"a":3}` {
		t.Fatalf("%q %v", text, ct.Calls)
	}
}

func TestToolRoundsAreBounded(t *testing.T) {
	var bodies []map[string]any
	p := toolServer(t, &bodies, callChunks)
	ct := &providertest.Tools{}
	_, evs := collect(t, mustStream(t, p, toolReq(ct)))
	if last := evs[len(evs)-1]; last.StopReason != provider.StopPauseLimit {
		t.Fatalf("%+v", last)
	}
	if len(bodies) != provider.MaxToolRounds+1 || bodies[len(bodies)-1]["tool_choice"] != "none" || bodies[len(bodies)-2]["tool_choice"] != nil {
		t.Fatalf("%d requests", len(bodies))
	}
}

func TestModelWithoutTools(t *testing.T) {
	var bodies []map[string]any
	p := toolServer(t, &bodies, `400 "registry.ollama.ai/library/gemma:2b does not support tools"`, answerChunks)
	text, evs := collect(t, mustStream(t, p, toolReq(&providertest.Tools{})))
	if text != "It is 3." || bodies[1]["tools"] != nil || evs[0].Type != provider.EventNotice || evs[0].Notice.Detail["connectors"] != false {
		t.Fatalf("%q %+v", text, evs[0])
	}
	if p.Caps("m1").ClientTools {
		t.Fatal("not remembered")
	}
	if collect(t, mustStream(t, p, toolReq(&providertest.Tools{}))); len(bodies) != 3 || bodies[2]["tools"] != nil {
		t.Fatalf("%d requests", len(bodies))
	}
	// Another error is reported, not retried.
	bodies = nil
	p = toolServer(t, &bodies, `400 "tools.0.function.parameters: invalid schema"`)
	if _, evs := collect(t, mustStream(t, p, toolReq(&providertest.Tools{}))); evs[0].Type != provider.EventError || len(bodies) != 1 {
		t.Fatalf("%+v", evs[0])
	}
}

// The calls come after the messages, also when the body is streamed
// because of attachments.
func TestClientToolsWithImages(t *testing.T) {
	var bodies []map[string]any
	p := toolServer(t, &bodies, callChunks, answerChunks)
	files := providertest.NewFiles()
	img := files.Add("i", "x.png", "image/png", []byte("PNG"))
	r := toolReq(&providertest.Tools{})
	r.Files = files
	r.Messages[0].Attachments = []provider.Attachment{img}
	if text, _ := collect(t, mustStream(t, p, r)); text != "Let me see. It is 3." {
		t.Fatalf("%q", text)
	}
	ms := bodies[1]["messages"].([]any)
	if len(ms) != 5 || len(ms[1].(map[string]any)["content"].([]any)) != 2 || ms[4].(map[string]any)["role"] != "tool" {
		t.Fatalf("%v", ms)
	}
}
