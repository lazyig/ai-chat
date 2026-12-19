package google

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// script answers with one step per request (the last repeats): SSE chunks,
// or a 400 with the message after "400 ".
type script struct {
	bodies []map[string]any
	steps  [][]string
}

func (s *script) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	s.bodies = append(s.bodies, m)
	step := s.steps[min(len(s.bodies), len(s.steps))-1]
	if msg, ok := strings.CutPrefix(step[0], "400 "); ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"code":400,"message":"`+msg+`","status":"INVALID_ARGUMENT"}}`)
		return
	}
	sseHeaders(w)
	for _, c := range step {
		chunk(w, c)
	}
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

const callChunk = `{"candidates":[{"content":{"parts":[{"functionCall":{"id":"f1","name":"add","args":{"a":1}},"thoughtSignature":"c2ln"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":7,"totalTokenCount":19}}`

func fnReq(model string, ct provider.ClientTools) provider.Request {
	r := req()
	r.Model, r.ClientTools, r.ShowThinking = model, ct, false
	return r
}

func TestFunctionLoop(t *testing.T) {
	s := &script{steps: [][]string{{textChunk("hmm", true), textChunk("Let me ", false), textChunk("see. ", false), callChunk}, {textChunk("It is 3.", false), finalChunk}}}
	p := newAIStudio(t, s)
	ct := &providertest.Tools{}
	text, evs := collect(t, mustStream(t, p, fnReq("gemini-3.8-flash", ct)))
	if text != "Let me see. It is 3." || len(ct.Calls) != 1 || ct.Calls[0] != `add{"a":1}` {
		t.Fatalf("%q %v", text, ct.Calls)
	}
	if d := js(s.bodies[0]["tools"]); !strings.Contains(d, `"parametersJsonSchema":{"properties"`) || s.bodies[0]["toolConfig"] != nil {
		t.Fatalf("%s", d)
	}
	cs := s.bodies[1]["contents"].([]any)
	got := js(cs[len(cs)-2:])
	want := `[{"parts":[{"text":"hmm","thought":true},{"text":"Let me see. "},{"functionCall":{"args":{"a":1},"id":"f1","name":"add"},"thoughtSignature":"c2ln"}],"role":"model"},` +
		`{"parts":[{"functionResponse":{"id":"f1","name":"add","response":{"output":"sum=3"}}}],"role":"user"}]`
	if got != want {
		t.Fatalf("sent back\n%s\nwant\n%s", got, want)
	}
	var u provider.Usage
	var textIdx []int
	for _, e := range evs {
		switch e.Type {
		case provider.EventUsage:
			if u = e.Usage; u.Final && u.OutputTokens == 7 {
				t.Fatal("the usage of a function round is marked final")
			}
		case provider.EventDelta:
			textIdx = append(textIdx, e.Index)
		}
	}
	if u.InputTokens != 24 || u.OutputTokens != 19 || !u.Final || js(textIdx) != "[0,0,2]" {
		t.Fatalf("%+v %v", u, textIdx)
	}
}

func TestFunctionsWithBuiltins(t *testing.T) {
	answer := []string{textChunk("ok", false), finalChunk}
	run := func(p *Provider, model string) (string, []provider.Event) {
		r := fnReq(model, &providertest.Tools{})
		r.Tools = provider.Tools{WebSearch: true, CodeExecution: true}
		return collect(t, mustStream(t, p, r))
	}
	off := func(evs []provider.Event) bool {
		return evs[0].Type == provider.EventNotice && evs[0].Notice.Detail["web_search"] == false && evs[0].Notice.Detail["code_execution"] == false
	}
	// Gemini 3 on the Gemini API: together.
	s := &script{steps: [][]string{answer}}
	_, evs := run(newAIStudio(t, s), "gemini-3.8-flash")
	if d := js(s.bodies[0]); !strings.Contains(d, "googleSearch") || !strings.Contains(d, "functionDeclarations") || !strings.Contains(d, `"includeServerSideToolInvocations":true`) || off(evs) {
		t.Fatalf("%s", d)
	}
	// Older models and Agent Platform: the connectors only.
	s = &script{steps: [][]string{answer}}
	if _, evs = run(newAIStudio(t, s), "gemini-2.5-flash"); strings.Contains(js(s.bodies[0]), "googleSearch") || !off(evs) {
		t.Fatalf("%s", js(s.bodies[0]))
	}
	s = &script{steps: [][]string{answer}}
	if _, evs = run(newAgentPlatform(t, s), "gemini-3.8-flash"); strings.Contains(js(s.bodies[0]), "googleSearch") || !off(evs) {
		t.Fatalf("%s", js(s.bodies[0]))
	}
	// Refused: less and less; remembered.
	s = &script{steps: [][]string{{"400 Built-in tools ({google_search}) and Function Calling cannot be combined in the same request."}, answer}}
	p := newAIStudio(t, s)
	if text, evs := run(p, "gemini-3.8-flash"); text != "ok" || !off(evs) || strings.Contains(js(s.bodies[1]), "googleSearch") || !strings.Contains(js(s.bodies[1]), "functionDeclarations") {
		t.Fatalf("%q %s", text, js(s.bodies[1]))
	}
	if run(p, "gemini-3.8-flash"); len(s.bodies) != 3 || !p.Caps("gemini-3.8-flash").CodeExecution {
		t.Fatalf("%d requests", len(s.bodies))
	}
	s = &script{steps: [][]string{{"400 Function calling is not supported for this model"}, answer}}
	if text, evs := collect(t, mustStream(t, newAIStudio(t, s), fnReq("gemini-3.8-flash", &providertest.Tools{}))); text != "ok" || evs[0].Notice.Detail["connectors"] != false || s.bodies[1]["tools"] != nil {
		t.Fatalf("%q %v", text, s.bodies[1])
	}
}

func TestFunctionRoundsAreBounded(t *testing.T) {
	s := &script{steps: [][]string{{callChunk}}}
	_, evs := collect(t, mustStream(t, newAIStudio(t, s), fnReq("gemini-3.8-flash", &providertest.Tools{})))
	if last := evs[len(evs)-1]; last.StopReason != provider.StopPauseLimit || len(s.bodies) != provider.MaxToolRounds+1 {
		t.Fatalf("%+v after %d requests", last, len(s.bodies))
	}
	if d := js(s.bodies[provider.MaxToolRounds]["toolConfig"]); d != `{"functionCallingConfig":{"mode":"NONE"}}` {
		t.Fatalf("%s", d)
	}
}

// Citations of a response after a function call count from that response.
func TestGroundingAfterFunctionCall(t *testing.T) {
	meta := `{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"finishReason":"STOP","index":0,"groundingMetadata":{"groundingChunks":[{"web":{"uri":"https://a.example/","title":"A"}}],"groundingSupports":[{"segment":{"startIndex":0,"endIndex":8},"groundingChunkIndices":[0]}]}}]}`
	s := &script{steps: [][]string{{textChunk("Let me see. ", false), callChunk}, {textChunk("It is 3.", false), meta}}}
	r := fnReq("gemini-3.8-flash", &providertest.Tools{})
	r.Tools.WebSearch = true
	_, evs := collect(t, mustStream(t, newAIStudio(t, s), r))
	for _, e := range evs {
		if e.Type == provider.EventPartEnd && e.Part.Type == "text" {
			if e.Index != 2 || string(e.Part.Extra) != `{"cites":[{"end":8,"web":[0]}]}` {
				t.Fatalf("part %d %s", e.Index, e.Part.Extra)
			}
			return
		}
	}
	t.Fatal("no citations")
}
