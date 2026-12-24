package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

func thinkingThen(text string) func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
	return func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		evs := []provider.Event{
			{Type: provider.EventPartStart, Index: 0, Part: &provider.Part{Type: "thinking"}},
			{Type: provider.EventPartDelta, Index: 0, Text: "pondering "},
			{Type: provider.EventPartDelta, Index: 0, Text: "deeply"},
		}
		if text != "" {
			evs = append(evs, provider.Event{Type: provider.EventDelta, Index: 1, Text: text})
		}
		evs = append(evs, provider.Event{Type: provider.EventDone})
		for _, ev := range evs {
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}
}

func TestPartsStreamAndPersist(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: thinkingThen("answer")}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	defer resp.Body.Close()
	var names []string
	var done map[string]any
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		names = append(names, ev.name)
		switch ev.name {
		case "message":
			if _, ok := ev.data["build"]; !ok {
				t.Error("message event without build")
			}
		case "part_start":
			if ev.data["i"].(float64) != 0 || ev.data["part"].(map[string]any)["type"] != "thinking" {
				t.Errorf("part_start %v", ev.data)
			}
		case "delta":
			if ev.data["i"].(float64) != 1 || ev.data["text"] != "answer" {
				t.Errorf("delta %v", ev.data)
			}
		case "done":
			done = ev.data
		}
		return true
	})
	if strings.Join(names, ",") != "message,part_start,part_delta,part_delta,delta,done" {
		t.Fatalf("events: %v", names)
	}
	m := done["assistant_message"].(map[string]any)
	parts := m["parts"].([]any)
	if m["content"] != "answer" || len(parts) != 2 || parts[0].(map[string]any)["text"] != "pondering deeply" ||
		parts[1].(map[string]any)["type"] != "text" {
		t.Fatalf("final: %v", m)
	}
	// A text-only answer keeps parts null.
	p.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "plain"}
		ch <- provider.Event{Type: provider.EventDone}
	}
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q2"})
	if evs["done"]["assistant_message"].(map[string]any)["parts"] != nil {
		t.Fatalf("text-only parts: %v", evs["done"]["assistant_message"])
	}
}

func TestThinkingOnlyIsErrorAndRestores(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: thinkingThen("first")}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	if _, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"}); evs["done"] == nil {
		t.Fatal("first turn failed")
	}
	p.run = thinkingThen("")
	// Regenerate with a thinking-only answer: an error keeping its parts,
	// and the previous answer comes back.
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/regenerate", nil)
	e := evs["error"]
	if e == nil || e["restored"] != true || !strings.Contains(e["error"].(string), "only thought") || e["kind"] != KindThinkingOnly ||
		e["assistant_message"].(map[string]any)["error_kind"] != KindThinkingOnly {
		t.Fatalf("regenerate: %v", e)
	}
	if parts := e["assistant_message"].(map[string]any)["parts"].([]any); len(parts) != 1 {
		t.Fatalf("thinking parts not kept: %v", e["assistant_message"])
	}
	var got convResponse
	doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &got)
	if len(got.Messages) != 2 || got.Messages[1].Content != "first" {
		t.Fatalf("not restored: %+v", got.Messages)
	}
	// Send with a thinking-only answer: stored as error with its parts.
	_, evs = streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "again"})
	if evs["error"] == nil || evs["error"]["assistant_message"].(map[string]any)["status"] != "error" {
		t.Fatalf("send: %v", evs)
	}
	doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &got)
	last := got.Messages[len(got.Messages)-1]
	if last.Status != db.StatusError || len(db.ParseParts(last.Parts)) != 1 {
		t.Fatalf("stored: %+v", last)
	}
}

func TestThinkingProgressIsSaved(t *testing.T) {
	store := newFakeStore()
	release := make(chan struct{})
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventPartStart, Index: 0, Part: &provider.Part{Type: "thinking"}}
		ch <- provider.Event{Type: provider.EventPartDelta, Index: 0, Text: "still thinking"}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		ch <- provider.Event{Type: provider.EventDelta, Index: 1, Text: "ok"}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{SaveInterval: 20 * time.Millisecond}, p)
	c := createConv(t, ts.URL, nil)
	done := make(chan map[string]map[string]any)
	go func() {
		_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
		done <- evs
	}()
	// A thinking-only stream (content still empty) is saved.
	waitFor(t, "thinking progress", func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		for _, b := range store.progParts {
			if strings.Contains(string(b), "still thinking") {
				return true
			}
		}
		return false
	})
	close(release)
	if evs := <-done; evs["done"] == nil {
		t.Fatal("turn failed")
	}
}

