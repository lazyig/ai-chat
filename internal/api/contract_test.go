package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// tickingProvider emits n deltas, one every gap, then done.
func tickingProvider(n int, gap time.Duration) *scriptProvider {
	return &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		for i := 0; i < n; i++ {
			select {
			case ch <- provider.Event{Type: provider.EventDelta, Text: "x"}:
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(gap):
			case <-ctx.Done():
				return
			}
		}
		ch <- provider.Event{Type: provider.EventDone}
	}}
}

// rawSSE reads the whole response and counts delta events and ping comments.
func rawSSE(t *testing.T, r io.Reader) (deltas, pings int, last sseEvent) {
	t.Helper()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var name string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == ": ping":
			pings++
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
			if name == "delta" {
				deltas++
			}
		case strings.HasPrefix(line, "data: "):
			var m map[string]any
			_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m)
			last = sseEvent{name, m}
		}
	}
	return deltas, pings, last
}

// B1: progress saves and heartbeats that hang (unresponsive database) must
// not stall deltas or keep-alives.
func TestBlockedDBDoesNotStallStream(t *testing.T) {
	store := newFakeStore()
	store.blockWrites.Store(true)
	const n = 40
	_, ts := newTestServer(t, store, Options{
		SaveInterval: 5 * time.Millisecond, SaveChars: 1, LeaseRenew: 20 * time.Millisecond,
		DBTimeout: time.Hour, StaleAfter: time.Hour, Heartbeat: 30 * time.Millisecond,
	}, tickingProvider(n, 15*time.Millisecond))
	c := createConv(t, ts.URL, nil)
	start := time.Now()
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	deltas, pings, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if deltas != n || last.name != "done" {
		t.Fatalf("deltas=%d last=%v", deltas, last)
	}
	if pings < 5 {
		t.Fatalf("pings = %d: keep-alives stalled behind the database", pings)
	}
	if store.blocked.Load() == 0 {
		t.Fatal("no write hung: the test did not exercise a blocked database")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("stream took %s", d)
	}
}

// B1: if renewals keep failing, the stream stops (lease_lost) before its
// lease could expire.
func TestUnreachableDBEndsWithLeaseLost(t *testing.T) {
	store := newFakeStore()
	store.blockWrites.Store(true)
	cancelled := make(chan struct{})
	_, ts := newTestServer(t, store, Options{
		SaveInterval: 10 * time.Millisecond, LeaseRenew: 40 * time.Millisecond, StaleAfter: 400 * time.Millisecond,
	}, blockingProvider(cancelled))
	c := createConv(t, ts.URL, nil)
	start := time.Now()
	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	defer cancel()
	defer resp.Body.Close()
	ev := waitEvent(t, evs, "error")
	if ev.data["kind"] != KindLeaseLost {
		t.Fatalf("error event = %v", ev.data)
	}
	if d := time.Since(start); d >= 400*time.Millisecond {
		t.Fatalf("gave up after %s, not before the lease expired", d)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("provider not cancelled")
	}
}

func TestStaleExpectedIDReturns409(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] q"})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	user, asst := msgs[0], msgs[1]
	base := ts.URL + "/api/conversations/" + c.ID
	for path, body := range map[string]map[string]any{
		"/regenerate": {"expected_last_message_id": user.ID},
		"/edit":       {"message_id": user.ID, "content": "x", "expected_last_message_id": user.ID},
		"/messages":   {"content": "x", "expected_last_message_id": ""},
	} {
		code, eb := errorBodyOf(t, "POST", base+path, body)
		if code != http.StatusConflict || eb.Code != CodeStale || eb.Error == "" {
			t.Fatalf("%s: %d %+v", path, code, eb)
		}
	}
	if got, _ := store.ListMessages(context.Background(), c.ID); len(got) != 2 {
		t.Fatalf("stale request changed the conversation: %d messages", len(got))
	}
	if code, eb := errorBodyOf(t, "POST", base+"/regenerate", map[string]any{"expected_last_message_id": "nope"}); code != 400 || eb.Code != CodeBadRequest {
		t.Fatalf("invalid expected id: %d %+v", code, eb)
	}
	resp = postStream(t, context.Background(), base+"/regenerate", map[string]any{"expected_last_message_id": asst.ID})
	_, _, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || last.name != "done" {
		t.Fatalf("matching expected id: %d %v", resp.StatusCode, last)
	}
}

