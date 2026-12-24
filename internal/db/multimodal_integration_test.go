//go:build integration

package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func setupMM(t *testing.T) (*pgxpool.Pool, *Store) {
	t.Helper()
	pool, s := setup(t)
	ctx := context.Background()
	for _, q := range []string{"TRUNCATE attachments CASCADE", "TRUNCATE blob_deletions", "UPDATE storage_usage SET bytes = 0"} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return pool, s
}

func newAtt(t *testing.T, s *Store, conv, name string, size int64) AttachmentMeta {
	t.Helper()
	a, err := s.CreateAttachment(context.Background(), OwnerScope(), NewAttachment{ConversationID: conv, Kind: AttachmentUpload,
		ObjectKey: "att/test/" + name + fmt.Sprint(time.Now().UnixNano()), MimeType: "image/png", Filename: name, SizeBytes: size, SHA256: "ab"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func resolve(Conversation) (string, string, error) { return "mock", "m", nil }

func send(t *testing.T, s *Store, conv, text string, ids ...string) Turn {
	t.Helper()
	tr, err := s.StartTurn(context.Background(), StartTurnParams{Scope: OwnerScope(), ConversationID: conv, Kind: TurnSend, UserContent: text,
		ProvisionalTitle: titleOf(text), AttachmentIDs: ids, StaleAfter: time.Minute, Resolve: resolve})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func titleOf(s string) string {
	if len(s) > 20 {
		return s[:20]
	}
	return s
}

func finishOK(t *testing.T, s *Store, id, text string) {
	t.Helper()
	if _, _, err := s.FinishMessage(context.Background(), id, MessageFinal{Content: text, Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsAndParts(t *testing.T) {
	_, s := setupMM(t)
	ctx := context.Background()
	c, err := s.CreateConversation(ctx, OwnerScope(), Conversation{Settings: json.RawMessage(`{"effort":"low"}`)})
	if err != nil || string(c.Settings) != `{"effort": "low"}` {
		t.Fatalf("create: %s %v", c.Settings, err)
	}
	c, err = s.UpdateConversation(ctx, OwnerScope(), c.ID, ConversationPatch{Settings: json.RawMessage(`{"show_thinking":true}`)})
	var set map[string]any
	_ = json.Unmarshal(c.Settings, &set)
	if err != nil || set["effort"] != "low" || set["show_thinking"] != true {
		t.Fatalf("merge: %s %v", c.Settings, err)
	}
	// Settings sent with a turn merge in its transaction.
	trS, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: "s", StaleAfter: time.Minute,
		Resolve: resolve, Settings: json.RawMessage(`{"effort":"high"}`)})
	if err != nil || !strings.Contains(string(trS.Conversation.Settings), `"effort": "high"`) || !strings.Contains(string(trS.Conversation.Settings), "show_thinking") {
		t.Fatalf("turn settings: %s %v", trS.Conversation.Settings, err)
	}
	finishOK(t, s, trS.Assistant.ID, "ok")
	plain, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	if string(plain.Settings) != "{}" {
		t.Fatalf("default settings %s", plain.Settings)
	}
	tr := send(t, s, c.ID, "q")
	parts := []byte(`[{"i":0,"type":"thinking","text":"hm"},{"i":1,"type":"text","text":"a"}]`)
	if ok, err := s.SaveMessageProgress(ctx, tr.Assistant.ID, "a", parts); err != nil || !ok {
		t.Fatal(err)
	}
	m, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete, Parts: parts, ProviderRaw: []byte(`{"v":1, "x":1.50}`)})
	if err != nil || len(ParseParts(m.Parts)) != 2 {
		t.Fatalf("finish: %s %v", m.Parts, err)
	}
	// provider_raw keeps its exact bytes (text column) and is only read for
	// the history.
	tr2 := send(t, s, c.ID, "q2")
	h := tr2.History[3] // after the settings turn (s, ok) and q
	if string(h.ProviderRaw) != `{"v":1, "x":1.50}` || len(ParseParts(h.Parts)) != 2 {
		t.Fatalf("history row: raw=%q parts=%s", h.ProviderRaw, h.Parts)
	}
	// Server-only part fields (Search Suggestions HTML) are stored, readable
	// through GetMessageParts, and never in the API JSON.
	finishOK(t, s, tr2.Assistant.ID, "ok2")
	tr3 := send(t, s, c.ID, "q3")
	sp := []byte(`[{"i":0,"type":"text","text":"g"},{"i":1,"type":"sources","web":[],"suggestion_ref":0,"_search_entry_point":"<div>chips</div>"}]`)
	if _, _, err := s.FinishMessage(ctx, tr3.Assistant.ID, MessageFinal{Content: "g", Status: StatusComplete, Parts: sp}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetMessageParts(ctx, OwnerScope(), tr3.Assistant.ID); err != nil || !strings.Contains(string(got), "chips") {
		t.Fatalf("GetMessageParts: %s %v", got, err)
	}
	if _, err := s.GetMessageParts(ctx, OwnerScope(), "00000000-0000-0000-0000-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing message: %v", err)
	}
	all, _, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 50, "")
	if b, _ := json.Marshal(all); strings.Contains(string(b), "chips") || !strings.Contains(string(b), `"suggestion_ref":0`) {
		t.Fatalf("server-only field in API JSON: %s", b)
	}
	ms, _, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, "")
	if b, _ := json.Marshal(ms[1]); strings.Contains(string(b), "1.50") {
		t.Fatal("provider_raw leaked into the API row")
	}
}

// TestVisibleOutputMatrix: a replacement succeeds exactly when the new
// answer is complete, or interrupted with visible output (text, code or a
// stored file); thinking alone is not visible.
func TestVisibleOutputMatrix(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	thinking := []byte(`[{"i":0,"type":"thinking","text":"hm"}]`)
	type final struct {
		name      string
		f         MessageFinal
		fileCount int
		keep      bool
	}
	finals := []final{
		{"file-only complete", MessageFinal{Status: StatusComplete}, 1, true},
		{"file-only interrupted", MessageFinal{Status: StatusInterrupted}, 1, true},
		{"code-only interrupted", MessageFinal{Status: StatusInterrupted, Parts: []byte(`[{"i":0,"type":"code","code":"x"}]`)}, 0, true},
		{"thinking-only interrupted", MessageFinal{Status: StatusInterrupted, Parts: thinking}, 0, false},
		{"thinking-only error", MessageFinal{Status: StatusError, Error: "only thought", Parts: thinking}, 0, false},
		{"text interrupted", MessageFinal{Status: StatusInterrupted, Content: "partial"}, 0, true},
	}
	for _, kind := range []TurnKind{TurnRegenerate, TurnEdit} {
		for _, fc := range finals {
			t.Run(fmt.Sprintf("%d/%s", kind, fc.name), func(t *testing.T) {
				c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
				t1 := send(t, s, c.ID, "first")
				finishOK(t, s, t1.Assistant.ID, "old answer")
				p := StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: kind, StaleAfter: time.Minute, Resolve: resolve}
				if kind == TurnEdit {
					p.EditMessageID, p.UserContent = t1.User.ID, "edited"
				}
				tr, err := s.StartTurn(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				if fc.fileCount > 0 {
					if _, err := pool.Exec(ctx, "UPDATE messages SET file_count = $2 WHERE id = $1", tr.Assistant.ID, fc.fileCount); err != nil {
						t.Fatal(err)
					}
				}
				_, restored, err := s.FinishMessage(ctx, tr.Assistant.ID, fc.f)
				if err != nil {
					t.Fatal(err)
				}
				ms, _ := s.ListMessages(ctx, c.ID)
				if restored == fc.keep {
					t.Fatalf("restored=%v, want keep=%v", restored, fc.keep)
				}
				if fc.keep && ms[len(ms)-1].ID != tr.Assistant.ID {
					t.Fatalf("new answer not kept: %+v", ms)
				}
				if !fc.keep && (len(ms) != 2 || ms[1].Content != "old answer" || ms[0].Content != "first") {
					t.Fatalf("not restored: %+v", ms)
				}
			})
		}
	}
}

// TestStaleRecoveryUsesVisibleOutput: the sweep settles crashed
// replacements by the same predicate (parts and file_count included).
func TestStaleRecoveryUsesVisibleOutput(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		parts     string
		fileCount int
		keep      bool
	}{
		{"thinking only", `[{"i":0,"type":"thinking","text":"hm"}]`, 0, false},
		{"file only", "", 1, true},
	} {
		c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
		t1 := send(t, s, c.ID, "first")
		finishOK(t, s, t1.Assistant.ID, "old")
		tr, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolve})
		if err != nil {
			t.Fatal(err)
		}
		var parts any
		if tc.parts != "" {
			parts = tc.parts
		}
		if _, err := pool.Exec(ctx, `UPDATE messages SET parts = $2::jsonb, file_count = $3, updated_at = now() - interval '1 hour' WHERE id = $1`,
			tr.Assistant.ID, parts, tc.fileCount); err != nil {
			t.Fatal(err)
		}
		if n, err := s.MarkStaleStreaming(ctx, time.Minute, ""); err != nil || n != 1 {
			t.Fatalf("%s: sweep %d %v", tc.name, n, err)
		}
		ms, _ := s.ListMessages(ctx, c.ID)
		kept := ms[len(ms)-1].ID == tr.Assistant.ID
		if kept != tc.keep {
			t.Fatalf("%s: kept=%v want %v (%+v)", tc.name, kept, tc.keep, ms)
		}
	}
}

