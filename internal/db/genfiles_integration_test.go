//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func genAtt(name string) NewAttachment {
	w := 10
	return NewAttachment{Kind: AttachmentGenerated, ObjectKey: fmt.Sprintf("gen/test/%s-%d", name, time.Now().UnixNano()),
		MimeType: "image/png", Filename: name, SizeBytes: 10, SHA256: "cd", Width: &w, Height: &w}
}

// Generated files (design 3.2): published only while the assistant
// message streams, linked in order with file_count; a file-only answer is
// visible output (complete and kept on regenerate); a failed answer's files
// lose their reference and the GC collects them.
func TestPublishGeneratedFile(t *testing.T) {
	_, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1 := send(t, s, c.ID, "plot")
	a1, err := s.PublishGeneratedFile(ctx, t1.Assistant.ID, genAtt("a.png"))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.PublishGeneratedFile(ctx, t1.Assistant.ID, genAtt("b.png"))
	if err != nil {
		t.Fatal(err)
	}
	// Publishing for a user message or an unknown one fails.
	if _, err := s.PublishGeneratedFile(ctx, t1.User.ID, genAtt("u.png")); !errors.Is(err, ErrNotStreaming) {
		t.Fatalf("user message: %v", err)
	}
	// File-only answer: complete, visible.
	m, restored, err := s.FinishMessage(ctx, t1.Assistant.ID, MessageFinal{Status: StatusComplete, Parts: []byte(`[{"i":0,"type":"file","attachment_id":"` + a1.ID + `"}]`)})
	if err != nil || restored || m.FileCount != 2 {
		t.Fatalf("finish: %+v %v %v", m, restored, err)
	}
	// After the answer ended, publishing is refused.
	if _, err := s.PublishGeneratedFile(ctx, t1.Assistant.ID, genAtt("late.png")); !errors.Is(err, ErrNotStreaming) {
		t.Fatalf("late publish: %v", err)
	}
	ms, _, err := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, "")
	if err != nil || len(ms) != 2 || len(ms[1].Attachments) != 2 || ms[1].Attachments[0].ID != a1.ID || ms[1].Attachments[1].ID != a2.ID {
		t.Fatalf("listed %+v %v", ms, err)
	}
	if ms[1].Attachments[0].Kind != AttachmentGenerated {
		t.Fatalf("kind %q", ms[1].Attachments[0].Kind)
	}
	// History carries the generated files of assistant messages too.
	hist, _ := listHistory(ctx, s.pool, c.ID, nil)
	if len(hist[1].Attachments) != 2 {
		t.Fatalf("history %+v", hist[1])
	}

	// A regenerate whose new answer only has a file keeps it (visible).
	tr, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolve})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishGeneratedFile(ctx, tr.Assistant.ID, genAtt("c.png")); err != nil {
		t.Fatal(err)
	}
	if _, restored, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusInterrupted}); err != nil || restored {
		t.Fatalf("interrupted file-only answer restored: %v %v", restored, err)
	}
	// The replaced answer's files are unreferenced now: the GC collects
	// them (and queues their objects).
	gc := GCParams{UnboundAfter: time.Hour, UploadAfter: time.Hour, GeneratedAfter: 0}
	if n, err := s.CollectGarbage(ctx, gc); err != nil || n != 2 {
		t.Fatalf("gc of replaced files: %d %v", n, err)
	}
	// A regenerate that fails without visible output: restored, its file
	// becomes garbage, the restored answer's file stays.
	tr2, _ := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolve})
	if _, restored, err := s.FinishMessage(ctx, tr2.Assistant.ID, MessageFinal{Status: StatusError, Error: "x"}); err != nil || !restored {
		t.Fatalf("not restored: %v %v", restored, err)
	}
	if n, _ := s.CollectGarbage(ctx, gc); n != 0 {
		t.Fatalf("gc took the restored answer's file: %d", n)
	}
	// Generated files of this conversation may be bound to a new user
	// message ("use as attachment").
	ms, _, _ = s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, "")
	gen := ms[len(ms)-1].Attachments[0].ID
	t3 := send(t, s, c.ID, "look at this", gen)
	if len(t3.User.Attachments) != 1 || t3.User.Attachments[0].ID != gen {
		t.Fatalf("generated file not bound: %+v", t3.User)
	}
}

// The stale sweep (another pod) counts published files as visible output.
func TestStaleRecoveryKeepsFileOnlyAnswer(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1 := send(t, s, c.ID, "q")
	finishOK(t, s, t1.Assistant.ID, "old")
	tr, _ := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolve})
	if _, err := s.PublishGeneratedFile(ctx, tr.Assistant.ID, genAtt("p.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE messages SET updated_at = now() - interval '1 hour' WHERE id = $1", tr.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkStaleStreaming(ctx, time.Minute, c.ID); err != nil {
		t.Fatal(err)
	}
	ms, _, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, "")
	if len(ms) != 2 || ms[1].ID != tr.Assistant.ID || ms[1].Status != StatusInterrupted || ms[1].FileCount != 1 {
		t.Fatalf("file-only answer not kept by the sweep: %+v", ms)
	}
}

