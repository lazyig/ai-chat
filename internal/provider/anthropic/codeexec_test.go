package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// Real stream shapes of code_execution_20260521: server_tool_use blocks
// named bash_code_execution / text_editor_code_execution stream their input;
// the *_tool_result blocks arrive whole at block start; output files are
// bash_code_execution_output blocks with a Files API id; the container is
// reported in message_delta.
const (
	ceMsgStart   = `{"type":"message_start","message":{"id":"msg_c1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"container":null,"usage":{"input_tokens":200,"output_tokens":1}}}`
	ceEditStart  = `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_e1","name":"text_editor_code_execution","input":{}}}`
	ceEditInput  = `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\": \"create\", \"path\": \"/tmp/plot.py\", \"file_text\": \"import matplotlib\\nprint(2**20)\\n\"}"}}`
	ceStop0      = `{"type":"content_block_stop","index":0}`
	ceEditResult = `{"type":"content_block_start","index":1,"content_block":{"type":"text_editor_code_execution_tool_result","tool_use_id":"srvtoolu_e1","content":{"type":"text_editor_code_execution_create_result","is_file_update":false}}}`
	ceStop1      = `{"type":"content_block_stop","index":1}`
	ceBashStart  = `{"type":"content_block_start","index":2,"content_block":{"type":"server_tool_use","id":"srvtoolu_b1","name":"bash_code_execution","input":{}}}`
	ceBashInput  = `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"command\": \"python3 /tmp/plot.py\"}"}}`
	ceStop2      = `{"type":"content_block_stop","index":2}`
	ceBashResult = `{"type":"content_block_start","index":3,"content_block":{"type":"bash_code_execution_tool_result","tool_use_id":"srvtoolu_b1","content":{"type":"bash_code_execution_result","stdout":"1048576\n","stderr":"warn\n","return_code":0,"content":[{"type":"bash_code_execution_output","file_id":"file_011CPlotPng"}]}}}`
	ceStop3      = `{"type":"content_block_stop","index":3}`
	ceTextStart  = `{"type":"content_block_start","index":4,"content_block":{"type":"text","text":""}}`
	ceText       = `{"type":"content_block_delta","index":4,"delta":{"type":"text_delta","text":"2^20 = 1048576"}}`
	ceStop4      = `{"type":"content_block_stop","index":4}`
	ceMsgDelta   = `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null,"container":{"id":"container_011CExec","expires_at":"2099-01-01T00:00:00Z"}},"usage":{"output_tokens":80}}`
)

func codeStream() func(w http.ResponseWriter) {
	return stream(ev{"message_start", ceMsgStart},
		ev{"content_block_start", ceEditStart}, ev{"content_block_delta", ceEditInput}, ev{"content_block_stop", ceStop0},
		ev{"content_block_start", ceEditResult}, ev{"content_block_stop", ceStop1},
		ev{"content_block_start", ceBashStart}, ev{"content_block_delta", ceBashInput}, ev{"content_block_stop", ceStop2},
		ev{"content_block_start", ceBashResult}, ev{"content_block_stop", ceStop3},
		ev{"content_block_start", ceTextStart}, ev{"content_block_delta", ceText}, ev{"content_block_stop", ceStop4},
		ev{"message_delta", ceMsgDelta}, ev{"message_stop", msgStop})
}

func codeReq(model string) provider.Request {
	return provider.Request{Model: model, Tools: provider.Tools{CodeExecution: true},
		Messages: []provider.Message{{Role: "user", Content: "plot 2**20"}}}
}