func TestSizeLimits(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{ConversationMaxBytes: 100})
	c := createConv(t, ts.URL, nil)
	base := ts.URL + "/api/conversations/" + c.ID
	code, eb := errorBodyOf(t, "POST", base+"/messages", map[string]any{"content": strings.Repeat("y", 101)})
	if code != http.StatusRequestEntityTooLarge || eb.Code != CodeConversationTooLarge {
		t.Fatalf("conversation cap: %d %+v", code, eb)
	}
	if msgs, _ := store.ListMessages(context.Background(), c.ID); len(msgs) != 0 {
		t.Fatal("refused message was stored")
	}
	code, eb = errorBodyOf(t, "POST", base+"/messages", map[string]any{"content": strings.Repeat("가", maxMessageRunes+1)})
	if code != http.StatusRequestEntityTooLarge || eb.Code != CodeMessageTooLarge {
		t.Fatalf("message cap: %d %+v", code, eb)
	}
	// The body limit admits a maximal message of 4-byte runes.
	big := strings.Repeat("😀", maxMessageRunes)
	code, eb = errorBodyOf(t, "POST", base+"/messages", map[string]any{"content": big})
	if code != http.StatusRequestEntityTooLarge || eb.Code != CodeConversationTooLarge {
		t.Fatalf("max message: %d %+v (want it to pass the body limit)", code, eb)
	}
}

func TestAdmissionLimit(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{MaxConcurrentStreams: 1}, blockingProvider(nil))
	a, b := createConv(t, ts.URL, nil), createConv(t, ts.URL, nil)
	resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+a.ID+"/messages", map[string]any{"content": "go"})
	defer resp.Body.Close()
	waitEvent(t, evs, "delta")
	code, eb := errorBodyOf(t, "POST", ts.URL+"/api/conversations/"+b.ID+"/messages", map[string]any{"content": "x"})
	if code != http.StatusTooManyRequests || eb.Code != CodeBusy {
		t.Fatalf("second stream: %d %+v", code, eb)
	}
	if code := doJSON(t, "POST", ts.URL+"/api/conversations/"+a.ID+"/stop", nil, nil); code != http.StatusOK {
		t.Fatalf("stop: %d", code)
	}
	cancel()
	drain(evs)
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp2 := postStream(t, context.Background(), ts.URL+"/api/conversations/"+b.ID+"/messages", map[string]any{"content": "x"})
		resp2.Body.Close()
		if resp2.StatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot not released: %d", resp2.StatusCode)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOutputByteCap(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		for _, w := range []string{"hello ", "wörld ", "and more"} {
			select {
			case ch <- provider.Event{Type: provider.EventDelta, Text: w}:
			case <-ctx.Done():
				return
			}
		}
		<-ctx.Done()
	}}
	_, ts := newTestServer(t, store, Options{MaxOutputBytes: 8}, p)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	_, _, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if last.name != "error" || last.data["kind"] != KindOutputTooLarge {
		t.Fatalf("last event = %v", last)
	}
	m := last.data["assistant_message"].(map[string]any)
	// "hello w" + "ö" would be 9 bytes: the cut never splits a rune.
	if m["status"] != db.StatusComplete || m["content"] != "hello w" || m["error"] != NoticeOutputTooLarge {
		t.Fatalf("saved = %v", m)
	}
}