func TestPersisterRevisionSavesSameLength(t *testing.T) {
	store := newFakeStore()
	s := New(store, provider.NewRegistry(), Options{SaveInterval: time.Millisecond, SaveChars: 1})
	c, _ := store.CreateConversation(context.Background(), db.OwnerScope(), db.Conversation{})
	a := store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleAssistant, Status: db.StatusStreaming})
	ps := s.startPersister(context.Background(), a.ID)
	defer ps.stop()
	ps.offer(snapshot{rev: 1, content: "abc"})
	waitFor(t, "first save", func() bool { return store.message(a.ID).Content == "abc" })
	ps.offer(snapshot{rev: 2, content: "abd"}) // same length
	waitFor(t, "same-length save", func() bool { return store.message(a.ID).Content == "abd" })
	ps.offer(snapshot{rev: 3, content: "abd", parts: []byte(`[{"i":0,"type":"thinking","text":"t"}]`)})
	waitFor(t, "parts-only save", func() bool { return len(store.message(a.ID).Parts) > 0 })
}

func TestSettingsDriveTheRequest(t *testing.T) {
	store := newFakeStore()
	p := &capsProvider{scriptProvider: &scriptProvider{id: "s", run: replyWith("ok")},
		caps: provider.Capabilities{ThinkingDisplay: true, Efforts: []string{"low", "high"}}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"settings": map[string]any{"effort": "low"}})
	if string(c.Settings) != `{"effort":"low"}` {
		t.Fatalf("created settings: %s", c.Settings)
	}
	var patched db.Conversation
	if code := doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"settings": map[string]any{"show_thinking": true}}, &patched); code != 200 {
		t.Fatal(code)
	}
	var set ConversationSettings
	_ = json.Unmarshal(patched.Settings, &set)
	if !set.ShowThinking || set.Effort != "low" {
		t.Fatalf("merged settings: %s", patched.Settings)
	}
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if rq := p.request(); !rq.ShowThinking || rq.Effort != "low" || rq.TurnBudget <= 0 {
		t.Fatalf("request: show=%v effort=%q budget=%d", rq.ShowThinking, rq.Effort, rq.TurnBudget)
	}
	// Without thinking display, ShowThinking is not requested.
	p.caps.ThinkingDisplay = false
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if p.request().ShowThinking {
		t.Fatal("ShowThinking without caps")
	}
	// Settings sent with the turn apply to that turn (atomically, like
	// provider/model) and are saved.
	p.caps.ThinkingDisplay = true
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q", "settings": map[string]any{"effort": "high", "show_thinking": false}})
	if rq := p.request(); rq.Effort != "high" || rq.ShowThinking {
		t.Fatalf("turn settings: %+v", rq)
	}
	if got := store.conv(c.ID); !strings.Contains(string(got.Settings), `"effort":"high"`) {
		t.Fatalf("saved %s", got.Settings)
	}
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/regenerate", map[string]any{"settings": map[string]any{"effort": "low"}})
	if rq := p.request(); rq.Effort != "low" {
		t.Fatalf("regenerate settings: %+v", rq)
	}
	if code, _ := errorBodyOf(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q", "settings": map[string]any{"effort": "x"}}); code != 400 {
		t.Fatalf("bad turn settings: %d", code)
	}
	for _, bad := range []map[string]any{
		{"settings": map[string]any{"effort": "extreme"}},
		{"settings": map[string]any{"unknown": true}},
		{"settings": map[string]any{"show_thinking": "yes"}},
	} {
		if code := doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, bad, nil); code != 400 {
			t.Errorf("%v: %d", bad, code)
		}
	}
}