func TestCodeExecutionPartsFilesAndRaw(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){codeStream()}}
	p := newTestProvider(t, api)
	req := codeReq("claude-sonnet-5-5")
	req.Tools.WebSearch = true
	r := providertest.Collect(mustStream(t, p, req))
	if r.Err != nil || r.Text != "2^20 = 1048576" {
		t.Fatalf("%+v", r)
	}
	// Code execution declared next to direct web search (one execution
	// environment), with the Go SDK's code execution beta.
	body := api.body(t, 0)
	tools := body["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools %v", tools)
	}
	ws, ce := tools[0].(map[string]any), tools[1].(map[string]any)
	if ws["type"] != "web_search_20260209" || ws["allowed_callers"].([]any)[0] != "direct" {
		t.Fatalf("web search not direct next to code execution: %v", ws)
	}
	if ce["type"] != "code_execution_20260521" || ce["name"] != "code_execution" {
		t.Fatalf("code tool %v", ce)
	}
	if b := api.headers[0].Get("anthropic-beta"); !strings.Contains(b, "code-execution-2025-08-25") {
		t.Fatalf("beta header %q", b)
	}
	if body["container"] != nil {
		t.Fatalf("container sent without one to reuse: %v", body["container"])
	}

	var seq []string
	var files []provider.Event
	var done provider.Event
	for _, e := range r.Events {
		switch e.Type {
		case provider.EventPartStart, provider.EventPartEnd:
			seq = append(seq, string(e.Type)+":"+e.Part.Type+":"+e.Part.Status+":"+string(rune('0'+e.Index)))
			x := extra(t, e.Part)
			switch {
			case e.Part.Type == "code" && e.Index == 0 && e.Type == provider.EventPartEnd:
				if x["tool"] != "text_editor" || x["command"] != "create" || x["path"] != "/tmp/plot.py" || x["language"] != "python" ||
					x["code"] != "import matplotlib\nprint(2**20)\n" {
					t.Fatalf("editor part %v", x)
				}
			case e.Part.Type == "code" && e.Index == 2 && e.Type == provider.EventPartEnd:
				if x["tool"] != "bash" || x["language"] != "bash" || x["code"] != "python3 /tmp/plot.py" {
					t.Fatalf("bash part %v", x)
				}
			case e.Part.Type == "code_result" && e.Index == 3:
				if x["code_i"] != float64(2) || x["stdout"] != "1048576\n" || x["stderr"] != "warn\n" || x["return_code"] != float64(0) || x["outcome"] != "ok" {
					t.Fatalf("bash result %v", x)
				}
			case e.Part.Type == "code_result" && e.Index == 1:
				if x["code_i"] != float64(0) || x["outcome"] != "ok" {
					t.Fatalf("editor result %v", x)
				}
			}
		case provider.EventFile:
			files = append(files, e)
		case provider.EventDone:
			done = e
		}
	}
	want := "part_start:code:running:0,part_end:code:running:0,part_end:code:done:0,part_end:code_result::1," +
		"part_start:code:running:2,part_end:code:running:2,part_end:code:done:2,part_end:code_result::3"
	if strings.Join(seq, ",") != want {
		t.Fatalf("parts\n got %s\nwant %s", strings.Join(seq, ","), want)
	}
	if len(files) != 1 || files[0].Index != 3 || files[0].File.ProviderFile != "file_011CPlotPng" {
		t.Fatalf("files %+v", files)
	}
	// The raw frames keep the container; it is reusable with this key.
	if c := p.ReusableContainer(done.Raw); c != "container_011CExec" {
		t.Fatalf("reusable container %q from %s", c, done.Raw)
	}
}

func TestCodeExecutionErrorAndTimeoutResults(t *testing.T) {
	c := newCodeCall(4, "bash_code_execution")
	part, files := codeResult(c, []byte(`{"type":"bash_code_execution_tool_result","tool_use_id":"x","content":{"type":"bash_code_execution_tool_result_error","error_code":"execution_time_exceeded"}}`))
	x := extra(t, part)
	if x["outcome"] != "timeout" || x["error_code"] != "execution_time_exceeded" || x["code_i"] != float64(4) || files != nil {
		t.Fatalf("timeout %v", x)
	}
	part, _ = codeResult(c, []byte(`{"content":{"type":"bash_code_execution_result","stdout":"","stderr":"Traceback","return_code":1,"content":[]}}`))
	if x := extra(t, part); x["outcome"] != "failed" || x["return_code"] != float64(1) || x["stderr"] != "Traceback" {
		t.Fatalf("failed %v", x)
	}
	big := strings.Repeat("x", maxCodeOutput+10)
	part, _ = codeResult(c, []byte(`{"content":{"type":"bash_code_execution_result","stdout":"`+big+`","stderr":"","return_code":0,"content":[{"file_id":"not a file id"}]}}`))
	if x := extra(t, part); x["truncated"] != true || len(x["stdout"].(string)) > maxCodeOutput+4 {
		t.Fatalf("not truncated")
	}
	v := newCodeCall(0, "text_editor_code_execution")
	part, _ = codeResult(v, []byte(`{"content":{"type":"text_editor_code_execution_view_result","content":"line1\nline2","file_type":"text","num_lines":2,"start_line":1,"total_lines":2}}`))
	if x := extra(t, part); x["stdout"] != "line1\nline2" || x["outcome"] != "ok" {
		t.Fatalf("view %v", x)
	}
}

