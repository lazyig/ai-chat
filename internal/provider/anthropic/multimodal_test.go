package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// fakeAPI serves /v1/files and /v1/messages and records what it got.
type fakeAPI struct {
	mu         sync.Mutex
	uploads    []upload
	bodies     []map[string]any
	headers    []http.Header
	deleted    []string
	fileErr    atomic.Int32 // messages answer fileErrMsg (400) this many times
	fileErrMsg string
	nextFile   atomic.Int32
	uploadGo   chan struct{} // if set, uploads wait for it
	messageFn  func(w http.ResponseWriter)
}

type upload struct {
	chunked  bool
	beta     string
	fields   map[string]string
	filename string
	ctype    string
	size     int
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/files":
		if f.uploadGo != nil {
			<-f.uploadGo
		}
		u := upload{chunked: r.ContentLength == -1, beta: r.Header.Get("anthropic-beta"), fields: map[string]string{}}
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			if p.FormName() == "file" {
				u.filename, u.ctype, u.size = p.FileName(), p.Header.Get("Content-Type"), len(b)
			} else {
				u.fields[p.FormName()] = string(b)
			}
		}
		f.mu.Lock()
		f.uploads = append(f.uploads, u)
		f.mu.Unlock()
		n := f.nextFile.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"file_`+string(rune('a'+n-1))+`","type":"file","filename":"x","mime_type":"image/png","size_bytes":1,"created_at":"2026-10-21T00:00:00Z","expires_at":"2099-01-01T00:00:00Z","downloadable":false}`)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/files/"):
		f.mu.Lock()
		f.deleted = append(f.deleted, strings.TrimPrefix(r.URL.Path, "/v1/files/"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "gone") {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"not_found_error","message":"File not found"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"x","type":"file_deleted"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.headers = append(f.headers, r.Header.Clone())
		f.mu.Unlock()
		if f.fileErr.Load() > 0 {
			f.fileErr.Add(-1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			msg := f.fileErrMsg
			if msg == "" {
				msg = "File not found: file_a"
			}
			b, _ := json.Marshal(msg)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":`+string(b)+`}}`)
			return
		}
		if f.messageFn != nil {
			f.messageFn(w)
			return
		}
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		sse(w, "content_block_start", evThinkStart)
		sse(w, "content_block_delta", evThinkDelta)
		sse(w, "content_block_delta", evSigDelta)
		sse(w, "content_block_stop", evBlockStop0)
		sse(w, "content_block_start", evTextStart)
		sse(w, "content_block_delta", textDelta("answer"))
		sse(w, "content_block_stop", evBlockStop1)
		sse(w, "message_delta", evMessageDelta)
		sse(w, "message_stop", evMessageStop)
	default:
		w.WriteHeader(404)
	}
}

func attachReq(files *providertest.Files, show bool, effort string) provider.Request {
	img := files.Add("img", "cat.png", "image/png", providertest.LabelPNG("CAT", 2))
	doc := files.Add("doc", "doc.pdf", "application/pdf", providertest.TextPDF("PELICAN"))
	return provider.Request{Model: "claude-haiku-5-5", Files: files, ShowThinking: show, Effort: effort,
		Messages: []provider.Message{{Role: "user", Content: "what?", Attachments: []provider.Attachment{img, doc}}}}
}