func TestUpstreamIdleTimeout(t *testing.T) {
	store := newFakeStore()
	silent := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "partial"}
		<-ctx.Done()
	}}
	// Thinking: no events, but the adapter reports activity.
	thinking := &scriptProvider{id: "t", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		for i := 0; i < 15; i++ {
			provider.NoteActivity(ctx)
			time.Sleep(20 * time.Millisecond)
		}
		ch <- provider.Event{Type: provider.EventDelta, Text: "answer"}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{UpstreamIdleTimeout: 120 * time.Millisecond}, silent, thinking)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go", "provider": "s", "model": "m1"})
	_, _, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if last.name != "error" || last.data["kind"] != KindTimeout {
		t.Fatalf("silent provider: %v", last)
	}
	resp = postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go", "provider": "t", "model": "m1"})
	_, _, last = rawSSE(t, resp.Body)
	resp.Body.Close()
	if last.name != "done" {
		t.Fatalf("thinking provider (activity reported): %v", last)
	}
}

func TestGenerationTimeout(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{GenerationTimeout: 150 * time.Millisecond}, tickingProvider(1000, 10*time.Millisecond))
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	_, _, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if last.name != "error" || last.data["kind"] != KindTimeout {
		t.Fatalf("last = %v", last)
	}
}

// C6/B2 through the API: a failed regenerate or edit restores the replaced
// messages; the replacement never shows up while it is replaced.
func TestFailedReplacementRestores(t *testing.T) {
	store := newFakeStore()
	var mode atomic.Int32 // 0 answer, 1 overloaded, 2 context too long
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		switch mode.Load() {
		case 1:
			ch <- provider.Event{Type: provider.EventError, Err: provider.NewError(provider.KindOverloaded, "S", 503, "overloaded")}
			return
		case 2:
			ch <- provider.Event{Type: provider.EventError, Err: provider.NewError(provider.KindContextTooLong, "S", 400, provider.ContextTooLongDetail)}
			return
		}
		ch <- provider.Event{Type: provider.EventDelta, Text: "answer to " + req.Messages[len(req.Messages)-1].Content}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	base := ts.URL + "/api/conversations/" + c.ID
	post := func(path string, body any) sseEvent {
		resp := postStream(t, context.Background(), base+path, body)
		defer resp.Body.Close()
		_, _, last := rawSSE(t, resp.Body)
		return last
	}
	post("/messages", map[string]any{"content": "q"})
	var before convResponse
	doJSON(t, "GET", base, nil, &before)

	mode.Store(1)
	ev := post("/regenerate", map[string]any{})
	if ev.name != "error" || ev.data["kind"] != provider.KindOverloaded || ev.data["restored"] != true {
		t.Fatalf("regenerate: %v", ev)
	}
	ev = post("/edit", map[string]any{"message_id": before.Messages[0].ID, "content": "q2"})
	if ev.name != "error" || ev.data["restored"] != true {
		t.Fatalf("edit: %v", ev)
	}
	var after convResponse
	doJSON(t, "GET", base, nil, &after)
	if len(after.Messages) != 2 || after.Messages[0].ID != before.Messages[0].ID || after.Messages[1].ID != before.Messages[1].ID ||
		after.Messages[1].Content != "answer to q" {
		t.Fatalf("not restored: %+v", after.Messages)
	}
	// A send that fails keeps its user message and error row (context too long).
	mode.Store(2)
	ev = post("/messages", map[string]any{"content": "more"})
	if ev.data["kind"] != provider.KindContextTooLong || ev.data["restored"] != false {
		t.Fatalf("context too long: %v", ev)
	}
	doJSON(t, "GET", base, nil, &after)
	if len(after.Messages) != 4 || after.Messages[2].Content != "more" || after.Messages[3].Status != db.StatusError ||
		after.Messages[3].ErrorKind != provider.KindContextTooLong {
		t.Fatalf("after failed send: %+v", after.Messages)
	}
}