// TestLegacyRows: rows written before parts existed (NULL parts/raw, no
// attachments) read, re-send and settle as text.
func TestLegacyRows(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1 := send(t, s, c.ID, "old question")
	finishOK(t, s, t1.Assistant.ID, "old answer")
	if _, err := pool.Exec(ctx, "UPDATE messages SET parts = NULL, provider_raw = NULL WHERE conversation_id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	a := newAtt(t, s, "", "new.png", 10)
	tr := send(t, s, c.ID, "new", a.ID)
	if len(tr.History) != 3 || tr.History[1].Parts != nil || tr.History[1].ProviderRaw != nil ||
		len(tr.History[0].Attachments) != 0 || len(tr.History[2].Attachments) != 1 {
		t.Fatalf("history: %+v", tr.History)
	}
	ms, _, err := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, "")
	if err != nil || ms[0].Parts != nil || len(ms[2].Attachments) != 1 || ms[2].Attachments[0].Filename != "new.png" {
		t.Fatalf("page: %+v %v", ms, err)
	}
	b, _ := json.Marshal(ms[0])
	if !strings.Contains(string(b), `"parts":null`) || strings.Contains(string(b), `"attachments"`) {
		t.Fatalf("json: %s", b)
	}
	// An interrupted legacy text row settles as before.
	tr2, _ := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolve})
	if _, restored, _ := s.FinishMessage(ctx, tr2.Assistant.ID, MessageFinal{Status: StatusInterrupted, Content: "partial"}); restored {
		t.Fatal("text interrupted restored")
	}
}