func TestFilesUploadAndFileBlocks(t *testing.T) {
	api := &fakeAPI{}
	p := newTestProvider(t, api)
	files := providertest.NewFiles()
	ch, err := p.Stream(context.Background(), attachReq(files, false, ""))
	if err != nil {
		t.Fatal(err)
	}
	text, evs := collect(t, ch)
	if text != "answer" {
		t.Fatalf("text %q (%v)", text, evs)
	}
	// Thinking not shown: no part events, the text keeps index 0 (omitted
	// thinking gets no index).
	for _, ev := range evs {
		if ev.Type == provider.EventPartStart || ev.Type == provider.EventPartDelta {
			t.Fatalf("thinking event without ShowThinking: %+v", ev)
		}
		if ev.Type == provider.EventDelta && ev.Index != 0 {
			t.Fatalf("text index %d", ev.Index)
		}
	}
	if len(api.uploads) != 2 {
		t.Fatalf("uploads: %+v", api.uploads)
	}
	for i, u := range api.uploads {
		if !u.chunked || u.fields["expires_in_seconds"] != "2592000" || u.beta != "" {
			t.Errorf("upload %d: chunked=%v fields=%v beta=%q", i, u.chunked, u.fields, u.beta)
		}
	}
	if u := api.uploads[0]; u.filename != "cat.png" || u.ctype != "image/png" || u.size != len(files.Data["img"]) {
		t.Errorf("file part: %+v", u)
	}
	body := api.bodies[0]
	content := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	img, doc, txt := content[0].(map[string]any), content[1].(map[string]any), content[2].(map[string]any)
	if img["type"] != "image" || img["source"].(map[string]any)["file_id"] != "file_a" || img["source"].(map[string]any)["type"] != "file" ||
		doc["type"] != "document" || doc["source"].(map[string]any)["file_id"] != "file_b" || txt["text"] != "what?" {
		t.Fatalf("content blocks: %v", content)
	}
	// Thinking not shown and no effort: the model default applies (no
	// thinking parameter, no beta header).
	if _, ok := body["thinking"]; ok {
		t.Fatalf("thinking sent while not shown: %v", body["thinking"])
	}
	if _, ok := body["output_config"]; ok {
		t.Fatalf("effort sent without a setting: %v", body["output_config"])
	}
	if got := api.headers[0].Get("anthropic-beta"); got != "" {
		t.Fatalf("beta header %q", got)
	}
	// Published to the cache; the next request re-uses the ids.
	if id, _, ok := files.GetRef("img", provider.FileTargetAnthropic); !ok || id != "file_a" {
		t.Fatalf("ref: %q", id)
	}
	ch, _ = p.Stream(context.Background(), attachReq(files, false, ""))
	collect(t, ch)
	if len(api.uploads) != 2 {
		t.Fatalf("cached files uploaded again: %d uploads", len(api.uploads))
	}
}