// Provider copies of generated files are queued for deletion once nothing
// re-sends them: no raw frames stored, raw pruned past ProviderRawKeep, or
// the attachment deleted (trigger). Binding checks generated files.
func TestGeneratedProviderCopiesAndBinding(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	anth := func(name, id string) NewAttachment {
		n := genAtt(name)
		n.AnthropicFileID, n.AnthropicAccount = id, "acct"
		return n
	}
	queued := func() map[string]bool {
		rows, _ := pool.Query(ctx, "SELECT ref FROM blob_deletions WHERE target = 'anthropic'")
		out := map[string]bool{}
		for rows.Next() {
			var r string
			_ = rows.Scan(&r)
			out[r] = true
		}
		return out
	}
	// No raw frames: queued at once, reference cleared.
	t1 := send(t, s, c.ID, "a")
	a1, err := s.PublishGeneratedFile(ctx, t1.Assistant.ID, anth("a.png", "file_A"))
	if err != nil || a1.AnthropicFileID == nil || *a1.AnthropicFileID != "file_A" {
		t.Fatalf("publish %+v %v", a1, err)
	}
	if got, err := s.AttachmentByObjectKey(ctx, a1.ObjectKey); err != nil || got.ID != a1.ID {
		t.Fatalf("by key %+v %v", got, err)
	}
	if _, err := s.AttachmentByObjectKey(ctx, "gen/none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key %v", err)
	}
	if _, _, err := s.FinishMessage(ctx, t1.Assistant.ID, MessageFinal{Content: "x", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	if !queued()["file_A"] {
		t.Fatal("copy of an answer without raw not queued")
	}
	if st, _ := s.GetAttachment(ctx, OwnerScope(), a1.ID); st.AnthropicFileID != nil {
		t.Fatal("reference not cleared")
	}
	// With raw frames: kept until pruned by newer raw answers.
	t2 := send(t, s, c.ID, "b")
	if _, err := s.PublishGeneratedFile(ctx, t2.Assistant.ID, anth("b.png", "file_B")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FinishMessage(ctx, t2.Assistant.ID, MessageFinal{Content: "x", Status: StatusComplete, ProviderRaw: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if queued()["file_B"] {
		t.Fatal("copy of a re-sendable answer queued")
	}
	for k := 0; k < ProviderRawKeep; k++ {
		tr := send(t, s, c.ID, "c")
		if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "x", Status: StatusComplete, ProviderRaw: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if !queued()["file_B"] {
		t.Fatal("copy not queued after its raw was pruned")
	}
	// Deleting the conversation queues the remaining copies (trigger).
	c2, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t3 := send(t, s, c2.ID, "d")
	if _, err := s.PublishGeneratedFile(ctx, t3.Assistant.ID, anth("d.png", "file_D")); err != nil {
		t.Fatal(err)
	}
	// Binding: a CSV or an image without dimensions / over the limit is refused.
	csv := genAtt("d.csv")
	csv.MimeType, csv.Width, csv.Height = "text/csv", nil, nil
	ac, _ := s.PublishGeneratedFile(ctx, t3.Assistant.ID, csv)
	big := genAtt("big.png")
	big.SizeBytes = 1 << 20
	ab, _ := s.PublishGeneratedFile(ctx, t3.Assistant.ID, big)
	if _, _, err := s.FinishMessage(ctx, t3.Assistant.ID, MessageFinal{Content: "x", Status: StatusComplete, ProviderRaw: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ac.ID, ab.ID} {
		_, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c2.ID, Kind: TurnSend, UserContent: "x", AttachmentIDs: []string{id},
			GeneratedMaxBytes: 1000, StaleAfter: time.Minute, Resolve: resolve})
		if !errors.Is(err, ErrAttachmentNotUsable) {
			t.Fatalf("binding %s: %v", id, err)
		}
	}
	if err := s.DeleteConversation(ctx, OwnerScope(), c2.ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CollectGarbage(ctx, GCParams{UnboundAfter: time.Hour, UploadAfter: time.Hour}); n != 0 {
		t.Logf("gc %d", n)
	}
	if !queued()["file_D"] {
		t.Fatal("copy not queued when the conversation was deleted")
	}
}

// The stale sweep releases the provider copies of a crashed stream's files
// (it stores no raw frames).
func TestStaleRecoveryReleasesProviderCopies(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	tr := send(t, s, c.ID, "q")
	n := genAtt("s.png")
	n.AnthropicFileID, n.AnthropicAccount = "file_S", "acct"
	a, err := s.PublishGeneratedFile(ctx, tr.Assistant.ID, n)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE messages SET updated_at = now() - interval '1 hour' WHERE id = $1", tr.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.MarkStaleStreaming(ctx, time.Minute, c.ID); err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	var queued bool
	_ = pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM blob_deletions WHERE target = 'anthropic' AND ref = 'file_S')").Scan(&queued)
	st, _ := s.GetAttachment(ctx, OwnerScope(), a.ID)
	if !queued || st.AnthropicFileID != nil {
		t.Fatalf("copy queued %v, ref %v", queued, st.AnthropicFileID)
	}
}