func TestMessagePagination(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	c := createConv(t, ts.URL, map[string]any{"system_prompt": "sys"})
	var ids []string
	for i := 0; i < 5; i++ {
		ids = append(ids, store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleUser, Content: string(rune('a' + i))}).ID)
	}
	base := ts.URL + "/api/conversations/" + c.ID
	var page convResponse
	if code := doJSON(t, "GET", base+"?limit=2", nil, &page); code != 200 || len(page.Messages) != 2 || page.Messages[0].ID != ids[3] ||
		page.Messages[1].ID != ids[4] || !page.HasMoreBefore || page.Conversation.SystemPrompt != "sys" {
		t.Fatalf("latest page: %d %+v", code, page)
	}
	page = convResponse{}
	if doJSON(t, "GET", base+"?limit=2&before="+ids[3], nil, &page); len(page.Messages) != 2 || page.Messages[0].ID != ids[1] || !page.HasMoreBefore {
		t.Fatalf("page 2: %+v", page)
	}
	page = convResponse{}
	if doJSON(t, "GET", base+"?limit=2&before="+ids[1], nil, &page); len(page.Messages) != 1 || page.HasMoreBefore {
		t.Fatalf("page 3: %+v", page)
	}
	page = convResponse{}
	if doJSON(t, "GET", base, nil, &page); len(page.Messages) != 5 || page.HasMoreBefore {
		t.Fatalf("default page: %+v", page)
	}
	for _, q := range []string{"?limit=0", "?limit=x", "?before=nope", "?before=00000000-0000-0000-0000-000000000000"} {
		if code, eb := errorBodyOf(t, "GET", base+q, nil); code != 400 || eb.Code != CodeBadRequest {
			t.Fatalf("%s: %d %+v", q, code, eb)
		}
	}
}

func TestListIsLightweightProjection(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	createConv(t, ts.URL, map[string]any{"system_prompt": "long secret prompt"})
	resp, err := http.Get(ts.URL + "/api/conversations")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if bytes.Contains(b, []byte("system_prompt")) || !bytes.Contains(b, []byte(`"title"`)) {
		t.Fatalf("list body: %s", b)
	}
}

func TestErrorBodiesHaveCodes(t *testing.T) {
	store := newFakeStore()
	srv, _ := newTestServer(t, store, Options{})
	mux := http.NewServeMux()
	srv.Register(mux)
	ts := httptest.NewServer(RequireSameOrigin(mux))
	defer ts.Close()
	cases := []struct {
		method, path, ctype, code string
		status                    int
	}{
		{"GET", "/api/nope", "", CodeNotFound, 404},
		{"GET", "/api/conversations/00000000-0000-0000-0000-000000000000", "", CodeNotFound, 404},
		{"POST", "/api/conversations", "text/plain", CodeUnsupportedMediaType, 415},
		{"POST", "/api/conversations", "application/json", CodeBadRequest, 400},
	}
	for _, tc := range cases {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader("{bad"))
		if tc.ctype != "" {
			req.Header.Set("Content-Type", tc.ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var eb errorBody
		_ = json.NewDecoder(resp.Body).Decode(&eb)
		resp.Body.Close()
		if resp.StatusCode != tc.status || eb.Code != tc.code || eb.Error == "" {
			t.Errorf("%s %s: %d %+v", tc.method, tc.path, resp.StatusCode, eb)
		}
	}
}

func TestRequestIDHeaderAndLogs(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	defer slog.SetDefault(prev)
	slog.SetDefault(slog.New(LogHandler{slog.NewJSONHandler(&buf, nil)}))

	h := LogRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.WarnContext(r.Context(), "inner")
		w.WriteHeader(204)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	id := rec.Header().Get("X-Request-Id")
	if len(id) != 16 {
		t.Fatalf("X-Request-Id = %q", id)
	}
	var n int
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		_ = json.Unmarshal([]byte(line), &m)
		if m["request_id"] != id {
			t.Fatalf("log line without request id: %s", line)
		}
		n++
	}
	if n != 2 {
		t.Fatalf("log lines = %d:\n%s", n, buf.String())
	}
}