func TestSummarizedThinkingAndEffort(t *testing.T) {
	api := &fakeAPI{}
	p := newTestProvider(t, api)
	p.caps["claude-haiku-5-5"] = provider.Capabilities{ThinkingDisplay: true, Efforts: []string{"low", "medium", "high"}}
	ch, err := p.Stream(context.Background(), provider.Request{Model: "claude-haiku-5-5", ShowThinking: true, Effort: provider.EffortMedium,
		Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	r := providertest.Collect(ch)
	if r.Err != nil || r.Thinking != "secret reasoning" || r.Text != "answer" {
		t.Fatalf("%+v", r)
	}
	// thinking -> index 0 (part_start + part_delta), text -> index 1;
	// the signature delta produces nothing.
	var kinds []string
	for _, ev := range r.Events {
		switch ev.Type {
		case provider.EventPartStart, provider.EventPartDelta, provider.EventDelta:
			kinds = append(kinds, string(ev.Type)+":"+string(rune('0'+ev.Index)))
		}
	}
	if strings.Join(kinds, ",") != "part_start:0,part_delta:0,delta:1" {
		t.Fatalf("events: %v", kinds)
	}
	body := api.bodies[0]
	th := body["thinking"].(map[string]any)
	if th["type"] != "adaptive" || th["display"] != "summarized" ||
		th["block_binding"].(map[string]any)["prefix_mismatch_behavior"] != "drop_block" || body["output_config"].(map[string]any)["effort"] != "medium" {
		t.Fatalf("request: thinking=%v output_config=%v", body["thinking"], body["output_config"])
	}
	if got := api.headers[0].Get("anthropic-beta"); got != "thinking-binding-controls-2026-08-01" {
		t.Fatalf("beta header %q", got)
	}
}

func TestEffortMapping(t *testing.T) {
	all := provider.Capabilities{Efforts: []string{"low", "medium", "high", "max"}}
	xhigh := provider.Capabilities{Efforts: []string{"low", "high", "max", effortXhighOnly}}
	none := provider.Capabilities{}
	for _, tc := range []struct {
		effort string
		caps   provider.Capabilities
		want   string
	}{
		{"", all, ""}, {"low", all, "low"}, {"medium", all, "medium"}, {"high", all, "high"}, {"max", all, "max"},
		{"max", xhigh, "xhigh"}, {"medium", xhigh, "high"}, {"low", none, ""}, {"bogus", all, ""},
	} {
		if got := string(mapEffort(tc.effort, tc.caps)); got != tc.want {
			t.Errorf("mapEffort(%q, %v) = %q, want %q", tc.effort, tc.caps.Efforts, got, tc.want)
		}
	}
	// A model without thinking display (unknown model): no thinking config,
	// no beta header.
	api := &fakeAPI{}
	p := newTestProvider(t, api)
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "claude-unknown-1", ShowThinking: true, Effort: "high",
		Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	r := providertest.Collect(ch)
	if _, ok := api.bodies[0]["thinking"]; ok || api.headers[0].Get("anthropic-beta") != "" {
		t.Fatalf("thinking sent for an unknown model: %v %q", api.bodies[0]["thinking"], api.headers[0].Get("anthropic-beta"))
	}
	if _, ok := api.bodies[0]["output_config"]; ok {
		t.Fatal("effort sent to a model without effort levels")
	}
	// The effort was not applied: the UI is told.
	if len(r.Notices) != 1 || r.Notices[0].Kind != provider.NoticeToolsEffective || r.Notices[0].Detail["effort"] != "" ||
		r.Notices[0].Detail["requested_effort"] != "high" {
		t.Fatalf("notices %+v", r.Notices)
	}
	// The static fallback claims no effort levels (conservative).
	if c := p.Caps("claude-haiku-5-5"); len(c.Efforts) != 0 || !c.ThinkingDisplay {
		t.Fatalf("static caps %+v", c)
	}
}

func TestUnsupportedParamsRetry(t *testing.T) {
	api := &fakeAPI{fileErrMsg: "thinking.type.adaptive is not supported for this model"}
	api.fileErr.Store(1)
	p := newTestProvider(t, api)
	p.caps["claude-haiku-5-5"] = provider.Capabilities{ThinkingDisplay: true, Efforts: []string{"low"}}
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "claude-haiku-5-5", ShowThinking: true, Effort: "low",
		Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	r := providertest.Collect(ch)
	if r.Err != nil || r.Text != "answer" || len(api.bodies) != 2 {
		t.Fatalf("%+v bodies=%d", r, len(api.bodies))
	}
	if _, ok := api.bodies[1]["thinking"]; ok {
		t.Fatal("retry still sends thinking")
	}
	if _, ok := api.bodies[1]["output_config"]; ok {
		t.Fatal("retry still sends effort")
	}
	if len(r.Notices) != 1 || r.Notices[0].Detail["effort"] != "" {
		t.Fatalf("notices %+v", r.Notices)
	}
	if c := p.Caps("claude-haiku-5-5"); c.ThinkingDisplay || len(c.Efforts) != 0 {
		t.Fatalf("not remembered: %+v", c)
	}
	// Other 400s are not retried.
	api.fileErrMsg, api.bodies = "max_tokens: too large", nil
	api.fileErr.Store(1)
	p2 := newTestProvider(t, api)
	ch, _ = p2.Stream(context.Background(), provider.Request{Model: "claude-opus-5-5", ShowThinking: true, Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	if r := providertest.Collect(ch); r.Err == nil || len(api.bodies) != 1 {
		t.Fatalf("unrelated 400 retried: %v %d", r.Err, len(api.bodies))
	}
}

func TestCapsFromModelsAPI(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		sup := func(b bool) string {
			if b {
				return `{"supported":true}`
			}
			return `{"supported":false}`
		}
		model := func(id string, effort string, adaptive, pdf, ptc bool) string {
			return `{"type":"model","id":"` + id + `","display_name":"` + id + `","created_at":"2026-01-01T00:00:00Z","max_tokens":64000,` +
				`"capabilities":{"image_input":{"supported":true},"pdf_input":` + sup(pdf) + `,"code_execution":` + sup(ptc) + `,` +
				`"effort":` + effort + `,"thinking":{"supported":true,"types":{"adaptive":` + sup(adaptive) + `}},` +
				`"server_tools":{"web_search":{"supported":true},"code_execution":{"supported":true}}}}`
		}
		full := `{"supported":true,"low":{"supported":true},"medium":{"supported":true},"high":{"supported":true},"xhigh":{"supported":true},"max":{"supported":true}}`
		xhigh := `{"supported":true,"low":{"supported":true},"medium":{"supported":false},"high":{"supported":true},"xhigh":{"supported":true},"max":{"supported":false}}`
		none := `{"supported":false}`
		_, _ = io.WriteString(w, `{"data":[`+model("claude-opus-5-5", full, true, true, true)+`,`+model("claude-haiku-5-5", none, false, true, false)+`,`+
			model("claude-x-1", xhigh, true, false, false)+`,`+model("claude-fable-5-2", full, true, true, true)+`],"has_more":false,"first_id":"a","last_id":"b"}`)
	})
	p := newTestProvider(t, mux)
	if err := p.ModelCache().Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	opus, haiku, x := p.Caps("claude-opus-5-5"), p.Caps("claude-haiku-5-5"), p.Caps("claude-x-1")
	if !opus.ThinkingDisplay || strings.Join(opus.Efforts, ",") != "low,medium,high,max" || !opus.WebSearchDynamic || !opus.PDF || !opus.WebFetch {
		t.Fatalf("opus %+v", opus)
	}
	if fable := p.Caps("claude-fable-5-2"); !fable.WebFetch || !fable.Fast || !fable.ThinkingDisplay || !fable.CodeExecution {
		t.Fatalf("Fable 5.2 discovered capabilities %+v", fable)
	}
	if haiku.ThinkingDisplay || len(haiku.Efforts) != 0 || haiku.WebSearchDynamic {
		t.Fatalf("haiku %+v", haiku)
	}
	if strings.Join(x.Efforts, ",") != "low,high,max" || x.PDF || x.WebFetch {
		t.Fatalf("x %+v", x)
	}
	if got := mapEffort("max", p.capsWithMarker("claude-x-1")); got != "xhigh" {
		t.Fatalf("max on an xhigh model: %q", got)
	}
}

func TestUnsupportedEffortNotice(t *testing.T) {
	api := &fakeAPI{}
	p := newTestProvider(t, api)
	p.caps["claude-haiku-5-5"] = provider.Capabilities{ThinkingDisplay: true, Efforts: []string{"low", "high"}}
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "claude-haiku-5-5", Effort: "medium",
		Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	r := providertest.Collect(ch)
	if len(r.Notices) != 1 || r.Notices[0].Detail["effort"] != "high" || r.Notices[0].Detail["requested_effort"] != "medium" {
		t.Fatalf("notices: %+v", r.Notices)
	}
	if api.bodies[0]["output_config"].(map[string]any)["effort"] != "high" {
		t.Fatalf("effort sent: %v", api.bodies[0]["output_config"])
	}
}

func TestStaleFileIsUploadedAgainOnce(t *testing.T) {
	api := &fakeAPI{fileErrMsg: "File not found: file_old"}
	api.fileErr.Store(1)
	p := newTestProvider(t, api)
	files := providertest.NewFiles()
	req := attachReq(files, false, "")
	files.SetRef("img", provider.FileTargetAnthropic, provider.Account(testKey), "file_old", "", time.Now().Add(20*24*time.Hour))
	ch, _ := p.Stream(context.Background(), req)
	r := providertest.Collect(ch)
	if r.Err != nil || r.Text != "answer" {
		t.Fatalf("%+v", r)
	}
	// First attempt: cached img + uploaded doc; retry: only the rejected
	// file (img's file_old) is uploaded again, doc keeps its new id.
	if len(api.bodies) != 2 || len(api.uploads) != 2 {
		t.Fatalf("bodies %d uploads %d", len(api.bodies), len(api.uploads))
	}
	blocks := func(i int) (string, string) {
		c := api.bodies[i]["messages"].([]any)[0].(map[string]any)["content"].([]any)
		return c[0].(map[string]any)["source"].(map[string]any)["file_id"].(string), c[1].(map[string]any)["source"].(map[string]any)["file_id"].(string)
	}
	if img, doc := blocks(0); img != "file_old" || doc != "file_a" {
		t.Fatalf("first attempt %s %s", img, doc)
	}
	if img, doc := blocks(1); img != "file_b" || doc != "file_a" {
		t.Fatalf("retry %s %s", img, doc)
	}
	// An error naming no file id re-uploads everything; only once: a
	// second failure is reported.
	api.fileErrMsg = "File not found"
	api.fileErr.Store(2)
	ch, _ = p.Stream(context.Background(), attachReq(providertest.NewFiles(), false, ""))
	if r := providertest.Collect(ch); r.Err == nil || !strings.Contains(r.Err.Error(), "File not found") {
		t.Fatalf("second failure: %+v", r)
	}
	api.fileErrMsg = ""
	// An expiring cached file (less than a day left) is uploaded again.
	files = providertest.NewFiles()
	req = attachReq(files, false, "")
	files.SetRef("img", provider.FileTargetAnthropic, provider.Account(testKey), "file_old", "", time.Now().Add(time.Hour))
	n := len(api.uploads)
	ch, _ = p.Stream(context.Background(), req)
	providertest.Collect(ch)
	if len(api.uploads) != n+2 {
		t.Fatalf("expiring file not re-uploaded: %d", len(api.uploads)-n)
	}
	// A file cached for another key is not used.
	files = providertest.NewFiles()
	req = attachReq(files, false, "")
	files.SetRef("img", provider.FileTargetAnthropic, "otheraccount", "file_x", "", time.Now().Add(20*24*time.Hour))
	n = len(api.uploads)
	ch, _ = p.Stream(context.Background(), req)
	providertest.Collect(ch)
	if len(api.uploads) != n+2 {
		t.Fatalf("other account's file used")
	}
}

func TestStreamReturnsWhileUploading(t *testing.T) {
	api := &fakeAPI{uploadGo: make(chan struct{})}
	p := newTestProvider(t, api)
	var activity atomic.Int32
	ctx := provider.WithActivity(context.Background(), func() { activity.Add(1) })
	start := time.Now()
	ch, err := p.Stream(ctx, attachReq(providertest.NewFiles(), false, ""))
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("Stream blocked: %v %s", err, time.Since(start))
	}
	time.Sleep(50 * time.Millisecond)
	if activity.Load() == 0 {
		t.Error("upload bytes not reported as activity")
	}
	close(api.uploadGo)
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
}

func TestEventSizeLimit(t *testing.T) {
	api := &fakeAPI{messageFn: func(w http.ResponseWriter) {
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		big := strings.Repeat("x", provider.AnthropicEventLimit+10)
		sse(w, "content_block_delta", textDelta(big))
	}}
	p := newTestProvider(t, api)
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "claude-haiku-5-5", Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	r := providertest.Collect(ch)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "too large") || r.Text != "" {
		t.Fatalf("%+v", r.Err)
	}
}

