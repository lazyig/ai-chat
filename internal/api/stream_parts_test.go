package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

func partsOf(m map[string]any) []map[string]any {
	var out []map[string]any
	ps, _ := m["parts"].([]any)
	for _, p := range ps {
		out = append(out, p.(map[string]any))
	}
	return out
}

func toolStatus(m map[string]any) string {
	for _, p := range partsOf(m) {
		if p["type"] == "tool_call" {
			s, _ := p["status"].(string)
			return s
		}
	}
	return ""
}

// A tool call still running when a complete answer is cut (max_tokens) is
// stored as incomplete.
func TestRunningToolCallOnMaxTokens(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Index: 0, Text: "Let me search."}
		ch <- provider.Event{Type: provider.EventPartStart, Index: 1, Part: &provider.Part{Type: "tool_call", Status: "running", Extra: json.RawMessage(`{"tool":"web_search"}`)}}
		ch <- provider.Event{Type: provider.EventDone, StopReason: provider.StopMaxTokens}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if m := evs["done"]["assistant_message"].(map[string]any); m["status"] != db.StatusComplete || toolStatus(m) != "incomplete" {
		t.Fatalf("message %v", m)
	}
}

// Re-sending an unchanged sources part costs nothing extra (it used to be
// charged in full each time and tripped output_too_large); a running tool
// call ends incomplete.
func TestReemittedPartChargesDelta(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Index: 0, Text: "Let me search."}
		ch <- provider.Event{Type: provider.EventPartStart, Index: 1, Part: &provider.Part{Type: "tool_call", Status: "running", Extra: json.RawMessage(`{"tool":"web_search"}`)}}
		for i := 0; i < 100; i++ {
			select {
			case ch <- provider.Event{Type: provider.EventPartEnd, Index: 2, Part: &provider.Part{Type: "sources", Extra: json.RawMessage(`{"web":[{"url":"https://a/` + strings.Repeat("x", 1000) + `","title":"A"}]}`)}}:
			case <-ctx.Done():
				return
			}
		}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{TurnMaxBytes: 64 << 10}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if evs["done"] == nil {
		t.Fatalf("false output_too_large: %v", evs["error"])
	}
	if s := toolStatus(evs["done"]["assistant_message"].(map[string]any)); s != "incomplete" {
		t.Fatalf("tool call %q", s)
	}
}

// Oversized part metadata is rejected before it is kept: the stored answer
// does not contain it.
func TestOversizedMetadataNotKept(t *testing.T) {
	store := newFakeStore()
	big := `{"web":[{"url":"https://a/` + strings.Repeat("x", 80<<10) + `","title":"HUGE"}]}`
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Index: 0, Text: "answer"}
		select {
		case ch <- provider.Event{Type: provider.EventPartStart, Index: 1, Part: &provider.Part{Type: "sources", Extra: json.RawMessage(big)}}:
		case <-ctx.Done():
			return
		}
		select {
		case ch <- provider.Event{Type: provider.EventPartEnd, Index: 2, Part: &provider.Part{Type: "sources", Extra: json.RawMessage(big)}}:
		case <-ctx.Done():
		}
	}}
	_, ts := newTestServer(t, store, Options{TurnMaxBytes: 64 << 10}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	e := evs["error"]
	if e == nil || e["kind"] != KindOutputTooLarge {
		t.Fatalf("events %v", evs)
	}
	b, _ := json.Marshal(e["assistant_message"])
	if strings.Contains(string(b), "HUGE") {
		t.Fatal("rejected metadata stored")
	}
}

func TestPrivateFieldNotInGet(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Index: 0, Text: "x"}
		ch <- provider.Event{Type: provider.EventPartEnd, Index: 1, Part: &provider.Part{Type: "sources", Extra: json.RawMessage(`{"web":[],"suggestion_ref":0,"_search_entry_point":"<b>SECRET</b>"}`)}}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if b, _ := json.Marshal(evs); strings.Contains(string(b), "SECRET") {
		t.Fatal("leak in SSE")
	}
	if strings.Contains(getRaw(t, ts.URL+"/api/conversations/"+c.ID), "SECRET") {
		t.Fatal("leak in GET")
	}
}

func TestPauseTooLargeKind(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Index: 0, Text: "partial"}
		ch <- provider.Event{Type: provider.EventDone, StopReason: provider.StopPauseTooLarge}
	}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	e := evs["error"]
	if e == nil || e["kind"] != KindPauseTooLarge {
		t.Fatalf("events %v", evs)
	}
	if m := e["assistant_message"].(map[string]any); m["status"] != db.StatusInterrupted || m["error"] != "pause_too_large" {
		t.Fatalf("saved %v", m)
	}
}

// Codex follow-up: replacing a part's text charges only the difference.
func TestTextReplacementChargesDelta(t *testing.T) {
	store := newFakeStore()
	text := strings.Repeat("y", 40<<10)
	p := &scriptProvider{id: "s", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventPartStart, Index: 0, Part: &provider.Part{Type: "thinking"}}
		ch <- provider.Event{Type: provider.EventPartDelta, Index: 0, Text: text}
		// Final form, slightly longer: charged ~1 byte, not 40 KiB again.
		ch <- provider.Event{Type: provider.EventPartEnd, Index: 0, Part: &provider.Part{Type: "thinking", Text: text + "!"}}
		ch <- provider.Event{Type: provider.EventDelta, Index: 1, Text: "ok"}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{TurnMaxBytes: 64 << 10}, p)
	c := createConv(t, ts.URL, nil)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q"})
	if evs["done"] == nil {
		t.Fatalf("replacement charged in full: %v", evs["error"])
	}
}
