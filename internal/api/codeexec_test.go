package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/anthropic"
	"ai-chat/internal/provider/providertest"
)

// fileProvider is a scriptProvider with code execution and a Files API
// (FetchFile) whose download is scripted.
type fileProvider struct {
	*scriptProvider
	fetch   func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error)
	fetches atomic.Int32
}

func (p *fileProvider) Caps(string) provider.Capabilities {
	return provider.Capabilities{CodeExecution: true}
}

func (p *fileProvider) FetchFile(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
	p.fetches.Add(1)
	return p.fetch(ctx, id)
}

func codeResultExtra() json.RawMessage {
	b, _ := json.Marshal(map[string]any{"code_i": 0, "stdout": "ok\n", "return_code": 0, "outcome": "ok"})
	return b
}

// codeTurn emits a code part, its result, the given file events and done
// (no text: the files and code are the answer).
func codeTurn(files ...*provider.GeneratedFile) func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
	return func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		code, _ := json.Marshal(map[string]any{"language": "python", "code": "plot()"})
		evs := []provider.Event{
			{Type: provider.EventPartStart, Index: 0, Part: &provider.Part{Type: "code", Status: "running", Extra: code}},
			{Type: provider.EventPartEnd, Index: 0, Part: &provider.Part{Type: "code", Status: "done", Extra: code}},
			{Type: provider.EventPartEnd, Index: 1, Part: &provider.Part{Type: "code_result", Extra: codeResultExtra()}},
		}
		next := 2
		for _, f := range files {
			idx := 1
			if f.ProviderFile == "" {
				idx, next = next, next+1 // a file part of its own (Gemini)
			}
			evs = append(evs, provider.Event{Type: provider.EventFile, Index: idx, File: f})
		}
		evs = append(evs, provider.Event{Type: provider.EventDone, StopReason: "end_turn"})
		for _, ev := range evs {
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}
}

func pngBody(png []byte) func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
	return func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		// The provider claims a misleading name and type: the sniffed type
		// and its extension win.
		return io.NopCloser(bytes.NewReader(png)), provider.FileMetadata{Size: int64(len(png)), Name: "plot.html", MIME: "text/html"}, nil
	}
}