func TestSizeCheckBeforeLoad(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1 := send(t, s, c.ID, "q")
	finishOK(t, s, t1.Assistant.ID, "a")
	// 2000 bytes of parts count toward the size; provider_raw (a re-send
	// cache, review fix) does not.
	if _, err := pool.Exec(ctx, `UPDATE messages SET parts = to_jsonb(repeat('x', 2000)), provider_raw = repeat('y', 100000) WHERE id = $1`, t1.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	p := StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: "next", MaxBytes: 1500, StaleAfter: time.Minute, Resolve: resolve}
	if _, err := s.StartTurn(ctx, p); !errors.Is(err, ErrConversationTooLarge) {
		t.Fatalf("parts not counted: %v", err)
	}
	p.MaxBytes = 2500
	if _, err := s.StartTurn(ctx, p); err != nil {
		t.Fatalf("raw counted toward the size: %v", err)
	}
}

func TestProviderRawKeep(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	var ids []string
	for i := 0; i < ProviderRawKeep+2; i++ {
		tr := send(t, s, c.ID, "q")
		if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete, ProviderRaw: []byte(`{"v":1}`)}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, tr.Assistant.ID)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE conversation_id = $1 AND provider_raw IS NOT NULL`, c.ID).Scan(&n); err != nil || n != ProviderRawKeep {
		t.Fatalf("raw kept on %d messages (%v)", n, err)
	}
	var oldest, newest *string
	_ = pool.QueryRow(ctx, `SELECT provider_raw FROM messages WHERE id = $1`, ids[0]).Scan(&oldest)
	_ = pool.QueryRow(ctx, `SELECT provider_raw FROM messages WHERE id = $1`, ids[len(ids)-1]).Scan(&newest)
	if oldest != nil || newest == nil {
		t.Fatalf("oldest %v newest %v", oldest, newest)
	}
	// Regenerating the newest cached answer: the replaced row neither counts
	// nor is pruned, so the other three keep their raw.
	tr, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolve})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "b", Status: StatusComplete, ProviderRaw: []byte(`{"v":1}`)}); err != nil {
		t.Fatal(err)
	}
	var kept []string
	rows, _ := pool.Query(ctx, `SELECT id::text FROM messages WHERE conversation_id = $1 AND provider_raw IS NOT NULL ORDER BY created_at`, c.ID)
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		kept = append(kept, id)
	}
	rows.Close()
	want := append(append([]string{}, ids[len(ids)-ProviderRawKeep:len(ids)-1]...), tr.Assistant.ID)
	if strings.Join(kept, ",") != strings.Join(want, ",") {
		t.Fatalf("after regenerate kept %v, want %v", kept, want)
	}
}

func TestBindAttachments(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	other, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	a1, a2 := newAtt(t, s, "", "a.png", 10), newAtt(t, s, c.ID, "b.png", 20)
	foreign := newAtt(t, s, other.ID, "f.png", 5)

	try := func(ids []string, maxN int, maxBytes int64) error {
		_, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, AttachmentIDs: ids,
			MaxAttachments: maxN, MaxAttachmentBytes: maxBytes, StaleAfter: time.Minute, Resolve: resolve})
		return err
	}
	for _, tc := range []struct {
		ids      []string
		maxN     int
		maxBytes int64
		want     error
	}{
		{[]string{"00000000-0000-0000-0000-000000000000"}, 0, 0, ErrAttachmentGone},
		{[]string{"not-a-uuid"}, 0, 0, ErrAttachmentGone},
		{[]string{foreign.ID}, 0, 0, ErrAttachmentGone},
		{[]string{a1.ID, a2.ID}, 1, 0, ErrAttachmentLimit},
		{[]string{a1.ID, a2.ID}, 0, 25, ErrAttachmentLimit},
	} {
		if err := try(tc.ids, tc.maxN, tc.maxBytes); !errors.Is(err, tc.want) {
			t.Errorf("%v: %v, want %v", tc.ids, err, tc.want)
		}
	}
	var ge *AttachmentGoneError
	if err := try([]string{a1.ID, foreign.ID, "00000000-0000-0000-0000-000000000009"}, 0, 0); !errors.As(err, &ge) || len(ge.IDs) != 2 ||
		ge.IDs[0] != foreign.ID || ge.IDs[1] != "00000000-0000-0000-0000-000000000009" {
		t.Fatalf("gone ids: %v", err)
	}
	// Nothing was written by the failed turns.
	if ms, _ := s.ListMessages(ctx, c.ID); len(ms) != 0 {
		t.Fatalf("failed turns wrote %d messages", len(ms))
	}
	tr := send(t, s, c.ID, "", a2.ID, a1.ID)
	if len(tr.User.Attachments) != 2 || tr.User.Attachments[0].ID != a2.ID || tr.User.Attachments[1].ID != a1.ID {
		t.Fatalf("order: %+v", tr.User.Attachments)
	}
	var conv *string
	_ = pool.QueryRow(ctx, "SELECT conversation_id::text FROM attachments WHERE id = $1", a1.ID).Scan(&conv)
	if conv == nil || *conv != c.ID {
		t.Fatal("draft not bound to the conversation")
	}
	if got, _ := s.GetConversation(ctx, OwnerScope(), c.ID); got.Title != "파일 2개" && got.Title != "사진 2장" {
		t.Fatalf("attachment title %q", got.Title)
	}
}

func TestGCAndBindingRace(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	gc := GCParams{UnboundAfter: 0, UploadAfter: 0, GeneratedAfter: 0}
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})

	// A binding holds the row: GC skips it, and after the binding commits the
	// attachment is referenced and kept.
	a := newAtt(t, s, "", "a.png", 1)
	tx, _ := pool.Begin(ctx)
	if _, err := tx.Exec(ctx, "SELECT 1 FROM attachments WHERE id = $1 FOR UPDATE", a.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CollectGarbage(ctx, gc); err != nil || n != 0 {
		t.Fatalf("gc took a locked row: %d %v", n, err)
	}
	_ = tx.Rollback(ctx)
	tr := send(t, s, c.ID, "x", a.ID)
	finishOK(t, s, tr.Assistant.ID, "ok")
	if n, _ := s.CollectGarbage(ctx, gc); n != 0 {
		t.Fatalf("gc deleted a referenced attachment")
	}

	// GC holds the row and deletes it: the binding waits, then fails.
	b := newAtt(t, s, "", "b.png", 1)
	gtx, _ := pool.Begin(ctx)
	defer gtx.Rollback(ctx)
	if _, err := gtx.Exec(ctx, "SELECT 1 FROM attachments WHERE id = $1 FOR UPDATE", b.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: "y",
			AttachmentIDs: []string{b.ID}, StaleAfter: time.Minute, Resolve: resolve})
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("binding did not wait for the lock: %v", err)
	default:
	}
	if _, err := gtx.Exec(ctx, "DELETE FROM attachments WHERE id = $1", b.ID); err != nil {
		t.Fatal(err)
	}
	_ = gtx.Commit(ctx)
	if err := <-done; !errors.Is(err, ErrAttachmentGone) {
		t.Fatalf("binding after GC: %v", err)
	}
}

func TestGCKeepsHiddenReplacedReferences(t *testing.T) {
	_, s := setupMM(t)
	ctx := context.Background()
	gc := GCParams{UnboundAfter: time.Hour, UploadAfter: 0, GeneratedAfter: 0}
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	a := newAtt(t, s, "", "a.png", 1)
	t1 := send(t, s, c.ID, "with file", a.ID)
	finishOK(t, s, t1.Assistant.ID, "seen")
	// Edit without the attachment: the old user message is hidden, not gone.
	tr, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnEdit, EditMessageID: t1.User.ID,
		UserContent: "no file", StaleAfter: time.Minute, Resolve: resolve})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CollectGarbage(ctx, gc); n != 0 {
		t.Fatal("gc deleted an attachment of a restorable message")
	}
	// The edit fails: the old message (with its attachment) is back.
	if _, restored, _ := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusError, Error: "x"}); !restored {
		t.Fatal("not restored")
	}
	ms, _, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, "")
	if len(ms[0].Attachments) != 1 {
		t.Fatalf("restored message lost its attachment: %+v", ms[0])
	}
	// Edit again and succeed: the hidden rows are deleted, now GC may go.
	tr, _ = s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnEdit, EditMessageID: t1.User.ID,
		UserContent: "no file", StaleAfter: time.Minute, Resolve: resolve})
	finishOK(t, s, tr.Assistant.ID, "ok")
	if n, _ := s.CollectGarbage(ctx, gc); n != 1 {
		t.Fatalf("unreferenced attachment not collected: %d", n)
	}
}

func TestDeletionQueue(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	if err := s.ReserveStorage(ctx, 100, 1000); err != nil {
		t.Fatal(err)
	}
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	a := newAtt(t, s, c.ID, "a.png", 100)
	if err := s.PublishRef(ctx, a.ID, TargetAnthropic, "acct1", "file_1", "", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Replacing a reference queues the old one.
	if err := s.PublishRef(ctx, a.ID, TargetAnthropic, "acct1", "file_2", "", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishRef(ctx, a.ID, TargetGemini, "acct2", "https://x/files/g", "files/g", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishRef(ctx, "00000000-0000-0000-0000-000000000000", TargetGemini, "a", "r", "n", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("publish for a missing attachment: %v", err)
	}
	exp := time.Now().Add(time.Hour)
	if err := s.PublishRef(ctx, a.ID, TargetOpenAI, "acct3", "file-old", "", exp); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishRef(ctx, a.ID, TargetOpenAI, "acct3", "file-new", "", exp); err != nil {
		t.Fatal(err)
	}
	meta, err := s.GetAttachment(ctx, OwnerScope(), a.ID)
	if err != nil || meta.OpenAIFileID == nil || *meta.OpenAIFileID != "file-new" ||
		meta.OpenAIAccount == nil || *meta.OpenAIAccount != "acct3" || meta.OpenAIExpiresAt == nil {
		t.Fatalf("OpenAI cached reference: %+v, %v", meta, err)
	}
	// Deleting the conversation cascades; the trigger queues object + files.
	if err := s.DeleteConversation(ctx, OwnerScope(), c.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.ClaimBlobDeletions(ctx, 10, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, j := range jobs {
		got[j.Target+":"+j.Ref] = fmt.Sprint(j.Attempts)
	}
	for _, want := range []string{"anthropic:file_1", "anthropic:file_2", "gemini:files/g", "openai:file-old", "openai:file-new", "s3:" + a.ObjectKey} {
		if got[want] != "1" {
			t.Errorf("job %s missing or wrong attempts: %v", want, got)
		}
	}
	if again, _ := s.ClaimBlobDeletions(ctx, 10, time.Minute); len(again) != 0 {
		t.Fatalf("claimed twice: %d", len(again))
	}
	var s3job BlobDeletion
	for _, j := range jobs {
		if j.Target == TargetS3 {
			s3job = j
		}
	}
	if err := s.CompleteBlobDeletion(ctx, s3job); err != nil {
		t.Fatal(err)
	}
	if used, _ := s.StorageUsed(ctx); used != 0 {
		t.Fatalf("usage after deleting the object = %d", used)
	}
	// Retry: rescheduled with backoff; exhausted: kept with failed_at.
	j := jobs[0]
	if j.Target == TargetS3 {
		j = jobs[1]
	}
	if err := s.RetryBlobDeletion(ctx, j, "boom"); err != nil {
		t.Fatal(err)
	}
	var notBefore time.Time
	var lastErr string
	_ = pool.QueryRow(ctx, "SELECT not_before, last_error FROM blob_deletions WHERE id = $1", j.ID).Scan(&notBefore, &lastErr)
	if time.Until(notBefore) < time.Minute || lastErr != "boom" {
		t.Fatalf("retry: %s %q", time.Until(notBefore), lastErr)
	}
	j.Attempts = MaxBlobDeletionAttempts
	if err := s.RetryBlobDeletion(ctx, j, "gave up"); err != nil {
		t.Fatal(err)
	}
	var failed *time.Time
	_ = pool.QueryRow(ctx, "SELECT failed_at FROM blob_deletions WHERE id = $1", j.ID).Scan(&failed)
	if failed == nil {
		t.Fatal("exhausted job not marked failed")
	}
	if _, err := pool.Exec(ctx, "UPDATE blob_deletions SET not_before = now() - interval '1 hour'"); err != nil {
		t.Fatal(err)
	}
	for _, x := range must(s.ClaimBlobDeletions(ctx, 10, -time.Minute)) {
		if x.ID == j.ID {
			t.Fatal("failed job claimed again")
		}
	}
	known, _ := s.KnownObjectKeys(ctx, []string{a.ObjectKey, "att/unknown"})
	if known[a.ObjectKey] || known["att/unknown"] {
		t.Fatalf("known keys %v (the s3 job was completed)", known)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestQuotaReservations(t *testing.T) {
	_, s := setupMM(t)
	ctx := context.Background()
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.ReserveStorage(ctx, 20, 100)
			if err == nil {
				ok.Add(1)
			} else if !errors.Is(err, ErrQuotaExceeded) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 5 {
		t.Fatalf("%d reservations succeeded, want 5", ok.Load())
	}
	if used, _ := s.StorageUsed(ctx); used != 100 {
		t.Fatalf("used %d", used)
	}
	_ = s.ReleaseStorage(ctx, 1000)
	if used, _ := s.StorageUsed(ctx); used != 0 {
		t.Fatalf("release below zero: %d", used)
	}
	// Recalc: rows + queued S3 deletions.
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	newAtt(t, s, c.ID, "x", 30)
	gone := newAtt(t, s, "", "y", 12)
	pool := s.pool
	if _, err := pool.Exec(ctx, "DELETE FROM attachments WHERE id = $1", gone.ID); err != nil {
		t.Fatal(err)
	}
	// An upload holds the shared lock: the recount is skipped.
	unlock, err := s.UploadGuard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unlock2, _ := s.UploadGuard(ctx) // shared: a second upload is fine
	if _, err := s.RecalcStorage(ctx); !errors.Is(err, ErrStorageBusy) {
		t.Fatalf("recalc during an upload: %v", err)
	}
	unlock()
	unlock2()
	if n, err := s.RecalcStorage(ctx); err != nil || n != 42 {
		t.Fatalf("recalc %d %v", n, err)
	}
}

func TestGetAttachment(t *testing.T) {
	_, s := setupMM(t)
	ctx := context.Background()
	a := newAtt(t, s, "", "a.png", 3)
	st, err := s.GetAttachment(ctx, OwnerScope(), a.ID)
	if err != nil || st.ObjectKey != a.ObjectKey || st.SHA256 != "ab" || st.ConversationID != nil {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := s.GetAttachment(ctx, OwnerScope(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.CreateAttachment(ctx, OwnerScope(), NewAttachment{ConversationID: "00000000-0000-0000-0000-000000000000", Kind: AttachmentUpload,
		ObjectKey: "k", MimeType: "image/png", Filename: "x", SizeBytes: 1, SHA256: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing conversation: %v", err)
	}
}

var _ = pgx.ErrNoRows

// TestCheckAttachments: a refused CheckAttachments (office files without
// code execution, docs 14) writes nothing and leaves the draft unbound; it
// sees the bound metadata and the resolved model.
func TestCheckAttachments(t *testing.T) {
	pool, s := setupMM(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	x, err := s.CreateAttachment(ctx, OwnerScope(), NewAttachment{Kind: AttachmentUpload, ObjectKey: "att/test/x" + fmt.Sprint(time.Now().UnixNano()),
		MimeType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", Filename: "s.xlsx", SizeBytes: 10, SHA256: "ab"})
	if err != nil {
		t.Fatal(err)
	}
	refuse := errors.New("needs code execution")
	var seen []AttachmentMeta
	var seenModel string
	_, err = s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: "sum", AttachmentIDs: []string{x.ID},
		StaleAfter: time.Minute, Resolve: resolve, Settings: []byte(`{"code_execution":true}`),
		CheckAttachments: func(conv Conversation, prov, model string, atts []AttachmentMeta) error {
			seen, seenModel = atts, prov+"/"+model
			return refuse
		}})
	if !errors.Is(err, refuse) || len(seen) != 1 || seen[0].MimeType != x.MimeType || seenModel != "mock/m" {
		t.Fatalf("err %v, seen %+v %s", err, seen, seenModel)
	}
	if ms, _ := s.ListMessages(ctx, c.ID); len(ms) != 0 {
		t.Fatalf("refused turn wrote %d messages", len(ms))
	}
	var conv *string
	_ = pool.QueryRow(ctx, "SELECT conversation_id::text FROM attachments WHERE id = $1", x.ID).Scan(&conv)
	got, _ := s.GetConversation(ctx, OwnerScope(), c.ID)
	if conv != nil || strings.Contains(string(got.Settings), "code_execution") {
		t.Fatalf("binding or settings kept: %v %s", conv, got.Settings)
	}
	tr, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: "sum", AttachmentIDs: []string{x.ID},
		StaleAfter: time.Minute, Resolve: resolve, CheckAttachments: func(Conversation, string, string, []AttachmentMeta) error { return nil }})
	if err != nil || len(tr.User.Attachments) != 1 {
		t.Fatalf("accepted turn: %v", err)
	}
}