func TestDeleteFile(t *testing.T) {
	api := &fakeAPI{}
	p := newTestProvider(t, api)
	acct := provider.Account(testKey)
	if skipped, err := p.DeleteFile(context.Background(), "file_a", acct); skipped || err != nil {
		t.Fatal(skipped, err)
	}
	if skipped, err := p.DeleteFile(context.Background(), "file_gone", acct); skipped || err != nil {
		t.Fatalf("404 must count as deleted: %v %v", skipped, err)
	}
	if skipped, _ := p.DeleteFile(context.Background(), "file_b", "otheraccount"); !skipped {
		t.Fatal("another key's file not skipped")
	}
	if len(api.deleted) != 2 {
		t.Fatalf("deleted %v", api.deleted)
	}
}

// The same attachment in two messages is uploaded once per attempt, also
// on a forced re-upload (a second upload would queue the first file for
// deletion while the request still uses it).
func TestSharedAttachmentUploadedOnce(t *testing.T) {
	api := &fakeAPI{fileErrMsg: "File not found"}
	api.fileErr.Store(1)
	p := newTestProvider(t, api)
	files := providertest.NewFiles()
	img := files.Add("img", "cat.png", "image/png", providertest.LabelPNG("CAT", 2))
	req := provider.Request{Model: "claude-haiku-5-5", Files: files, Messages: []provider.Message{
		{Role: "user", Content: "a", Attachments: []provider.Attachment{img}},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "b", Attachments: []provider.Attachment{img}},
	}}
	ch, _ := p.Stream(context.Background(), req)
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
	if len(api.uploads) != 2 {
		t.Fatalf("uploads %d, want 1 per attempt", len(api.uploads))
	}
	ms := api.bodies[1]["messages"].([]any)
	id := func(i int) any {
		return ms[i].(map[string]any)["content"].([]any)[0].(map[string]any)["source"].(map[string]any)["file_id"]
	}
	if id(0) != id(2) || id(0) != "file_b" {
		t.Fatalf("blocks %v %v", id(0), id(2))
	}
}