func genCount(t *testing.T, st *blob.MinIO) int {
	t.Helper()
	n := 0
	if err := st.List(context.Background(), "gen/", func(blob.ObjectInfo) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestGeneratedFilesStoredAndPublished(t *testing.T) {
	store := newFakeStore()
	png := providertest.LabelPNG("PLOT", 2)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: pngBody(png)}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_011"},
		&provider.GeneratedFile{Name: "chart.png", MIME: "image/png", Data: png},
		&provider.GeneratedFile{Name: "data.csv", MIME: "text/csv", Data: []byte("a,b\n1,2\n")})
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1", "settings": map[string]any{"code_execution": true}})

	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "plot"})
	defer resp.Body.Close()
	var fileEvents []map[string]any
	var done map[string]any
	var order []string
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		order = append(order, ev.name)
		switch ev.name {
		case "file":
			fileEvents = append(fileEvents, ev.data)
		case "done":
			done = ev.data["assistant_message"].(map[string]any)
		}
		return true
	})
	if p.request().Tools.CodeExecution != true {
		t.Fatal("code execution not requested")
	}
	if len(fileEvents) != 3 || done == nil {
		t.Fatalf("events %v", order)
	}
	// A code/file-only answer is complete (visible output).
	if done["status"] != "complete" || done["file_count"] != float64(3) {
		t.Fatalf("done %v", done)
	}
	atts := done["attachments"].([]any)
	if len(atts) != 3 {
		t.Fatalf("attachments %v", atts)
	}
	a0 := atts[0].(map[string]any)
	if a0["filename"] != "plot.png" || a0["mime_type"] != "image/png" || a0["width"] == nil {
		t.Fatalf("downloaded file %v", a0)
	}
	if a2 := atts[2].(map[string]any); a2["mime_type"] != "text/csv" || a2["width"] != nil || a2["filename"] != "data.csv" {
		t.Fatalf("csv %v", a2)
	}
	// Parts: the code_result lists the downloaded file; Gemini images are file parts.
	parts := done["parts"].([]any)
	byI := map[float64]map[string]any{}
	for _, x := range parts {
		m := x.(map[string]any)
		byI[m["i"].(float64)] = m
	}
	if f := byI[1]["files"].([]any); len(f) != 1 || f[0] != a0["id"] {
		t.Fatalf("code_result files %v", byI[1])
	}
	if byI[2]["type"] != "file" || byI[2]["attachment_id"] != atts[1].(map[string]any)["id"] {
		t.Fatalf("file part %v", byI[2])
	}
	if genCount(t, st) != 3 || store.usage() != int64(2*len(png)+8) {
		t.Fatalf("objects %d, usage %d", genCount(t, st), store.usage())
	}
	// Served inline only for the sniffed image; the CSV is a download.
	r1, _ := http.Get(ts.URL + "/api/attachments/" + a0["id"].(string))
	r1.Body.Close()
	r2, _ := http.Get(ts.URL + "/api/attachments/" + atts[2].(map[string]any)["id"].(string))
	r2.Body.Close()
	if !strings.HasPrefix(r1.Header.Get("Content-Disposition"), "inline") || !strings.HasPrefix(r2.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("dispositions %q %q", r1.Header.Get("Content-Disposition"), r2.Header.Get("Content-Disposition"))
	}
	// The message JSON lists the generated files after a reload too.
	var cr convResponse
	doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &cr)
	if last := cr.Messages[len(cr.Messages)-1]; len(last.Attachments) != 3 || last.FileCount != 3 {
		t.Fatalf("reloaded %+v", last)
	}
	// The next turn's projection names the files.
	hm := []db.HistoryMessage{{Message: cr.Messages[len(cr.Messages)-1]}}
	if proj := assistantProjection(hm[0].Message); !strings.Contains(proj, "[생성 파일: plot.png]") || !strings.Contains(proj, "[생성 파일: chart.png]") {
		t.Fatalf("projection %q", proj)
	}
}

