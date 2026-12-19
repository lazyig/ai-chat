package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

func TestEditResend(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	c := createConv(t, ts.URL, nil)
	base := ts.URL + "/api/conversations/" + c.ID
	streamTurn(t, base+"/messages", map[string]any{"content": "[short] first"})
	_, evs := streamTurn(t, base+"/messages", map[string]any{"content": "[short] second"})
	msgs, _ := store.ListMessages(context.Background(), c.ID)
	if len(msgs) != 4 || evs["done"] == nil {
		t.Fatalf("setup: %d messages", len(msgs))
	}
	firstUser, lastUser := msgs[0].ID, msgs[2].ID

	// Only the last user message can be edited.
	if code, _ := streamTurn(t, base+"/edit", map[string]any{"message_id": firstUser, "content": "x"}); code != http.StatusConflict {
		t.Fatalf("edit non-last: %d", code)
	}
	if code, _ := streamTurn(t, base+"/edit", map[string]any{"message_id": "bad", "content": "x"}); code != http.StatusBadRequest {
		t.Fatalf("bad id: %d", code)
	}
	if code, _ := streamTurn(t, base+"/edit", map[string]any{"message_id": lastUser, "content": "  "}); code != http.StatusBadRequest {
		t.Fatalf("empty content: %d", code)
	}

	code, evs := streamTurn(t, base+"/edit", map[string]any{"message_id": strings.ToUpper(lastUser), "content": "[short] second, edited"})
	if code != 200 || evs["done"] == nil {
		t.Fatalf("edit: %d %v", code, evs)
	}
	msgs, _ = store.ListMessages(context.Background(), c.ID)
	if len(msgs) != 4 || msgs[2].Content != "[short] second, edited" || msgs[2].ID == lastUser ||
		*msgs[2].ParentID != msgs[1].ID || msgs[3].Status != db.StatusComplete || *msgs[3].ParentID != msgs[2].ID {
		t.Fatalf("after edit: %+v", msgs)
	}
	// The title (provisional, from the first message) is unchanged by
	// editing a later message.
	if got := store.conv(c.ID).Title; got != "[short] first" {
		t.Fatalf("title = %q", got)
	}

	// Editing the only user message refreshes the provisional title.
	c2 := createConv(t, ts.URL, nil)
	streamTurn(t, ts.URL+"/api/conversations/"+c2.ID+"/messages", map[string]any{"content": "[short] typo"})
	m2, _ := store.ListMessages(context.Background(), c2.ID)
	streamTurn(t, ts.URL+"/api/conversations/"+c2.ID+"/edit", map[string]any{"message_id": m2[0].ID, "content": "[short] fixed"})
	if got := store.conv(c2.ID).Title; got != "[short] fixed" {
		t.Fatalf("provisional title after edit = %q", got)
	}
}

func TestEditWhileStreamingIsBusy(t *testing.T) {
	store := newFakeStore()
	release := make(chan struct{})
	p := &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "x"}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		ch <- provider.Event{Type: provider.EventDone}
	}}
	_, ts := newTestServer(t, store, Options{LocalWait: 10 * time.Millisecond}, p)
	c := createConv(t, ts.URL, nil)
	base := ts.URL + "/api/conversations/" + c.ID
	resp := postStream(t, context.Background(), base+"/messages", map[string]any{"content": "q"})
	defer resp.Body.Close()
	var userID string
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		if ev.name == "message" {
			userID = ev.data["user_message"].(map[string]any)["id"].(string)
		}
		return ev.name != "delta"
	})
	if code, _ := streamTurn(t, base+"/edit", map[string]any{"message_id": userID, "content": "new"}); code != http.StatusConflict {
		t.Fatalf("edit while streaming: %d", code)
	}
	close(release)
}