func TestCodeExecutionContainerReuseAndExpiry(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){
		apiError(400, "container 'container_old' has expired"),
		codeStream(),
	}}
	p := newTestProvider(t, api)
	req := codeReq("claude-haiku-5-5")
	req.Container = "container_old"
	r := providertest.Collect(mustStream(t, p, req))
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if api.count() != 2 {
		t.Fatalf("%d requests", api.count())
	}
	if c := api.body(t, 0)["container"]; c != "container_old" {
		t.Fatalf("first request container %v", c)
	}
	if c := api.body(t, 1)["container"]; c != nil {
		t.Fatalf("retry still sends the container: %v", c)
	}
	// Not a capability change: code execution stays available.
	if !p.Caps("claude-haiku-5-5").CodeExecution {
		t.Fatal("container error disabled code execution")
	}
	// An unrelated 400 is not retried.
	api2 := &seqAPI{steps: []func(http.ResponseWriter){apiError(400, "max_tokens: too large"), codeStream()}}
	p2 := newTestProvider(t, api2)
	r = providertest.Collect(mustStream(t, p2, req))
	if r.Err == nil || api2.count() != 1 {
		t.Fatalf("unrelated 400 retried: %d requests, err %v", api2.count(), r.Err)
	}
	// Without code execution (and without dynamic filtering) no container.
	api3 := &seqAPI{steps: []func(http.ResponseWriter){codeStream()}}
	p3 := newTestProvider(t, api3)
	plain := userReq("claude-haiku-5-5")
	plain.Container = "container_old"
	providertest.Collect(mustStream(t, p3, plain))
	if api3.body(t, 0)["container"] != nil {
		t.Fatal("container sent without a tool that uses it")
	}
}