func TestGeneratedFileFailures(t *testing.T) {
	store := newFakeStore()
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		return nil, provider.FileMetadata{}, errors.New("download failed")
	}}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_bad"})
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	done := evs["done"]["assistant_message"].(map[string]any)
	if evs["notice"]["kind"] != "files_failed" || done["file_count"] != float64(0) {
		t.Fatalf("notice %v done %v", evs["notice"], done)
	}
	var res map[string]any
	for _, x := range done["parts"].([]any) {
		if m := x.(map[string]any); m["type"] == "code_result" {
			res = m
		}
	}
	// Still complete: the code and its output are visible.
	if res["files_failed"] != float64(1) || res["files"] != nil || done["status"] != "complete" {
		t.Fatalf("result %v", res)
	}
	if genCount(t, st) != 0 || store.usage() != 0 {
		t.Fatal("leftovers")
	}

	// Over the per-file limit: refused before anything is stored.
	p.fetch = pngBody(bytes.Repeat([]byte{1}, 2048))
	_, ts2, st2 := attachServer(t, store, Options{GeneratedFileMaxBytes: 1024}, p)
	c2 := createConv(t, ts2.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs = streamTurn(t, ts2.URL+"/api/conversations/"+c2.ID+"/messages", map[string]any{"content": "x"})
	if evs["notice"]["kind"] != "files_failed" || genCount(t, st2) != 0 {
		t.Fatalf("too large stored: %v", evs["notice"])
	}

	// Attachments disabled: files cannot be stored, the answer stays.
	_, ts3 := newTestServer(t, store, Options{}, p)
	c3 := createConv(t, ts3.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs = streamTurn(t, ts3.URL+"/api/conversations/"+c3.ID+"/messages", map[string]any{"content": "x"})
	if evs["notice"]["kind"] != "files_failed" || evs["done"]["assistant_message"].(map[string]any)["status"] != "complete" {
		t.Fatalf("disabled storage: %v", evs)
	}
}

// slowBody yields its bytes after delay (a slow Files API download).
type slowBody struct {
	r     io.Reader
	ctx   context.Context
	delay time.Duration
	once  bool
}

func (b *slowBody) Read(p []byte) (int, error) {
	if !b.once {
		b.once = true
		select {
		case <-time.After(b.delay):
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	return b.r.Read(p)
}

func (b *slowBody) Close() error { return nil }

func TestFinalizingKeepsLeaseDuringSlowDownload(t *testing.T) {
	store := newFakeStore()
	png := providertest.LabelPNG("SLOW", 2)
	const stale = 400 * time.Millisecond
	var asstID atomic.Value
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	p.fetch = func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		return &slowBody{r: bytes.NewReader(png), ctx: ctx, delay: 3 * stale}, provider.FileMetadata{Size: int64(len(png)), Name: "slow.png", MIME: "image/png"}, nil
	}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_slow"})
	_, ts, _ := attachServer(t, store, Options{StaleAfter: stale, LeaseRenew: 50 * time.Millisecond, Heartbeat: 100 * time.Millisecond, LocalWait: 10 * time.Millisecond}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	url := ts.URL + "/api/conversations/" + c.ID + "/messages"
	_, cancel, evs := startStream(t, url, map[string]any{"content": "x"})
	defer cancel()
	msg := waitEvent(t, evs, "message")
	asstID.Store(msg.data["assistant_message"].(map[string]any)["id"].(string))
	// The provider is done; the download takes 3x StaleAfter. Meanwhile the
	// row stays streaming with a fresh lease: another turn is refused.
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	store.mu.Lock()
	before := store.heartbeats
	store.mu.Unlock()
	time.Sleep(2 * stale)
	if m := store.message(asstID.Load().(string)); m.Status != db.StatusStreaming {
		t.Fatalf("status %s during finalizing", m.Status)
	}
	if code, _ := streamTurn(t, url, map[string]any{"content": "y"}); code != http.StatusConflict {
		t.Fatalf("second turn during finalizing: %d", code)
	}
	store.mu.Lock()
	beats := store.heartbeats - before
	store.mu.Unlock()
	if beats == 0 {
		t.Fatal("no lease renewal while the file downloaded")
	}
	var pings int
	var done map[string]any
	for ev := range evs {
		switch ev.name {
		case "done":
			done = ev.data["assistant_message"].(map[string]any)
		case "file":
			pings++
		}
	}
	if done == nil || done["status"] != "complete" || done["file_count"] != float64(1) || pings != 1 {
		t.Fatalf("final %v", done)
	}
}

func TestFinalizingContinuesAfterClientLeaves(t *testing.T) {
	store := newFakeStore()
	png := providertest.LabelPNG("BYE", 2)
	release := make(chan struct{})
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	p.fetch = func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, provider.FileMetadata{}, ctx.Err()
		}
		return io.NopCloser(bytes.NewReader(png)), provider.FileMetadata{Size: int64(len(png)), Name: "bye.png", MIME: "image/png"}, nil
	}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_bye"})
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	id := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	cancel() // the client goes away while the file downloads
	drain(evs)
	time.Sleep(50 * time.Millisecond)
	close(release)
	waitFor(t, "final write", func() bool { return store.message(id).Status != db.StatusStreaming })
	m := store.message(id)
	if m.FileCount != 1 || genCount(t, st) != 1 {
		t.Fatalf("file not kept after the client left: %+v", m)
	}
}

func TestFinalizingLeaseLostCancelsFiles(t *testing.T) {
	store := newFakeStore()
	png := providertest.LabelPNG("LOST", 2)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	cancelled := make(chan struct{})
	p.fetch = func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		// A body that blocks until the saver is cancelled.
		return &slowBody{r: bytes.NewReader(png), ctx: ctx, delay: time.Hour}, provider.FileMetadata{Size: int64(len(png)), Name: "lost.png", MIME: "image/png"}, nil
	}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_lost"})
	_, ts, st := attachServer(t, store, Options{StaleAfter: time.Second, LeaseRenew: 20 * time.Millisecond}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	defer cancel()
	id := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	store.expire(id) // another pod's sweep took the row over
	go func() {
		ev := waitEvent(t, evs, "error")
		if ev.data["kind"] != KindLeaseLost {
			t.Errorf("error %v", ev.data)
		}
		close(cancelled)
	}()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("finalizing did not stop after the lease was lost")
	}
	if genCount(t, st) != 0 || store.message(id).FileCount != 0 || store.usage() != 0 {
		t.Fatalf("unpublished file left: objects %d", genCount(t, st))
	}
}