// Fast mode: speed "fast" (no beta header) only on models that offer it.
func TestFastMode(t *testing.T) {
	for _, c := range []struct {
		model string
		fast  bool
	}{
		{"claude-opus-5-5", true},
		{"claude-opus-5-5-20261001", true},
		{"claude-opus-5-6", false},
		{"claude-sonnet-5-6", false},
		{"claude-fable-5-2", true},
		{"claude-fable-5-2-20261109", true},
		{"claude-fable-5-1", false},
		{"claude-fable-5-20", false},
		{"claude-fable-5-2x", false},
		{"claude-fable-5-3", false},
		{"claude-haiku-5-5", false},
	} {
		api := &fakeAPI{}
		p := newTestProvider(t, api)
		if c.model == "claude-fable-5-2" {
			caps := p.Caps(c.model)
			if !caps.WebFetch || !caps.ThinkingDisplay || !caps.CodeExecution {
				t.Fatalf("Fable 5.2 static capabilities %+v", caps)
			}
		}
		if p.Caps(c.model).Fast != c.fast {
			t.Fatalf("%s caps fast", c.model)
		}
		ch, err := p.Stream(context.Background(), provider.Request{Model: c.model, Fast: true,
			Messages: []provider.Message{{Role: "user", Content: "hi"}}})
		if err != nil {
			t.Fatal(err)
		}
		if r := providertest.Collect(ch); r.Err != nil {
			t.Fatal(r.Err)
		}
		got, ok := api.bodies[0]["speed"]
		if ok != c.fast || ok && got != "fast" {
			t.Fatalf("%s: speed=%v", c.model, got)
		}
		if strings.Contains(api.headers[0].Get("anthropic-beta"), "fast-mode") {
			t.Fatalf("%s: beta header %q", c.model, api.headers[0].Get("anthropic-beta"))
		}
	}
}