func TestCodeExecutionPauseTurnKeepsContainer(t *testing.T) {
	at0 := func(s string) string { return strings.Replace(s, `"index":2`, `"index":0`, 1) }
	pause := stream(ev{"message_start", ceMsgStart},
		ev{"content_block_start", at0(ceBashStart)}, ev{"content_block_delta", at0(ceBashInput)}, ev{"content_block_stop", at0(ceStop2)},
		ev{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"pause_turn","container":{"id":"container_p1","expires_at":"2099-01-01T00:00:00Z"}},"usage":{"output_tokens":10}}`},
		ev{"message_stop", msgStop})
	api := &seqAPI{steps: []func(http.ResponseWriter){pause, codeStream()}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, codeReq("claude-haiku-5-5")))
	if r.Err != nil || api.count() != 2 {
		t.Fatalf("%v, %d requests", r.Err, api.count())
	}
	b := api.body(t, 1)
	if b["container"] != "container_p1" {
		t.Fatalf("continuation container %v", b["container"])
	}
	msgs := b["messages"].([]any)
	if last := msgs[len(msgs)-1].(map[string]any); last["role"] != "assistant" {
		t.Fatalf("continuation does not end with the paused assistant turn: %v", last)
	}
	// Indexes stay unique across frames: the continuation's blocks 2/3 get
	// new app indexes.
	seen := map[int]string{}
	for _, e := range r.Events {
		if e.Type == provider.EventPartStart {
			if prev, dup := seen[e.Index]; dup {
				t.Fatalf("index %d reused (%s, %s)", e.Index, prev, e.Part.Type)
			}
			seen[e.Index] = e.Part.Type
		}
	}
}

func TestCodeExecutionUnsupportedFallback(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){
		apiError(400, "tools.0: code_execution_20260521 is not supported by this model"),
		stream(ev{"message_start", msgStart}, ev{"content_block_start", textStart2}, ev{"content_block_delta", text2},
			ev{"content_block_stop", stop2}, ev{"message_delta", msgDeltaSearch}, ev{"message_stop", msgStop}),
	}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, codeReq("claude-haiku-5-5")))
	if r.Err != nil || api.count() != 2 {
		t.Fatalf("%v, %d requests", r.Err, api.count())
	}
	if api.body(t, 1)["tools"] != nil {
		t.Fatalf("retry still declares code execution: %v", api.body(t, 1)["tools"])
	}
	noticed := false
	for _, e := range r.Events {
		if e.Type == provider.EventNotice && e.Notice.Detail["code_execution"] == false {
			noticed = true
		}
	}
	if !noticed || p.Caps("claude-haiku-5-5").CodeExecution {
		t.Fatalf("fallback not told/remembered (notice %v)", noticed)
	}
}

func TestDynamicFilteringCodeStaysHidden(t *testing.T) {
	// Web search with dynamic filtering (no code execution tool): the code
	// it runs under the hood is raw only, never a code part.
	dyn := strings.Replace(ceBashStart, `"input":{}`, `"input":{},"caller":{"type":"direct"}`, 1)
	api := &seqAPI{steps: []func(http.ResponseWriter){stream(ev{"message_start", ceMsgStart},
		ev{"content_block_start", dyn}, ev{"content_block_delta", ceBashInput}, ev{"content_block_stop", ceStop2},
		ev{"content_block_start", ceBashResult}, ev{"content_block_stop", ceStop3},
		ev{"content_block_start", ceTextStart}, ev{"content_block_delta", ceText}, ev{"content_block_stop", ceStop4},
		ev{"message_delta", ceMsgDelta}, ev{"message_stop", msgStop})}}
	p := newTestProvider(t, api)
	r := providertest.Collect(mustStream(t, p, searchReq("claude-sonnet-5-5")))
	for _, e := range r.Events {
		if e.Part != nil && strings.HasPrefix(e.Part.Type, "code") || e.Type == provider.EventFile {
			t.Fatalf("dynamic filtering code shown: %+v", e)
		}
	}
}

func TestTextAfterHiddenBlockIsSeparate(t *testing.T) {
	start := func(i int, block string) ev {
		return ev{"content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, i, block)}
	}
	delta := func(i int, d string) ev {
		return ev{"content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, i, d)}
	}
	stop := func(i int) ev {
		return ev{"content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i)}
	}
	const textBlock = `{"type":"text","text":""}`
	text := func(i int, s string) []ev {
		return []ev{start(i, textBlock), delta(i, `{"type":"text_delta","text":"`+s+`"}`), stop(i)}
	}
	hidden := map[string][]ev{
		"code":     {start(2, `{"type":"server_tool_use","id":"srvtoolu_h","name":"code_execution","input":{}}`), stop(2)},
		"thinking": {start(2, `{"type":"thinking","thinking":"","signature":""}`), delta(2, `{"type":"thinking_delta","thinking":"hm"}`), stop(2)},
	}
	for name, block := range hidden {
		evs := []ev{{"message_start", ceMsgStart}}
		evs = append(evs, text(0, "a")...)
		evs = append(evs, text(1, " b.")...) // split by a citation: one paragraph
		evs = append(evs, block...)
		evs = append(evs, text(3, "## c")...)
		evs = append(evs, ev{"message_delta", ceMsgDelta}, ev{"message_stop", msgStop})
		p := newTestProvider(t, &seqAPI{steps: []func(http.ResponseWriter){stream(evs...)}})
		r := providertest.Collect(mustStream(t, p, searchReq("claude-sonnet-5-5")))
		got := ""
		for _, e := range r.Events {
			if e.Type == provider.EventDelta {
				got += e.Text
			}
		}
		if r.Err != nil || got != "a b.\n\n## c" {
			t.Errorf("%s: %q, %v", name, got, r.Err)
		}
	}
}

func TestFetchFile(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/files/file_ok", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"file_ok","type":"file","filename":"plot.png","mime_type":"image/png","size_bytes":4,"created_at":"2026-10-21T00:00:00Z","downloadable":true}`)
	})
	mux.HandleFunc("GET /v1/files/file_ok/content", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "\x89PNG")
	})
	mux.HandleFunc("GET /v1/files/file_up", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"file_up","type":"file","filename":"in.pdf","mime_type":"application/pdf","size_bytes":4,"created_at":"2026-10-21T00:00:00Z","downloadable":false}`)
	})
	p := newTestProvider(t, mux)
	body, meta, err := p.FetchFile(context.Background(), "file_ok")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(body)
	body.Close()
	if string(b) != "\x89PNG" || meta.Size != 4 || meta.Name != "plot.png" || meta.MIME != "image/png" {
		t.Fatalf("%q %d %s %s", b, meta.Size, meta.Name, meta.MIME)
	}
	if _, _, err := p.FetchFile(context.Background(), "file_up"); err == nil {
		t.Fatal("non-downloadable file fetched")
	}
	if _, _, err := p.FetchFile(context.Background(), "file_missing"); err == nil {
		t.Fatal("missing file fetched")
	}
}

func TestReusableContainer(t *testing.T) {
	p := New(Options{APIKey: testKey})
	mk := func(acct string, exp time.Time) []byte {
		b, _ := json.Marshal(rawEnvelope{V: rawVersion, Provider: "anthropic", Account: acct, Model: "m",
			Frames: []rawFrame{{StopReason: "end_turn", Container: &rawContainer{ID: "container_x", ExpiresAt: exp}}}})
		return b
	}
	if c := p.ReusableContainer(mk(provider.Account(testKey), time.Now().Add(time.Hour))); c != "container_x" {
		t.Fatalf("live container: %q", c)
	}
	if c := p.ReusableContainer(mk(provider.Account(testKey), time.Now().Add(30*time.Second))); c != "" {
		t.Fatalf("expiring container reused: %q", c)
	}
	if c := p.ReusableContainer(mk("other", time.Now().Add(time.Hour))); c != "" {
		t.Fatalf("other key's container reused: %q", c)
	}
	if c := p.ReusableContainer([]byte(`{bad`)); c != "" {
		t.Fatal("garbage")
	}
}

// A generated file id inside re-sent frames that the API rejects: text
// projections instead (uploading again cannot change it), once.
func TestReplayedGeneratedFileRejectedFallsBackToText(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){codeStream()}}
	p := newTestProvider(t, api)
	raw := rawFromTurn(t, p, codeReq("claude-haiku-5-5"))
	api2 := &seqAPI{steps: []func(http.ResponseWriter){apiError(400, "File not found: file_011CPlotPng"), codeStream()}}
	p2 := newTestProvider(t, api2)
	req := codeReq("claude-haiku-5-5")
	req.Messages = []provider.Message{{Role: "user", Content: "q1"}, {Role: "assistant", Content: "proj", Raw: raw}, {Role: "user", Content: "q2"}}
	r := providertest.Collect(mustStream(t, p2, req))
	if r.Err != nil || api2.count() != 2 {
		t.Fatalf("%v, %d requests", r.Err, api2.count())
	}
	b0, _ := json.Marshal(api2.body(t, 0)["messages"])
	b1, _ := json.Marshal(api2.body(t, 1)["messages"])
	if !strings.Contains(string(b0), "file_011CPlotPng") || strings.Contains(string(b1), "file_011CPlotPng") {
		t.Fatalf("retry still re-sends the rejected file id: %s", b1)
	}
	// Not a capability change.
	if !p2.Caps("claude-haiku-5-5").CodeExecution {
		t.Fatal("caps changed")
	}
}

// Code input over the buffer keeps the salvaged prefix, marked truncated.
func TestCodeInputOverflowSalvaged(t *testing.T) {
	c := newCodeCall(0, "bash_code_execution")
	c.applyInput([]byte(`{"command": "echo \"hi\"\nprint('é`), true)
	if c.code != "echo \"hi\"\nprint('é" || !c.cut {
		t.Fatalf("salvaged %q cut %v", c.code, c.cut)
	}
	e := newCodeCall(1, "text_editor_code_execution")
	e.applyInput([]byte(`{"command": "create", "path": "/tmp/a.py", "file_text": "import os\nos.`), true)
	if e.code != "import os\nos." || e.path != "/tmp/a.py" || e.command != "create" || e.language != "python" || !e.cut {
		t.Fatalf("editor %+v", e)
	}
	if outputFileID.MatchString("x file_abc") || !outputFileID.MatchString("file_011CPlot-1_a") {
		t.Fatal("output file id pattern")
	}
}

// An anonymous "File not found" with user attachments present and file ids
// in the re-sent frames: text projections first (once), not only uploads.
func TestAnonymousFileErrorWithReplayFallsBackToText(t *testing.T) {
	api := &seqAPI{steps: []func(http.ResponseWriter){codeStream()}}
	p := newTestProvider(t, api)
	raw := rawFromTurn(t, p, codeReq("claude-haiku-5-5"))
	api2 := &seqAPI{steps: []func(http.ResponseWriter){apiError(400, "File not found"), codeStream()}}
	p2 := newTestProvider(t, api2)
	files := providertest.NewFiles()
	att := files.Add("att1", "a.png", "image/png", []byte("\x89PNG"))
	files.SetRef("att1", provider.FileTargetAnthropic, provider.Account(testKey), "file_cached", "", time.Now().Add(48*time.Hour))
	req := codeReq("claude-haiku-5-5")
	req.Files = files
	req.Messages = []provider.Message{{Role: "user", Content: "q1"}, {Role: "assistant", Content: "proj", Raw: raw},
		{Role: "user", Content: "q2", Attachments: []provider.Attachment{att}}}
	r := providertest.Collect(mustStream(t, p2, req))
	if r.Err != nil || api2.count() != 2 {
		t.Fatalf("%v, %d requests", r.Err, api2.count())
	}
	b1, _ := json.Marshal(api2.body(t, 1)["messages"])
	if strings.Contains(string(b1), "bash_code_execution_tool_result") {
		t.Fatalf("retry still re-sends the raw frames: %s", b1)
	}
}