func TestPublishAfterLeaseLostRemovesObject(t *testing.T) {
	// The row ends between the PUT and the publish: the object is removed
	// and the reservation released.
	store := newFakeStore()
	png := providertest.LabelPNG("RACE", 2)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	p.fetch = func(ctx context.Context, fid string) (io.ReadCloser, provider.FileMetadata, error) {
		store.mu.Lock()
		var id string
		for mid, m := range store.msgs {
			if m.Status == db.StatusStreaming {
				id = mid
			}
		}
		store.mu.Unlock()
		store.expire(id)
		return io.NopCloser(bytes.NewReader(png)), provider.FileMetadata{Size: int64(len(png)), Name: "race.png", MIME: "image/png"}, nil
	}
	p.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Index: 0, Text: "here"}
		ch <- provider.Event{Type: provider.EventFile, Index: 1, File: &provider.GeneratedFile{ProviderFile: "file_race"}}
		ch <- provider.Event{Type: provider.EventDone}
	}
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	defer cancel()
	waitEvent(t, evs, "message")
	drain(evs)
	if genCount(t, st) != 0 || store.usage() != 0 {
		t.Fatalf("object kept after a failed publish: %d", genCount(t, st))
	}
}

func TestContainerReusedFromHistory(t *testing.T) {
	store := newFakeStore()
	p := &reuseProvider{fileProvider: &fileProvider{scriptProvider: &scriptProvider{id: "s", run: replyWith("ok")}}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1", "settings": map[string]any{"code_execution": true}})
	u := store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleUser, Content: "q"})
	a := store.addMessage(db.Message{ConversationID: c.ID, ParentID: &u.ID, Role: db.RoleAssistant, Content: "a", Provider: "s", Model: "m1"})
	store.mu.Lock()
	store.raw[a.ID] = []byte(`container_9`)
	store.mu.Unlock()
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "again"})
	if got := p.request().Container; got != "container_9" {
		t.Fatalf("container %q", got)
	}
}

// reuseProvider reads the container straight from the stored raw bytes.
type reuseProvider struct{ *fileProvider }

func (p *reuseProvider) ReusableContainer(raw []byte) string { return string(raw) }

