package api

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/mock"
)

// titleProvider answers every request with reply (or fails with err) and
// records the requests.
func titleProvider(reply string, err error, calls *atomic.Int32, last *atomic.Value) *scriptProvider {
	return &scriptProvider{id: "t", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		calls.Add(1)
		last.Store(req)
		if err != nil {
			ch <- provider.Event{Type: provider.EventError, Err: err}
			return
		}
		ch <- provider.Event{Type: provider.EventDelta, Text: reply}
		ch <- provider.Event{Type: provider.EventDone}
	}}
}

func TestAutoTitle(t *testing.T) {
	store := newFakeStore()
	var calls atomic.Int32
	var last atomic.Value
	tp := titleProvider("**\"파이썬 리스트 정렬 방법.\"**\nextra line", nil, &calls, &last)
	s, ts := newTestServer(t, store, Options{TitleModel: "t:m1"}, &mock.Provider{}, tp)
	c := createConv(t, ts.URL, nil)

	code, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] 파이썬에서 리스트를 정렬하려면?"})
	if code != 200 || evs["done"] == nil || evs["done"]["title_pending"] != true {
		t.Fatalf("done = %v (code %d)", evs["done"], code)
	}
	waitFor(t, "auto title", func() bool { return store.conv(c.ID).TitleSet })
	if got := store.conv(c.ID).Title; got != "파이썬 리스트 정렬 방법" {
		t.Fatalf("title = %q", got)
	}
	req := last.Load().(provider.Request)
	if req.Model != "m1" || !strings.Contains(req.System, "Korean") || len(req.Messages) != 1 ||
		!strings.Contains(req.Messages[0].Content, "파이썬에서 리스트를") {
		t.Fatalf("title request = %+v", req)
	}

	// Title is set now: later turns don't start another job.
	_, evs = streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] more"})
	if evs["done"]["title_pending"] != false || calls.Load() != 1 {
		t.Fatalf("second turn: pending=%v calls=%d", evs["done"]["title_pending"], calls.Load())
	}
	if err := s.WaitStreams(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAutoTitleRespectsUserTitle(t *testing.T) {
	store := newFakeStore()
	var calls atomic.Int32
	var last atomic.Value
	tp := titleProvider("Generated", nil, &calls, &last)
	_, ts := newTestServer(t, store, Options{TitleModel: "t:m1"}, &mock.Provider{}, tp)

	// Created with a title: no job at all.
	c := createConv(t, ts.URL, map[string]any{"title": "Mine"})
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] hi"})
	if evs["done"]["title_pending"] != false || calls.Load() != 0 || store.conv(c.ID).Title != "Mine" {
		t.Fatalf("user title: pending=%v calls=%d title=%q", evs["done"]["title_pending"], calls.Load(), store.conv(c.ID).Title)
	}

	// Renamed while the job runs: the conditional update loses.
	block := make(chan struct{})
	slow := &scriptProvider{id: "t", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		<-block
		ch <- provider.Event{Type: provider.EventDelta, Text: "Late title"}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	store2 := newFakeStore()
	s2, ts2 := newTestServer(t, store2, Options{TitleModel: "t:m1"}, &mock.Provider{}, slow)
	c2 := createConv(t, ts2.URL, nil)
	_, evs = streamTurn(t, ts2.URL+"/api/conversations/"+c2.ID+"/messages", map[string]any{"content": "[short] hello"})
	if evs["done"]["title_pending"] != true {
		t.Fatal("job not started")
	}
	doJSON(t, "PATCH", ts2.URL+"/api/conversations/"+c2.ID, map[string]any{"title": "Renamed"}, nil)
	close(block)
	if err := s2.WaitStreams(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store2.conv(c2.ID).Title; got != "Renamed" {
		t.Fatalf("user rename overwritten: %q", got)
	}
}

func TestAutoTitleFailureKeepsProvisional(t *testing.T) {
	store := newFakeStore()
	var calls atomic.Int32
	var last atomic.Value
	tp := titleProvider("", errors.New("quota"), &calls, &last)
	s, ts := newTestServer(t, store, Options{TitleModel: "t:m1"}, &mock.Provider{}, tp)
	c := createConv(t, ts.URL, nil)
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] provisional please"})
	if err := s.WaitStreams(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cv := store.conv(c.ID); cv.Title != "[short] provisional please" || cv.TitleSet {
		t.Fatalf("after failure: %+v", cv)
	}
	// The next completed turn tries again.
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] again"})
	if evs["done"]["title_pending"] != true {
		t.Fatal("no retry on the next turn")
	}

	// Disabled / unknown title model: nothing pending.
	for _, tm := range []string{"off", "nope:m"} {
		st := newFakeStore()
		_, ts := newTestServer(t, st, Options{TitleModel: tm}, &mock.Provider{}, tp)
		c := createConv(t, ts.URL, nil)
		_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "[short] x"})
		if evs["done"]["title_pending"] != false {
			t.Fatalf("%s: title_pending", tm)
		}
	}
}

