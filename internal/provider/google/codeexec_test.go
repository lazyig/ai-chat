package google

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// The live shape (gemini-3.5-flash-lite, AI Studio, 2026-10-21): the
// executableCode part (with an id and a thought signature) in one chunk, its
// codeExecutionResult and the generated image (inlineData with a display
// name) in the next, then the answer text.
const (
	tinyPNG     = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	ceCodeChunk = `{"candidates":[{"content":{"parts":[{"executableCode":{"language":"PYTHON","code":"import matplotlib.pyplot as plt\nplt.plot([0,1])\nplt.savefig('chart.png')\nprint(2**20)\n","id":"call_1"},"thoughtSignature":"EmAKXg=="}],"role":"model"},"index":0}]}`
	ceResChunk  = `{"candidates":[{"content":{"parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1048576\n","id":"call_1"}},{"inlineData":{"mimeType":"image/png","data":"` + tinyPNG + `","displayName":"chart.png"}}],"role":"model"}}]}`
	ceTextChunk = `{"candidates":[{"content":{"parts":[{"text":"done"}],"role":"model"},"index":0}]}`
	ceEndChunk  = `{"candidates":[{"content":{"parts":[{"text":"","thoughtSignature":"EmAKXg=="}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":35,"candidatesTokenCount":104}}`
	ceFailChunk = `{"candidates":[{"content":{"parts":[{"codeExecutionResult":{"outcome":"OUTCOME_FAILED","output":"Traceback: ZeroDivisionError"}}],"role":"model"}}]}`
)

func TestCodeExecutionStream(t *testing.T) {
	var body map[string]any
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		sseHeaders(w)
		for _, c := range []string{ceCodeChunk, ceResChunk, ceTextChunk, ceEndChunk} {
			chunk(w, c)
		}
	})
	for name, p := range map[string]*Provider{"aistudio": newAIStudio(t, h), "express": newAgentPlatformExpress(t, h)} {
		t.Run(name, func(t *testing.T) {
			rq := req()
			rq.Tools.CodeExecution, rq.Tools.WebSearch = true, true
			r := providertest.Collect(mustStream(t, p, rq))
			if r.Err != nil || r.Text != "done" {
				t.Fatalf("%+v", r)
			}
			// Both tools are declared together (accepted live on both backends).
			tools := body["tools"].([]any)
			if len(tools) != 2 || tools[0].(map[string]any)["googleSearch"] == nil || tools[1].(map[string]any)["codeExecution"] == nil {
				t.Fatalf("tools %v", tools)
			}
			var seq []string
			var file *provider.Event
			for k, e := range r.Events {
				switch e.Type {
				case provider.EventPartEnd:
					x := map[string]any{}
					_ = json.Unmarshal(e.Part.Extra, &x)
					seq = append(seq, e.Part.Type+":"+e.Part.Status+":"+string(rune('0'+e.Index)))
					if e.Part.Type == "code" && (x["language"] != "python" || !strings.Contains(x["code"].(string), "print(2**20)")) {
						t.Fatalf("code %v", x)
					}
					if e.Part.Type == "code_result" && (x["code_i"] != float64(0) || x["stdout"] != "1048576\n" || x["outcome"] != "ok") {
						t.Fatalf("result %v", x)
					}
				case provider.EventFile:
					file = &r.Events[k]
				}
			}
			if got := strings.Join(seq, ","); got != "code:done:0,code_result::1" {
				t.Fatalf("parts %s", got)
			}
			if file == nil || file.Index != 2 || file.File.Name != "chart.png" || file.File.MIME != "image/png" || len(file.File.Data) != 70 {
				t.Fatalf("file %+v", file)
			}
			// The text after the code starts a new part.
			for _, e := range r.Events {
				if e.Type == provider.EventDelta && e.Index != 3 {
					t.Fatalf("text index %d", e.Index)
				}
			}
		})
	}
}