// TestAnthropicCodeExecutionEndToEnd drives the real Anthropic adapter
// against a fake upstream with the real stream shapes: a code execution turn
// whose output file is downloaded from the Files API into storage, then a
// second turn that reuses the container and re-sends the raw frames.
func TestAnthropicCodeExecutionEndToEnd(t *testing.T) {
	png := providertest.LabelPNG("2^20", 2)
	var bodies []map[string]any
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/files/file_011CPng":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"file_011CPng","type":"file","filename":"plot.png","mime_type":"image/png","size_bytes":%d,"created_at":"2026-10-21T00:00:00Z","downloadable":true}`, len(png))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/files/file_011CPng/content":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(png)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["tools"] != nil { // not the auto-title request
				mu.Lock()
				bodies = append(bodies, b)
				mu.Unlock()
			}
			w.Header().Set("Content-Type", "text/event-stream")
			send := func(ev, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data) }
			send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"container":null,"usage":{"input_tokens":9,"output_tokens":1}}}`)
			send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_b1","name":"bash_code_execution","input":{}}}`)
			send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\": \"python3 plot.py\"}"}}`)
			send("content_block_stop", `{"type":"content_block_stop","index":0}`)
			send("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"bash_code_execution_tool_result","tool_use_id":"srvtoolu_b1","content":{"type":"bash_code_execution_result","stdout":"1048576\n","stderr":"","return_code":0,"content":[{"type":"bash_code_execution_output","file_id":"file_011CPng"}]}}}`)
			send("content_block_stop", `{"type":"content_block_stop","index":1}`)
			send("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`)
			send("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Done."}}`)
			send("content_block_stop", `{"type":"content_block_stop","index":2}`)
			send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","container":{"id":"container_E2E","expires_at":"2099-01-01T00:00:00Z"}},"usage":{"output_tokens":20}}`)
			send("message_stop", `{"type":"message_stop"}`)
		default:
			http.NotFound(w, r) // model listing: static list and caps
		}
	}))
	t.Cleanup(up.Close)
	zero := 0
	p := anthropic.New(anthropic.Options{APIKey: "sk-ant-test", BaseURL: up.URL, MaxRetries: &zero})
	store := newFakeStore()
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "anthropic", "model": "claude-haiku-5-5", "settings": map[string]any{"code_execution": true}})
	url := ts.URL + "/api/conversations/" + c.ID + "/messages"
	_, evs := streamTurn(t, url, map[string]any{"content": "plot 2**20"})
	done := evs["done"]["assistant_message"].(map[string]any)
	if done["status"] != "complete" || done["file_count"] != float64(1) || evs["file"] == nil || genCount(t, st) != 1 {
		t.Fatalf("turn 1: %v / %v", done, evs["file"])
	}
	if a := evs["file"]["attachment"].(map[string]any); a["filename"] != "plot.png" || a["mime_type"] != "image/png" {
		t.Fatalf("file %v", a)
	}
	_, evs = streamTurn(t, url, map[string]any{"content": "again"})
	if evs["done"] == nil {
		t.Fatalf("turn 2: %v", evs)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("%d requests", len(bodies))
	}
	if bodies[0]["container"] != nil || bodies[1]["container"] != "container_E2E" {
		t.Fatalf("containers %v, %v", bodies[0]["container"], bodies[1]["container"])
	}
	msgs := bodies[1]["messages"].([]any)
	asst, _ := json.Marshal(msgs[1])
	if !strings.Contains(string(asst), `"bash_code_execution_tool_result"`) || !strings.Contains(string(asst), `"file_011CPng"`) {
		t.Fatalf("raw frames not re-sent: %s", asst)
	}
}

func TestGeneratedFileHelpers(t *testing.T) {
	old := map[string]json.RawMessage{"files": json.RawMessage(`["a"]`), "files_failed": json.RawMessage(`1`), "stdout": json.RawMessage(`"x"`)}
	got := string(keepAPIFields(old, json.RawMessage(`{"stdout":"y","outcome":"ok"}`)))
	if !strings.Contains(got, `"files":["a"]`) || !strings.Contains(got, `"files_failed":1`) || !strings.Contains(got, `"stdout":"y"`) {
		t.Fatalf("keepAPIFields %s", got)
	}
	if got := string(keepAPIFields(old, json.RawMessage(`{"files":["b"]}`))); !strings.Contains(got, `"files":["b"]`) {
		t.Fatalf("adapter value lost: %s", got)
	}
	for _, c := range []struct{ name, claimed, want string }{
		{"data.csv", "text/csv", "text/csv"},
		{"page.html", "text/html", "text/html; charset=utf-8"},
		{"x.png", "image/png", "application/octet-stream"}, // not a sniffed image: never an image type
		{"noext", "image/svg+xml", "application/octet-stream"},
		{"noext", "application/pdf", "application/pdf"},
		{"noext", "", "application/octet-stream"},
	} {
		got := displayType(c.name, c.claimed)
		if mt, _, _ := strings.Cut(got, ";"); mt != strings.Split(c.want, ";")[0] {
			t.Errorf("displayType(%q, %q) = %q", c.name, c.claimed, got)
		}
	}
	if n := generatedName("../../etc/plot.html", "image/png"); n != "plot.png" {
		t.Fatalf("generatedName %q", n)
	}
}