func TestNoticesAndPlaceholders(t *testing.T) {
	store := newFakeStore()
	p := &capsProvider{scriptProvider: &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeToolsEffective, Detail: map[string]any{"effort": "high"}}}
		ch <- provider.Event{Type: provider.EventDelta, Text: "ok"}
		ch <- provider.Event{Type: provider.EventDone}
	}}, caps: provider.Capabilities{Images: true}} // no GIF, no PDF
	_, ts, _ := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	_, gif := upload(t, ts.URL, "a.gif", "image/gif", []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"), "")
	_, png := upload(t, ts.URL, "b.png", "image/png", providertest.LabelPNG("x", 1), "")
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages",
		map[string]any{"content": "look", "attachment_ids": []string{gif["id"].(string), png["id"].(string)}})
	defer resp.Body.Close()
	var notices []map[string]any
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		if ev.name == "notice" {
			notices = append(notices, ev.data)
		}
		return true
	})
	if len(notices) != 2 || notices[0]["kind"] != provider.NoticeAttachmentsOmitted || notices[1]["kind"] != provider.NoticeToolsEffective {
		t.Fatalf("notices: %v", notices)
	}
	items := notices[0]["detail"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["filename"] != "a.gif" {
		t.Fatalf("omitted: %v", items)
	}
	rq := p.request()
	last := rq.Messages[len(rq.Messages)-1]
	if len(last.Attachments) != 1 || last.Attachments[0].Name != "b.png" ||
		!strings.Contains(last.Content, "[첨부: a.gif (image/gif) — 이 모델은 GIF를 지원하지 않아 생략됨]") || rq.Files == nil {
		t.Fatalf("request: %+v", last)
	}
}

func TestModelsCapsAndLimits(t *testing.T) {
	p := &capsProvider{scriptProvider: &scriptProvider{id: "s"}, caps: provider.Capabilities{Images: true, PDF: true, Efforts: []string{"low"}}}
	_, ts, _ := attachServer(t, newFakeStore(), Options{BuildID: "b1"}, p)
	var m struct {
		Build     string         `json:"build"`
		Limits    map[string]any `json:"limits"`
		Providers []struct {
			Models []provider.Model `json:"models"`
		} `json:"providers"`
	}
	doJSON(t, "GET", ts.URL+"/api/models", nil, &m)
	if m.Build != "b1" || m.Limits["attachments"] != true || m.Limits["max_per_message"].(float64) != 10 {
		t.Fatalf("%+v", m)
	}
	caps := m.Providers[0].Models[0].Caps
	if caps == nil || !caps.Images || !caps.PDF || caps.GIF || len(caps.Efforts) != 1 {
		t.Fatalf("caps: %+v", caps)
	}
}

func hist(ms ...db.Message) []db.HistoryMessage {
	out := make([]db.HistoryMessage, len(ms))
	for i, m := range ms {
		out[i] = db.HistoryMessage{Message: m}
	}
	return out
}

func att(id, mime string, size int64) db.AttachmentMeta {
	return db.AttachmentMeta{ID: id, Filename: id, MimeType: mime, SizeBytes: size}
}

func TestBuildHistoryAttachments(t *testing.T) {
	thinkingOnly := json.RawMessage(`[{"i":0,"type":"thinking","text":"hmm"}]`)
	fileOnly := json.RawMessage(`[{"i":0,"type":"file","attachment_id":"x"}]`)
	msgs := hist(
		db.Message{Role: "user", Attachments: []db.AttachmentMeta{att("old1", "image/png", 3<<20), att("old2", "application/pdf", 3<<20)}},
		db.Message{Role: "assistant", Status: "complete", Parts: thinkingOnly},              // thinking only: skipped
		db.Message{Role: "assistant", Status: "interrupted", Parts: fileOnly, FileCount: 0}, // a file part is visible
		db.Message{Role: "user", Content: "now", Attachments: []db.AttachmentMeta{att("new", "image/png", 3<<20)}},
	)
	caps := provider.Capabilities{Images: true, PDF: true, MaxInlineBytes: 8 << 20}
	out, omitted, err := BuildHistory(msgs, caps, HistoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0].Role != "user" || out[1].Role != "assistant" || out[2].Role != "user" {
		t.Fatalf("shape: %+v", out)
	}
	// 9 MiB > 8 MiB: the oldest attachment becomes a placeholder; history
	// evictions are not reported (no notice on every turn).
	if len(omitted) != 0 || len(out[0].Attachments) != 1 || out[0].Attachments[0].ID != "old2" || !strings.Contains(out[0].Content, "[첨부: old1") {
		t.Fatalf("first message: %+v omitted %+v", out[0], omitted)
	}
	if len(out[2].Attachments) != 1 {
		t.Fatalf("current turn: %+v", out[2])
	}
	// The current turn alone over the budget: an attachment error.
	_, _, err = BuildHistory(hist(db.Message{Role: "user", Attachments: []db.AttachmentMeta{att("huge", "image/png", 9<<20)}}), caps,
		HistoryOptions{})
	if provider.KindOf(err) != provider.KindAttachment {
		t.Fatalf("over budget: %v", err)
	}
	// One file over the model's per-file limit becomes a placeholder (and is
	// reported: it belongs to this turn).
	out, omitted, err = BuildHistory(hist(db.Message{Role: "user", Content: "x", Attachments: []db.AttachmentMeta{att("big", "image/png", 7_500_000), att("ok", "image/png", 10)}}),
		provider.Capabilities{Images: true, MaxFileBytes: 7_000_000}, HistoryOptions{})
	if err != nil || len(omitted) != 1 || omitted[0].Reason != "too_large" || len(out[0].Attachments) != 1 || !strings.Contains(out[0].Content, "너무 커서") {
		t.Fatalf("per-file limit: %v %+v %+v", err, omitted, out)
	}
	// Block count limit.
	caps = provider.Capabilities{Images: true, MaxMediaBlocks: 1}
	out, _, err = BuildHistory(hist(
		db.Message{Role: "user", Attachments: []db.AttachmentMeta{att("a", "image/png", 1)}},
		db.Message{Role: "assistant", Status: "complete", Content: "x"},
		db.Message{Role: "user", Attachments: []db.AttachmentMeta{att("b", "image/png", 1)}},
	), caps, HistoryOptions{})
	if err != nil || len(out[0].Attachments) != 0 || len(out[2].Attachments) != 1 {
		t.Fatalf("blocks: %v %+v", err, out)
	}
}

