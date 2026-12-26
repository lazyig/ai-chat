package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

func writeEvents(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		fmt.Fprintf(w, "data: %s\n\n", e)
	}
}
func collect(t *testing.T, p *Provider, r provider.Request) []provider.Event {
	t.Helper()
	ch, err := p.Stream(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	var events []provider.Event
	for e := range ch {
		events = append(events, e)
	}
	if len(events) == 0 {
		t.Fatal("empty event stream")
	}
	return events
}
func newMock(t *testing.T, h http.HandlerFunc) *Provider {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	return New(Options{APIKey: "fake-secret", BaseURL: s.URL + "/v1", HTTPClient: s.Client(), MaxTokens: 500, WebSearchMaxUses: 5})
}
func TestResponsesStreaming(t *testing.T) {
	p := newMock(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer fake-secret" {
			t.Errorf("bad request")
		}
		var b object
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Error(err)
		}
		if b["store"] != false || b["stream"] != true || b["max_output_tokens"] != float64(500) {
			t.Errorf("request options: %#v", b)
		}
		if reason, ok := b["reasoning"].(map[string]any); !ok || reason["effort"] != "max" || reason["summary"] != "auto" {
			t.Errorf("reasoning: %#v", b)
		}
		writeEvents(w,
			`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"thinking"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","summary":[{"type":"summary_text","text":"thinking"}]}}`,
			`{"type":"response.output_item.done","output_index":2,"item":{"type":"code_interpreter_call","container_id":"cntr_abc","code":"print(1)","status":"completed"}}`,
			`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"hello"}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","content":[{"type":"output_text","text":"hello","annotations":[{"type":"url_citation","url":"https://example.com","title":"Example","end_index":5},{"type":"container_file_citation","container_id":"cntr_abc","file_id":"cfile_xyz","filename":"result.csv"},{"type":"container_file_citation","container_id":"cntr_other","file_id":"cfile_other","filename":"secret.csv"}]}]}}`,
			`{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":18,"output_tokens":9}}}`)
	})
	es := collect(t, p, provider.Request{Model: "gpt-6.3-astra", Messages: []provider.Message{{Role: "user", Content: "hi"}}, ShowThinking: true, Effort: provider.EffortMax, Tools: provider.Tools{WebSearch: true, CodeExecution: true}})
	var gotText, summary, sources, cites, file, usage bool
	for _, e := range es {
		switch e.Type {
		case provider.EventDelta:
			gotText = e.Text == "hello"
		case provider.EventPartDelta:
			summary = e.Text == "thinking"
		case provider.EventPartEnd:
			sources = sources || e.Part.Type == "sources" && strings.Contains(string(e.Part.Extra), "example.com")
			cites = cites || e.Part.Type == "text" && strings.Contains(string(e.Part.Extra), `"end":5`)
		case provider.EventFile:
			if e.File.ProviderFile != "cntr_abc:cfile_xyz" || e.File.Account != "" {
				t.Fatalf("untrusted file citation: %#v", e.File)
			}
			file = true
		case provider.EventUsage:
			usage = e.Usage.Final && e.Usage.InputTokens == 18 && e.Usage.OutputTokens == 9
		case provider.EventError:
			t.Fatal(e.Err)
		}
	}
	if !gotText || !summary || !sources || !cites || !file || !usage || es[len(es)-1].Type != provider.EventDone {
		t.Fatalf("missing streaming output: %v %v %v %v %v %v %#v", gotText, summary, sources, cites, file, usage, es)
	}
}

type mockTools struct{ called bool }

func (*mockTools) Defs() []provider.ToolDef {
	return []provider.ToolDef{{Name: "lookup", Schema: object{"type": "object"}}}
}
func (m *mockTools) Call(_ context.Context, u provider.ToolUse, show func(*provider.Part) bool) provider.ToolOutput {
	m.called = true
	show(&provider.Part{Type: "mcp_call", Status: "done"})
	return provider.ToolOutput{Text: "permission denied", IsError: true}
}

func TestResponsesToolRounds(t *testing.T) {
	var n atomic.Int32
	p := newMock(t, func(w http.ResponseWriter, r *http.Request) {
		round := n.Add(1)
		var b object
		_ = json.NewDecoder(r.Body).Decode(&b)
		if round == 1 {
			writeEvents(w, `{"type":"response.completed","response":{"output":[{"type":"reasoning","id":"rs_a","encrypted_content":"encrypted"},{"type":"function_call","name":"lookup","id":"fc_a","call_id":"call_a","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":2}}}`)
		} else {
			d, _ := json.Marshal(b)
			for _, want := range []string{"encrypted_content", "function_call_output", "permission denied"} {
				if !strings.Contains(string(d), want) {
					t.Errorf("missing %s", want)
				}
			}
			writeEvents(w, `{"type":"response.output_text.delta","delta":"done"}`, `{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":10,"output_tokens":20}}}`)
		}
	})
	tools := &mockTools{}
	es := collect(t, p, provider.Request{Model: "gpt-6.3-astra", Messages: []provider.Message{{Role: "user", Content: "hi"}}, ClientTools: tools})
	if !tools.called || n.Load() != 2 {
		t.Fatalf("tool was not called as expected: %d", n.Load())
	}
	if last := es[len(es)-1]; last.Type != provider.EventDone {
		t.Fatalf("terminal event: %#v", last)
	}
	u := es[len(es)-2].Usage
	if !u.Final || u.InputTokens != 11 || u.OutputTokens != 22 {
		t.Fatalf("usage = %#v", u)
	}
}

func TestResponsesErrorsAndIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		event  string
		want   provider.EventType
		stop   string
	}{
		{"unauthorized", 401, `{"error":{"message":"fake-secret"}}`, provider.EventError, ""},
		{"truncated", 200, `{"type":"response.output_text.delta","delta":"partial"}`, provider.EventError, ""},
		{"max tokens", 200, `{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`, provider.EventDone, provider.StopMaxTokens},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newMock(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status != 200 {
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.event)
					return
				}
				writeEvents(w, tc.event)
			})
			es := collect(t, p, provider.Request{Model: "gpt-6.3-astra", Messages: []provider.Message{{Role: "user", Content: "hi"}}})
			last := es[len(es)-1]
			if last.Type != tc.want || last.StopReason != tc.stop || last.Err != nil && strings.Contains(last.Err.Error(), "fake-secret") {
				t.Fatalf("unexpected terminal: %#v", last)
			}
		})
	}
}

func TestResponsesMediaRequest(t *testing.T) {
	files := providertest.NewFiles()
	a := files.Add("audio", "hello.mp3", "audio/mpeg", []byte("audio"))
	v := files.Add("video", "hello.mp4", "video/mp4", []byte("video"))
	i := files.Add("image", "hello.png", "image/png", []byte("image"))
	d := files.Add("pdf", "hello.pdf", "application/pdf", []byte("pdf"))
	f := files.Add("file", "hello.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", []byte("document"))
	f.Container, f.ContainerOnly = true, true
	for _, a := range []provider.Attachment{a, v, i, d, f} {
		files.SetRef(a.ID, provider.FileTargetOpenAI, provider.Account("fake-secret"), "file-"+a.ID, "", time.Now().Add(5*24*time.Hour))
	}
	p := newMock(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		var b object
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Error(err)
		}
		data, _ := json.Marshal(b)
		for _, want := range []string{`"type":"input_audio"`, `"type":"input_video_reference"`, `"type":"video_read"`, `"type":"input_image"`, `"type":"input_file"`, `"file_ids":["file-file"]`} {
			if !strings.Contains(string(data), want) {
				t.Errorf("missing %s in %s", want, data)
			}
		}
		writeEvents(w, `{"type":"response.output_text.delta","delta":"inspected"}`, `{"type":"response.completed","response":{"output":[]}}`)
	})
	es := collect(t, p, provider.Request{Model: "gpt-6.3-astra", Messages: []provider.Message{{Role: "user", Content: "inspect these", Attachments: []provider.Attachment{a, v, i, d, f}}}, Files: files, Tools: provider.Tools{CodeExecution: true}})
	if es[len(es)-1].Type != provider.EventDone {
		t.Fatalf("unexpected result %#v", es[len(es)-1])
	}

}

func TestResponsesCancellation(t *testing.T) {
	stopped := make(chan struct{})
	p := newMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"first"}`+"\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(stopped)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{Model: "gpt-6.3-astra", Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-ch:
		if event.Type != provider.EventDelta {
			t.Fatalf("unexpected event %#v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no stream delta")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream not cancelled")
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("stream did not close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream not closed")
	}
}

func TestSandboxLinkWithoutAnnotation(t *testing.T) {
	const answer = "![chart](sandbox:/mnt/data/folder/report%20one.png) [private](sandbox:/mnt/data/input.txt)"
	var listed atomic.Int32
	p := newMock(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			writeEvents(w,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"code_interpreter_call","container_id":"cntr_abc","code":"plot()","status":"completed"}}`,
				fmt.Sprintf(`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","content":[{"type":"output_text","text":%q,"annotations":[]}]}}`, answer),
				`{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":18,"output_tokens":9}}}`)
		case "/v1/containers/cntr_abc/files":
			listed.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"list","has_more":false,"data":[{"id":"cfile_valid","container_id":"cntr_abc","path":"/mnt/data/folder/report one.png","source":"assistant"},{"id":"cfile_input","container_id":"cntr_abc","path":"/mnt/data/input.txt","source":"user"},{"id":"cfile_other","container_id":"cntr_abc","path":"/mnt/data/other/report one.png","source":"assistant"},{"id":"cfile_foreign","container_id":"cntr_other","path":"/mnt/data/folder/report one.png","source":"assistant"}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	es := collect(t, p, provider.Request{Model: "gpt-6.3-astra", Messages: []provider.Message{{Role: "user", Content: "plot"}}, Tools: provider.Tools{CodeExecution: true}})
	var refs []string
	for _, e := range es {
		if e.Type == provider.EventFile {
			refs = append(refs, e.File.ProviderFile)
		}
		if e.Type == provider.EventError {
			t.Fatal(e.Err)
		}
	}
	if listed.Load() != 1 || len(refs) != 1 || refs[0] != "cntr_abc:cfile_valid" || es[len(es)-1].Type != provider.EventDone {
		t.Fatalf("listed=%d, refs=%v, events=%v", listed.Load(), refs, es)
	}
}