// The JSON body read deadline must be cleared after decoding: a stream
// that outlives it keeps going.
func TestBodyReadDeadlineIsCleared(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{BodyReadTimeout: 50 * time.Millisecond}, tickingProvider(20, 15*time.Millisecond))
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	deltas, _, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if last.name != "done" || deltas != 20 {
		t.Fatalf("deltas=%d last=%v", deltas, last)
	}
}

// The row is taken over (sweep) just before the provider finishes: the
// loop sees "done" first, finalization gets ErrNotStreaming. That is a lost
// lease, and the client learns whether the old answer came back.
func TestLeaseLostRacingCompletion(t *testing.T) {
	store := newFakeStore()
	proceed := make(chan struct{})
	var step atomic.Int32
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		if step.Add(1) == 1 {
			ch <- provider.Event{Type: provider.EventDelta, Text: "first answer"}
			ch <- provider.Event{Type: provider.EventDone}
			return
		}
		<-proceed
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{SaveInterval: time.Hour, SaveChars: 1 << 30, LeaseRenew: time.Hour}, p)
	c := createConv(t, ts.URL, nil)
	base := ts.URL + "/api/conversations/" + c.ID
	resp := postStream(t, context.Background(), base+"/messages", map[string]any{"content": "q"})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	resp2, cancel, evs := startStream(t, base+"/regenerate", map[string]any{})
	defer cancel()
	defer resp2.Body.Close()
	asst := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
	store.expire(asst) // no output yet: the sweep restores the first answer
	close(proceed)
	ev := waitEvent(t, evs, "error")
	if ev.data["kind"] != KindLeaseLost || ev.data["restored"] != true {
		t.Fatalf("error event = %v", ev.data)
	}
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	if len(msgs) != 2 || msgs[1].Content != "first answer" {
		t.Fatalf("messages = %+v", msgs)
	}
}

// The idle timeout is armed by the first upstream activity: a model that
// thinks silently before its first chunk is not cut off.
func TestIdleTimeoutArmsOnFirstActivity(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		time.Sleep(300 * time.Millisecond)
		ch <- provider.Event{Type: provider.EventDelta, Text: "late"}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{UpstreamIdleTimeout: 80 * time.Millisecond}, p)
	c := createConv(t, ts.URL, nil)
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
	_, _, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if last.name != "done" {
		t.Fatalf("last = %v", last)
	}
}

// A complete JSON object followed by a withheld remainder of the declared
// body is rejected within the body deadline and frees its admission slot;
// trailing data is rejected too.
func TestWithheldBodyRemainder(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{MaxConcurrentStreams: 1, BodyReadTimeout: 150 * time.Millisecond})
	c := createConv(t, ts.URL, nil)

	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"content":"[short] hi"}`
	fmt.Fprintf(conn, "POST /api/conversations/%s/messages HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		c.ID, len(body)+100, body)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(status, " 400 ") {
		t.Fatalf("status line %q, %v", status, err)
	}
	// The slot is free: a normal send works.
	resp := postStream(t, context.Background(), ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] ok"})
	_, _, last := rawSSE(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || last.name != "done" {
		t.Fatalf("after withheld body: %d %v", resp.StatusCode, last)
	}

	req, _ := http.NewRequest("POST", ts.URL+"/api/conversations/"+c.ID+"/messages", strings.NewReader(`{"content":"x"} {"content":"y"}`))
	req.Header.Set("Content-Type", "application/json")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var eb errorBody
	_ = json.NewDecoder(r2.Body).Decode(&eb)
	r2.Body.Close()
	if r2.StatusCode != 400 || eb.Code != CodeBadRequest {
		t.Fatalf("trailing data: %d %+v", r2.StatusCode, eb)
	}
}