// A failed answer merges two user messages; the older attachment inside the
// merged last message must still be evictable (review finding).
func TestBuildHistoryMergedLastMessage(t *testing.T) {
	msgs := hist(
		db.Message{Role: "user", Content: "first", Attachments: []db.AttachmentMeta{att("old", "image/png", 6<<20)}},
		db.Message{Role: "assistant", Status: "error", Content: ""},
		db.Message{Role: "user", Content: "second", Attachments: []db.AttachmentMeta{att("new", "image/png", 3<<20)}},
	)
	for _, caps := range []provider.Capabilities{{Images: true, MaxInlineBytes: 8 << 20}, {Images: true, MaxMediaBlocks: 1}} {
		out, _, err := BuildHistory(msgs, caps, HistoryOptions{})
		if err != nil {
			t.Fatalf("%+v: turn refused although the current attachment fits: %v", caps, err)
		}
		if len(out) != 1 || len(out[0].Attachments) != 1 || out[0].Attachments[0].ID != "new" || !strings.Contains(out[0].Content, "[첨부: old") {
			t.Fatalf("%+v: %+v", caps, out)
		}
	}
}

// Protection is per occurrence: the same attachment in an older message is
// still evictable when only the current occurrence fits.
func TestBuildHistorySharedAttachmentOccurrences(t *testing.T) {
	shared := att("shared", "image/png", 6<<20)
	msgs := hist(
		db.Message{Role: "user", Content: "first", Attachments: []db.AttachmentMeta{shared}},
		db.Message{Role: "assistant", Status: "complete", Content: "seen"},
		db.Message{Role: "user", Content: "again", Attachments: []db.AttachmentMeta{shared}},
	)
	out, _, err := BuildHistory(msgs, provider.Capabilities{Images: true, MaxInlineBytes: 8 << 20}, HistoryOptions{})
	if err != nil {
		t.Fatalf("refused although the current occurrence fits: %v", err)
	}
	if len(out[0].Attachments) != 0 || len(out[2].Attachments) != 1 {
		t.Fatalf("%+v", out)
	}
}

// Provider history keeps long answers whole (the 64 KiB cap is for the
// human projection: titles, exports).
func TestHistoryProjectionUncapped(t *testing.T) {
	long := strings.Repeat("가나다라 ", 20000) + "THE END"
	msgs := hist(db.Message{Role: "user", Content: "q"}, db.Message{Role: "assistant", Status: "complete", Content: long},
		db.Message{Role: "user", Content: "more"})
	out, _, err := BuildHistory(msgs, provider.Capabilities{}, HistoryOptions{})
	if err != nil || out[1].Content != long {
		t.Fatalf("history cut: %v %d of %d bytes", err, len(out[1].Content), len(long))
	}
	if got := TextProjection(db.Message{Content: long}); len(got) > projectionMaxBytes {
		t.Fatalf("human projection not capped: %d", len(got))
	}
}

