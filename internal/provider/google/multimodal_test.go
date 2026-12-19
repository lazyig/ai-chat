package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// fakeGemini emulates the Files API (resumable upload, state polling) and
// streamGenerateContent.
type fakeGemini struct {
	mu       sync.Mutex
	base     string
	bodies   []map[string]any
	uploads  int
	chunks   int
	gets     int
	deletes  []string
	state    string // state returned by the upload; GET then returns final
	final    string // state after polling
	streamFn func(w http.ResponseWriter)
	nextFile atomic.Int32
}

func (f *fakeGemini) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/upload/v1beta/files":
		f.mu.Lock()
		f.uploads++
		f.mu.Unlock()
		if r.Header.Get("X-Goog-Upload-Protocol") != "resumable" || r.Header.Get("X-Goog-Upload-Command") != "start" {
			w.WriteHeader(400)
			return
		}
		n := f.nextFile.Add(1)
		w.Header().Set("X-Goog-Upload-Url", f.base+"/resumable/"+string(rune('a'+n-1)))
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/resumable/"):
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.chunks++
		f.mu.Unlock()
		name := "files/" + strings.TrimPrefix(r.URL.Path, "/resumable/")
		w.Header().Set("X-Goog-Upload-Status", "final")
		_, _ = io.WriteString(w, `{"file":{"name":"`+name+`","uri":"`+f.base+`/v1beta/`+name+`","mimeType":"image/png","state":"`+f.state+`"}}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1beta/files/"):
		f.mu.Lock()
		f.gets++
		f.mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/v1beta/")
		_, _ = io.WriteString(w, `{"name":"`+name+`","uri":"`+f.base+`/v1beta/`+name+`","state":"`+f.final+`","error":{"message":"bad file"}}`)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1beta/files/"):
		f.mu.Lock()
		f.deletes = append(f.deletes, strings.TrimPrefix(r.URL.Path, "/v1beta/"))
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		if f.streamFn != nil {
			f.streamFn(w)
			return
		}
		sseHeaders(w)
		chunk(w, textChunk("thinking about it", true))
		chunk(w, `{"candidates":[{"content":{"parts":[{"text":"The answer","thoughtSignature":"c2ln"}],"role":"model"},"index":0}]}`)
		chunk(w, textChunk(" is 4.", false))
		chunk(w, finalChunk)
	default:
		w.WriteHeader(404)
	}
}

func fastPoll(t *testing.T) {
	old, oldT := fileStatePoll, fileStateTimeout
	fileStatePoll, fileStateTimeout = 10*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { fileStatePoll, fileStateTimeout = old, oldT })
}

func studioWith(t *testing.T, f *fakeGemini) *Provider {
	t.Helper()
	p := newAIStudio(t, f)
	f.base = strings.TrimSuffix(p.client.ClientConfig().HTTPOptions.BaseURL, "/")
	return p
}

func filesReq(files *providertest.Files, model string, show bool, effort string) provider.Request {
	img := files.Add("img", "cat.png", "image/png", providertest.LabelPNG("CAT", 2))
	doc := files.Add("doc", "doc.pdf", "application/pdf", providertest.TextPDF("PELICAN"))
	return provider.Request{Model: model, Files: files, ShowThinking: show, Effort: effort,
		Messages: []provider.Message{{Role: "user", Content: "what?", Attachments: []provider.Attachment{img, doc}}}}
}

func TestAIStudioFilesUploadAndPolling(t *testing.T) {
	fastPoll(t)
	f := &fakeGemini{state: "PROCESSING", final: "ACTIVE"}
	p := studioWith(t, f)
	files := providertest.NewFiles()
	ch, err := p.Stream(context.Background(), filesReq(files, "gemini-3.8-flash", true, provider.EffortLow))
	if err != nil {
		t.Fatal(err)
	}
	r := providertest.Collect(ch)
	if r.Err != nil || r.Text != "The answer is 4." || r.Thinking != "thinking about it" {
		t.Fatalf("%+v", r)
	}
	if f.uploads != 2 || f.chunks != 2 || f.gets != 2 {
		t.Fatalf("uploads %d chunks %d polls %d", f.uploads, f.chunks, f.gets)
	}
	parts := f.bodies[0]["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	fd := parts[0].(map[string]any)["fileData"].(map[string]any)
	if !strings.HasSuffix(fd["fileUri"].(string), "/v1beta/files/a") || fd["mimeType"] != "image/png" ||
		parts[1].(map[string]any)["fileData"].(map[string]any)["mimeType"] != "application/pdf" || parts[2].(map[string]any)["text"] != "what?" {
		t.Fatalf("parts: %v", parts)
	}
	tc := f.bodies[0]["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)
	if tc["includeThoughts"] != true || tc["thinkingLevel"] != "LOW" {
		t.Fatalf("thinking config: %v", tc)
	}
	uri, name, ok := files.GetRef("img", provider.FileTargetGemini)
	if !ok || name != "files/a" || !strings.HasSuffix(uri, "/files/a") {
		t.Fatalf("ref %q %q", uri, name)
	}
	// Budget for the upload buffer was taken (and released).
	if log := files.CallLog(); log[0] != "acquire 16777216" || files.Acquired != 0 {
		t.Fatalf("calls %v held %d", log, files.Acquired)
	}
	// The cache is used next time.
	ch, _ = p.Stream(context.Background(), filesReq(files, "gemini-3.8-flash", false, ""))
	providertest.Collect(ch)
	if f.uploads != 2 {
		t.Fatalf("cached files uploaded again (%d)", f.uploads)
	}
}

func TestAIStudioFileFailedOrSlow(t *testing.T) {
	fastPoll(t)
	for _, final := range []string{"FAILED", "PROCESSING"} {
		f := &fakeGemini{state: "PROCESSING", final: final}
		p := studioWith(t, f)
		ch, _ := p.Stream(context.Background(), filesReq(providertest.NewFiles(), "gemini-3.8-flash", false, ""))
		r := providertest.Collect(ch)
		if provider.KindOf(r.Err) != provider.KindAttachment {
			t.Fatalf("%s: %v", final, r.Err)
		}
		if len(f.deletes) != 1 || len(f.bodies) != 0 {
			t.Fatalf("%s: deletes %v, requests %d", final, f.deletes, len(f.bodies))
		}
	}
}

func TestAgentPlatformInline(t *testing.T) {
	f := &fakeGemini{}
	p := newAgentPlatformExpress(t, f)
	files := providertest.NewFiles()
	req := filesReq(files, "gemini-3-pro-preview", true, provider.EffortMedium)
	ch, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	r := providertest.Collect(ch)
	if r.Err != nil || r.Text != "The answer is 4." {
		t.Fatalf("%+v", r)
	}
	// The budget is acquired before anything is read, and released.
	log := files.CallLog()
	total := len(files.Data["img"]) + len(files.Data["doc"])
	if len(log) != 3 || !strings.HasPrefix(log[0], "acquire ") || log[1] != "open img" || log[2] != "open doc" {
		t.Fatalf("call order: %v", log)
	}
	if log[0] != "acquire "+itoa(int64(total)*InlineBudgetFactor) || files.Acquired != 0 {
		t.Fatalf("budget %q (held %d)", log[0], files.Acquired)
	}
	parts := f.bodies[0]["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	inline := parts[0].(map[string]any)["inlineData"].(map[string]any)
	data, _ := base64.StdEncoding.DecodeString(inline["data"].(string))
	if inline["mimeType"] != "image/png" || string(data) != string(files.Data["img"]) || f.uploads != 0 {
		t.Fatalf("inline: %v uploads=%d", inline["mimeType"], f.uploads)
	}
	// Gemini 3 Pro preview supports low/high only: medium -> high, with a notice.
	tc := f.bodies[0]["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)
	if tc["thinkingLevel"] != "HIGH" || len(r.Notices) != 1 || r.Notices[0].Detail["effort"] != "high" {
		t.Fatalf("effort: %v %+v", tc, r.Notices)
	}
	// A refused budget fails before reading.
	files = providertest.NewFiles()
	files.AcquireErr = provider.NewError(provider.KindOverloaded, "", 0, "busy")
	ch, _ = p.Stream(context.Background(), filesReq(files, "gemini-3.8-flash", false, ""))
	if r := providertest.Collect(ch); provider.KindOf(r.Err) != provider.KindOverloaded || len(files.CallLog()) != 1 {
		t.Fatalf("refused budget: %v %v", r.Err, files.CallLog())
	}
	// Google Search grounding and code execution are verified for express mode.
	if c := p.Caps("gemini-3.8-flash"); c.MaxInlineBytes != InlineRequestBytes || c.GIF || !c.WebSearch || !c.CodeExecution {
		t.Fatalf("caps %+v", c)
	}
}

func itoa(n int64) string { return formatInt(n) }

func formatInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestThoughtPartsAndIndexes(t *testing.T) {
	f := &fakeGemini{streamFn: func(w http.ResponseWriter) {
		sseHeaders(w)
		chunk(w, textChunk("t1", true))
		chunk(w, textChunk("t2", true))
		chunk(w, `{"candidates":[{"content":{"parts":[{"text":"a","thoughtSignature":"c2ln"}],"role":"model"},"index":0}]}`)
		chunk(w, textChunk("t3", true))
		chunk(w, textChunk("b", false))
		chunk(w, finalChunk)
	}}
	p := newAIStudio(t, f)
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "gemini-3.8-flash", ShowThinking: true, Messages: []provider.Message{{Role: "user", Content: "q"}}})
	r := providertest.Collect(ch)
	var got []string
	for _, ev := range r.Events {
		switch ev.Type {
		case provider.EventPartStart, provider.EventPartDelta, provider.EventDelta:
			got = append(got, string(ev.Type)+":"+formatInt(int64(ev.Index))+":"+ev.Text)
		}
	}
	want := "part_start:0:,part_delta:0:t1,part_delta:0:t2,delta:1:a,part_start:2:,part_delta:2:t3,delta:3:b"
	if strings.Join(got, ",") != want {
		t.Fatalf("events\n got %v\nwant %v", strings.Join(got, ","), want)
	}
	// Without ShowThinking the thoughts are dropped and text is one part.
	ch, _ = p.Stream(context.Background(), provider.Request{Model: "gemini-3.8-flash", Messages: []provider.Message{{Role: "user", Content: "q"}}})
	r = providertest.Collect(ch)
	for _, ev := range r.Events {
		if ev.Type == provider.EventPartStart || (ev.Type == provider.EventDelta && ev.Index != 0) {
			t.Fatalf("unexpected %+v", ev)
		}
	}
	if r.Text != "ab" {
		t.Fatalf("text %q", r.Text)
	}
}

func TestEffortTable(t *testing.T) {
	for _, tc := range []struct {
		model, effort string
		level         genai.ThinkingLevel
		budget        int32
		applied       string
	}{
		{"gemini-3.8-flash", "low", genai.ThinkingLevelLow, 0, "low"},
		{"gemini-3.8-flash", "medium", genai.ThinkingLevelMedium, 0, "medium"},
		{"gemini-3.8-flash", "max", genai.ThinkingLevelHigh, 0, "high"},
		{"gemini-4-argon", "high", genai.ThinkingLevelHigh, 0, "high"},
		{"gemini-3-pro-preview", "low", genai.ThinkingLevelLow, 0, "low"},
		{"gemini-3-pro-preview", "medium", genai.ThinkingLevelHigh, 0, "high"},
		{"gemini-3.1-pro-preview", "medium", genai.ThinkingLevelMedium, 0, "medium"},
		{"gemini-2.5-flash", "low", "", 1024, "low"},
		{"gemini-2.5-flash", "medium", "", 8192, "medium"},
		{"gemini-2.5-flash", "max", "", 24576, "high"},
		{"gemini-2.5-pro", "high", "", 32768, "high"},
		{"gemini-3.8-flash", "", "", 0, ""},
	} {
		tcfg := &genai.ThinkingConfig{}
		applied := applyEffort(tcfg, tc.model, tc.effort)
		var budget int32
		if tcfg.ThinkingBudget != nil {
			budget = *tcfg.ThinkingBudget
		}
		if applied != tc.applied || tcfg.ThinkingLevel != tc.level || budget != tc.budget {
			t.Errorf("%s/%s: applied %q level %q budget %d", tc.model, tc.effort, applied, tcfg.ThinkingLevel, budget)
		}
		if version(tc.model) >= 4 && tcfg.ThinkingBudget != nil {
			t.Errorf("%s: budget sent to Gemini 4", tc.model)
		}
	}
}

func TestGenAIEventLimit(t *testing.T) {
	f := &fakeGemini{streamFn: func(w http.ResponseWriter) {
		sseHeaders(w)
		chunk(w, textChunk(strings.Repeat("x", provider.GenAIEventLimit+10), false))
		chunk(w, finalChunk)
	}}
	p := newAIStudio(t, f)
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "gemini-3.8-flash", Messages: []provider.Message{{Role: "user", Content: "q"}}})
	r := providertest.Collect(ch)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "too large") || r.Text != "" {
		t.Fatalf("%v %d", r.Err, len(r.Text))
	}
}

func TestGeminiDeleteFile(t *testing.T) {
	f := &fakeGemini{}
	p := studioWith(t, f)
	if skipped, err := p.DeleteFile(context.Background(), "files/a", provider.Account(testKey)); skipped || err != nil {
		t.Fatal(skipped, err)
	}
	if skipped, _ := p.DeleteFile(context.Background(), "files/b", "other"); !skipped {
		t.Fatal("other key not skipped")
	}
	if len(f.deletes) != 1 || f.deletes[0] != "files/a" {
		t.Fatalf("%v", f.deletes)
	}
}

func TestEffortNotAppliedNotice(t *testing.T) {
	f := &fakeGemini{}
	p := newAIStudio(t, f)
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "gemini-2.0-flash", Effort: "high", Messages: []provider.Message{{Role: "user", Content: "q"}}})
	r := providertest.Collect(ch)
	if len(r.Notices) != 1 || r.Notices[0].Detail["effort"] != "" || r.Notices[0].Detail["requested_effort"] != "high" {
		t.Fatalf("%+v", r.Notices)
	}
	if _, ok := f.bodies[0]["generationConfig"].(map[string]any)["thinkingConfig"]; ok {
		t.Fatal("thinking config sent below 2.5")
	}
}

func TestClassifyUploadText(t *testing.T) {
	for msg, want := range map[string]string{
		"Failed to create file. Ran into an error: Error 429, Message: Resource has been exhausted, Status: RESOURCE_EXHAUSTED": provider.KindRateLimit,
		"Failed to create file. Ran into an error: Error 400, Message: API key not valid":                                       provider.KindAuth,
		"Failed to create file. Ran into an error: Error 503, Status: UNAVAILABLE":                                              provider.KindOverloaded,
		"Failed to create file. Ran into an error: Error 400, Message: bad":                                                     "",
	} {
		if got, _ := classifyUploadText(msg); got != want {
			t.Errorf("%q: %q want %q", msg, got, want)
		}
	}
}

func TestSharedAttachmentUploadedOnceGemini(t *testing.T) {
	fastPoll(t)
	f := &fakeGemini{state: "ACTIVE", final: "ACTIVE"}
	p := studioWith(t, f)
	files := providertest.NewFiles()
	img := files.Add("img", "cat.png", "image/png", providertest.LabelPNG("CAT", 2))
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "gemini-3.8-flash", Files: files, Messages: []provider.Message{
		{Role: "user", Content: "a", Attachments: []provider.Attachment{img}},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "b", Attachments: []provider.Attachment{img}},
	}})
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
	if f.uploads != 1 {
		t.Fatalf("uploads %d", f.uploads)
	}
}

// The inline budget stays held while the stream runs (automatic
// continuation re-serializes the contents) and is released at the end.
func TestInlineBudgetHeldUntilStreamEnds(t *testing.T) {
	files := providertest.NewFiles()
	var during int64
	f := &fakeGemini{}
	f.streamFn = func(w http.ResponseWriter) {
		sseHeaders(w)
		chunk(w, textChunk("first", false))
		time.Sleep(100 * time.Millisecond)
		during = files.Held()
		chunk(w, finalChunk)
	}
	p := newAgentPlatformExpress(t, f)
	ch, _ := p.Stream(context.Background(), filesReq(files, "gemini-3.8-flash", false, ""))
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
	if during == 0 || files.Held() != 0 {
		t.Fatalf("held during the stream %d, after %d", during, files.Held())
	}
}