func TestCodeExecutionFailedResultAndNotRequested(t *testing.T) {
	var body map[string]any
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = nil
		_ = json.Unmarshal(b, &body)
		sseHeaders(w)
		for _, c := range []string{ceCodeChunk, ceFailChunk, ceTextChunk, ceEndChunk} {
			chunk(w, c)
		}
	}))
	rq := req()
	rq.Tools.CodeExecution = true
	r := providertest.Collect(mustStream(t, p, rq))
	for _, e := range r.Events {
		if e.Type == provider.EventPartEnd && e.Part.Type == "code_result" {
			x := map[string]any{}
			_ = json.Unmarshal(e.Part.Extra, &x)
			if x["outcome"] != "failed" || x["stderr"] != "Traceback: ZeroDivisionError" || x["return_code"] != float64(1) {
				t.Fatalf("failed result %v", x)
			}
		}
	}
	providertest.Collect(mustStream(t, p, req()))
	if body["tools"] != nil {
		t.Fatalf("tools without code execution requested: %v", body["tools"])
	}
	if !p.Caps("gemini-3.5-flash-lite").CodeExecution || !newAgentPlatformExpress(t, http.NotFoundHandler()).Caps("gemini-3.5-flash-lite").CodeExecution {
		t.Fatal("code execution caps")
	}
}

func TestCodeExecutionUnsupportedFallback(t *testing.T) {
	var bodies []map[string]any
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		bodies = append(bodies, m)
		if len(bodies) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"Tool use with code_execution is not supported for this model.","status":"INVALID_ARGUMENT"}}`)
			return
		}
		streamOK(w)
	}))
	rq := req()
	rq.Tools.CodeExecution, rq.Tools.WebSearch = true, true
	r := providertest.Collect(mustStream(t, p, rq))
	if r.Err != nil || len(bodies) != 2 {
		t.Fatalf("%v, %d requests", r.Err, len(bodies))
	}
	tools, _ := bodies[1]["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["googleSearch"] == nil {
		t.Fatalf("retry tools %v", bodies[1]["tools"])
	}
	noticed := false
	for _, n := range r.Notices {
		noticed = noticed || n.Detail["code_execution"] == false
	}
	if !noticed || p.Caps(rq.Model).CodeExecution {
		t.Fatalf("not told or not remembered (%v)", noticed)
	}
	// An unrelated 400 is not retried.
	n := 0
	p2 := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"code":400,"message":"Invalid value at 'generation_config.max_output_tokens'","status":"INVALID_ARGUMENT"}}`)
	}))
	rq2 := req()
	rq2.Tools.CodeExecution = true
	if r := providertest.Collect(mustStream(t, p2, rq2)); r.Err == nil || n != 1 {
		t.Fatalf("unrelated 400: %v, %d requests", r.Err, n)
	}
}

func TestInlineFilesCapNoticeOnce(t *testing.T) {
	c := newCodeParts()
	next := -1
	idx := func(string) int { next++; return next }
	img := &genai.Part{InlineData: &genai.Blob{MIMEType: "image/png", Data: []byte{1}}}
	files, notices := 0, 0
	for k := 0; k < maxInlineFiles+5; k++ {
		for _, ev := range c.events(img, idx) {
			switch ev.Type {
			case provider.EventFile:
				files++
			case provider.EventNotice:
				notices++
			}
		}
	}
	if files != maxInlineFiles || notices != 1 {
		t.Fatalf("files %d notices %d", files, notices)
	}
	// Results release their call ids; no code text is kept.
	code := &genai.Part{ExecutableCode: &genai.ExecutableCode{Code: strings.Repeat("x", 1<<20), ID: "a"}}
	evs := c.events(code, idx)
	if x := evs[0].Part; x.Status != "done" || len(x.Extra) > maxCodeText+200 {
		t.Fatalf("code part %s %d", x.Status, len(x.Extra))
	}
	c.events(&genai.Part{CodeExecutionResult: &genai.CodeExecutionResult{Outcome: genai.OutcomeOK, ID: "a"}}, idx)
	if len(c.byID) != 0 {
		t.Fatal("call id kept after its result")
	}
}