func TestAutoTitleModelChoice(t *testing.T) {
	mk := func(id string, models ...string) provider.Provider {
		ms := make([]provider.Model, len(models))
		for i, m := range models {
			ms[i] = provider.Model{ID: m}
		}
		return &staticProvider{id: id, models: ms}
	}
	cases := []struct {
		ps       []provider.Provider
		wantP    string
		wantM    string
		wantNone bool
	}{
		{[]provider.Provider{mk("anthropic", "claude-opus-5-5", "claude-haiku-5-5"), mk("google-aistudio", "gemini-3.8-flash", "gemini-3.5-flash-lite", "gemini-3.9-flash-lite-preview")}, "google-aistudio", "gemini-3.5-flash-lite", false},
		{[]provider.Provider{mk("anthropic", "claude-opus-5-5", "claude-haiku-5-5", "claude-haiku-4-5")}, "anthropic", "claude-haiku-5-5", false},
		{[]provider.Provider{mk("google-agent-platform", "gemini-3.8-pro", "gemini-3.8-flash")}, "google-agent-platform", "gemini-3.8-flash", false},
		{[]provider.Provider{mk("mock", "mock-fast"), mk("openai-compat-ollama", "llama-flash-lite")}, "", "", true},
	}
	for i, tc := range cases {
		p, m, ok := autoTitleModel(provider.NewRegistry(tc.ps...))
		if tc.wantNone {
			if ok {
				t.Errorf("#%d: got %s/%s, want none", i, p.ID(), m)
			}
			continue
		}
		if !ok || p.ID() != tc.wantP || m != tc.wantM {
			t.Errorf("#%d: got %v/%s", i, ok, m)
		}
	}
}

func TestCleanTitle(t *testing.T) {
	cases := map[string]string{
		"  \"Hello World.\"  ":                          "Hello World",
		"Title: Sorting lists in Python!":               "Sorting lists in Python",
		"제목: 「서울 여행 계획」":                                "서울 여행 계획",
		"## **Go generics**\nsecond":                    "Go generics",
		"\n\n`code`?":                                   "code",
		"A very long title that goes on and on forever": "A very long title that goes",
		"가나다라마바사아자차카타파하가나다라마바사아자차카타파하가나다라마바사": "가나다라마바사아자차카타파하가나다라마바사아자차카타파하가나",
		"...": "",
	}
	for in, want := range cases {
		if got := cleanTitle(in); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// A title job based on the first message's old text must not win after the
// message was edited, even if the provisional title (a prefix) is unchanged.
func TestAutoTitleDroppedAfterFirstMessageEdit(t *testing.T) {
	store := newFakeStore()
	block := make(chan struct{})
	tp := &scriptProvider{id: "t", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		<-block
		title := "New topic"
		if strings.Contains(req.Messages[0].Content, "old ending") {
			title = "Old topic"
		}
		ch <- provider.Event{Type: provider.EventDelta, Text: title}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	s, ts := newTestServer(t, store, Options{TitleModel: "t:m1"}, &mock.Provider{}, tp)
	c := createConv(t, ts.URL, nil)
	base := ts.URL + "/api/conversations/" + c.ID
	long := "[short] " + strings.Repeat("same prefix ", 8)
	streamTurn(t, base+"/messages", map[string]any{"content": long + "old ending"})
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	prov := store.conv(c.ID).Title
	_, evs := streamTurn(t, base+"/edit", map[string]any{"message_id": msgs[0].ID, "content": long + "new ending"})
	if evs["done"] == nil || store.conv(c.ID).Title != prov {
		t.Fatalf("edit: %v, title %q", evs, store.conv(c.ID).Title)
	}
	close(block)
	if err := s.WaitStreams(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store.conv(c.ID).Title; got != "New topic" {
		t.Fatalf("title = %q", got)
	}
}

func TestTitleFrom(t *testing.T) {
	if got := titleFrom("  hello\n\n world  "); got != "hello world" {
		t.Fatal(got)
	}
	long := strings.Repeat("가", 100)
	if got := titleFrom(long); got != strings.Repeat("가", 60)+"…" {
		t.Fatal(got)
	}
}