func TestBuildHistoryUnavailableFiles(t *testing.T) {
	msgs := hist(
		db.Message{Role: "user", Content: "a", Attachments: []db.AttachmentMeta{att("gone", "image/png", 1), att("here", "image/png", 1)}},
		db.Message{Role: "assistant", Status: "complete", Content: "x"},
		db.Message{Role: "user", Content: "b"},
	)
	caps := provider.Capabilities{Images: true}
	out, _, err := BuildHistory(msgs, caps, HistoryOptions{Disabled: true})
	if err != nil || len(out[0].Attachments) != 0 || strings.Count(out[0].Content, "사용할 수 없음") != 2 {
		t.Fatalf("disabled: %v %+v", err, out[0])
	}
	out, _, err = BuildHistory(msgs, caps, HistoryOptions{Missing: map[string]bool{"gone": true}})
	if err != nil || len(out[0].Attachments) != 1 || out[0].Attachments[0].ID != "here" || !strings.Contains(out[0].Content, "[첨부: gone (image/png) — 파일을 찾을 수 없음]") {
		t.Fatalf("missing: %v %+v", err, out[0])
	}
}

func TestTextProjection(t *testing.T) {
	m := db.Message{Content: "hello", Attachments: []db.AttachmentMeta{att("r.pdf", "application/pdf", 1)}}
	if got := TextProjection(m); got != "hello\n[첨부: r.pdf]" {
		t.Fatalf("%q", got)
	}
	m = db.Message{Content: "text", Parts: json.RawMessage(`[{"i":0,"type":"thinking","text":"secret"},{"i":1,"type":"text","text":"text"},
		{"i":2,"type":"code","language":"python","code":"print(1)"},{"i":3,"type":"code_result","stdout":"1"},
		{"i":4,"type":"sources","web":[{"url":"https://a.example","title":"A"},{"url":"javascript:x","title":"bad"}]}]`)}
	got := TextProjection(m)
	for _, want := range []string{"text", "```python\nprint(1)\n```", "출력:", "출처:\n- A https://a.example"} {
		if !strings.Contains(got, want) {
			t.Errorf("projection lacks %q: %q", want, got)
		}
	}
	if strings.Contains(got, "secret") || strings.Contains(got, "javascript:") {
		t.Errorf("projection leaks: %q", got)
	}
}

func TestTurnBudget(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventPartStart, Index: 0, Part: &provider.Part{Type: "thinking"}}
		for {
			select {
			case ch <- provider.Event{Type: provider.EventPartDelta, Index: 0, Text: strings.Repeat("t", 1000)}:
			case <-ctx.Done():
				return
			}
		}
	}}
	_, ts := newTestServer(t, store, Options{TurnMaxBytes: 64 << 10}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if e := evs["error"]; e == nil || e["kind"] != KindOutputTooLarge || e["assistant_message"].(map[string]any)["status"] != "error" {
		t.Fatalf("thinking over the turn budget: %v", evs)
	}
}

func TestBuildHistoryAudioVideo(t *testing.T) {
	msgs := hist(db.Message{Role: "user", Attachments: []db.AttachmentMeta{
		att("voice.m4a", "audio/mp4", 100), att("clip.mp4", "video/mp4", 200),
	}})
	out, omitted, err := BuildHistory(msgs, provider.Capabilities{Audio: true, Video: true}, HistoryOptions{})
	if err != nil || len(omitted) != 0 || len(out) != 1 || len(out[0].Attachments) != 2 ||
		out[0].Attachments[0].Kind != provider.AttachAudio || out[0].Attachments[1].Kind != provider.AttachVideo {
		t.Fatalf("native media history: %v %+v %+v", err, omitted, out)
	}
	out, omitted, err = BuildHistory(msgs, provider.Capabilities{Audio: true, Video: true, MaxAudioBytes: 50, MaxVideoBytes: 300}, HistoryOptions{})
	if err != nil || len(omitted) != 1 || omitted[0].Reason != "too_large" ||
		len(out) != 1 || len(out[0].Attachments) != 1 || out[0].Attachments[0].Kind != provider.AttachVideo {
		t.Fatalf("per-kind recording limit: %v %+v %+v", err, omitted, out)
	}
	out, omitted, err = BuildHistory(msgs, provider.Capabilities{Images: true}, HistoryOptions{})
	if err != nil || len(omitted) != 2 || len(out) != 1 || len(out[0].Attachments) != 0 ||
		!strings.Contains(out[0].Content, "voice.m4a") || !strings.Contains(out[0].Content, "clip.mp4") {
		t.Fatalf("unsupported media history: %v %+v %+v", err, omitted, out)
	}
}
