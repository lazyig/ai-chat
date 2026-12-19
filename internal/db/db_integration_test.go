//go:build integration

package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMigrateIdempotentAndConcurrent(t *testing.T) {
	pool, _ := setup(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- Migrate(ctx, pool) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	ms, _ := loadMigrations(migrationsFS)
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(ms) {
		t.Fatalf("schema_migrations rows = %d, want %d", n, len(ms))
	}
}

func TestConversationAndMessageCRUD(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()

	c, err := s.CreateConversation(ctx, OwnerScope(), Conversation{Title: "t", Provider: "mock", Model: "mock-fast", SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ID) != 36 || c.CreatedAt.IsZero() {
		t.Fatalf("created %+v", c)
	}
	got, err := s.GetConversation(ctx, OwnerScope(), c.ID)
	if err != nil || got.SystemPrompt != "sys" {
		t.Fatalf("get %+v %v", got, err)
	}
	if _, err := s.GetConversation(ctx, OwnerScope(), "00000000-0000-0000-0000-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.GetConversation(ctx, OwnerScope(), "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bad uuid: %v", err)
	}

	title := "renamed"
	up, err := s.UpdateConversation(ctx, OwnerScope(), c.ID, ConversationPatch{Title: &title})
	// A PATCH does not bump updated_at (the list order is the last turn).
	if err != nil || up.Title != "renamed" || up.Model != "mock-fast" || !up.UpdatedAt.Equal(c.UpdatedAt) {
		t.Fatalf("update %+v %v", up, err)
	}

	u, err := s.CreateMessage(ctx, Message{ConversationID: c.ID, Role: RoleUser, Content: "hi"})
	if err != nil || u.Status != StatusComplete {
		t.Fatalf("user msg %+v %v", u, err)
	}
	a, err := s.CreateMessage(ctx, Message{ConversationID: c.ID, ParentID: &u.ID, Role: RoleAssistant, Status: StatusStreaming, Provider: "mock", Model: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SaveMessageProgress(ctx, a.ID, "par", nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	if len(ms) != 2 || ms[0].ID != u.ID || ms[1].Content != "par" || ms[1].Status != StatusStreaming || *ms[1].ParentID != u.ID {
		t.Fatalf("list %+v", ms)
	}
	in, out := 3, 5
	fin, err := s.finish(ctx, a.ID, MessageFinal{Content: "partial!", Status: StatusComplete, InputTokens: &in, OutputTokens: &out})
	if err != nil || fin.Status != StatusComplete || *fin.OutputTokens != 5 {
		t.Fatalf("finish %+v %v", fin, err)
	}
	// Progress, heartbeat and final writes after completion are ignored.
	if ok, _ := s.SaveMessageProgress(ctx, a.ID, "late", nil); ok {
		t.Fatal("progress applied to finished message")
	}
	if ok, _ := s.HeartbeatMessage(ctx, a.ID); ok {
		t.Fatal("heartbeat applied to finished message")
	}
	if _, err := s.finish(ctx, a.ID, MessageFinal{Content: "again", Status: StatusError, ErrorKind: "auth"}); !errors.Is(err, ErrNotStreaming) {
		t.Fatalf("second finish: %v", err)
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if ms[1].Content != "partial!" {
		t.Fatalf("late progress overwrote content: %q", ms[1].Content)
	}

	if _, err := s.CreateMessage(ctx, Message{ConversationID: "00000000-0000-0000-0000-000000000000", Role: RoleUser}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fk violation: %v", err)
	}
	if _, err := s.CreateMessage(ctx, Message{ConversationID: c.ID, Role: "robot"}); err == nil {
		t.Fatal("role check constraint not enforced")
	}

	if err := s.DeleteMessage(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchConversation(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListConversations(ctx, OwnerScope(), 0, nil)
	if len(list) != 1 {
		t.Fatalf("list conversations %d", len(list))
	}
	if err := s.DeleteConversation(ctx, OwnerScope(), c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteConversation(ctx, OwnerScope(), c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double delete: %v", err)
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if len(ms) != 0 {
		t.Fatalf("cascade failed: %d messages remain", len(ms))
	}
}

func TestMessageOrderingWithinTransaction(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := tx.Exec(ctx, "INSERT INTO messages (conversation_id, role, content) VALUES ($1, 'user', $2)", c.ID, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	for i, m := range ms {
		if m.Content != fmt.Sprint(i) {
			t.Fatalf("order: %v", ms)
		}
	}
}

func TestMarkStaleStreaming(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	old, _ := s.CreateMessage(ctx, Message{ConversationID: c.ID, Role: RoleAssistant, Status: StatusStreaming})
	fresh, _ := s.CreateMessage(ctx, Message{ConversationID: c.ID, Role: RoleAssistant, Status: StatusStreaming})
	if _, err := pool.Exec(ctx, "UPDATE messages SET updated_at = now() - interval '1 hour' WHERE id = $1", old.ID); err != nil {
		t.Fatal(err)
	}
	n, err := s.MarkStaleStreaming(ctx, 45*time.Second, "")
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	status := map[string]string{}
	for _, m := range ms {
		status[m.ID] = m.Status
	}
	if status[old.ID] != StatusInterrupted || status[fresh.ID] != StatusStreaming {
		t.Fatalf("statuses %v", status)
	}
}

func resolveMock(Conversation) (string, string, error) { return "mock", "mock-fast", nil }

func sendTurn(t *testing.T, s *Store, convID, content string) (Turn, error) {
	t.Helper()
	return s.StartTurn(context.Background(), StartTurnParams{Scope: OwnerScope(),
		ConversationID: convID, Kind: TurnSend, UserContent: content,
		ProvisionalTitle: content, StaleAfter: 45 * time.Second, Resolve: resolveMock,
	})
}

func TestStartTurnLease(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})

	t1, err := sendTurn(t, s, c.ID, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if t1.User == nil || t1.Assistant.Status != StatusStreaming || *t1.Assistant.ParentID != t1.User.ID ||
		len(t1.History) != 1 || t1.Conversation.Title != "hello" || t1.Conversation.Provider != "mock" {
		t.Fatalf("turn = %+v", t1)
	}
	// Live lease blocks both kinds of turn; nothing is written.
	if _, err := sendTurn(t, s, c.ID, "second"); !errors.Is(err, ErrBusy) {
		t.Fatalf("send while streaming: %v", err)
	}
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: 45 * time.Second, Resolve: resolveMock}); !errors.Is(err, ErrBusy) {
		t.Fatalf("regenerate while streaming: %v", err)
	}
	if ms, _ := s.ListMessages(ctx, c.ID); len(ms) != 2 {
		t.Fatalf("busy turn wrote messages: %d", len(ms))
	}
	// Heartbeats keep it alive; an expired lease is taken over.
	if ok, err := s.HeartbeatMessage(ctx, t1.Assistant.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE messages SET updated_at = now() - interval '1 minute' WHERE id = $1", t1.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	t2, err := sendTurn(t, s, c.ID, "second")
	if err != nil {
		t.Fatalf("send after lease expiry: %v", err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	if len(ms) != 4 || ms[1].Status != StatusInterrupted || *t2.User.ParentID != t1.Assistant.ID {
		t.Fatalf("messages = %+v", ms)
	}
	if t2.Conversation.Title != "hello" {
		t.Fatalf("provisional title overwrote existing one: %q", t2.Conversation.Title)
	}
	// The old (taken-over) stream can no longer write.
	if ok, _ := s.SaveMessageProgress(ctx, t1.Assistant.ID, "zombie", nil); ok {
		t.Fatal("zombie progress applied")
	}
}

func TestStartTurnConcurrent(t *testing.T) {
	_, s := setup(t)
	c, _ := s.CreateConversation(context.Background(), OwnerScope(), Conversation{})
	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := sendTurn(t, s, c.ID, "x"); errs <- err }()
	}
	wg.Wait()
	close(errs)
	ok, busy := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrBusy):
			busy++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || busy != n-1 {
		t.Fatalf("ok=%d busy=%d", ok, busy)
	}
	if ms, _ := s.ListMessages(context.Background(), c.ID); len(ms) != 2 {
		t.Fatalf("messages = %d, want 2", len(ms))
	}
}

func TestStartTurnAtomic(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{Title: "keep"})
	t1, _ := sendTurn(t, s, c.ID, "q")
	if _, err := s.finish(ctx, t1.Assistant.ID, MessageFinal{Content: "old answer", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	// An extra trailing assistant row (e.g. from an older error) is also replaced.
	if _, err := s.CreateMessage(ctx, Message{ConversationID: c.ID, Role: RoleAssistant, Status: StatusError, Error: "x"}); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("resolve failed")
	failing := func(Conversation) (string, string, error) { return "", "", boom }
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: failing}); !errors.Is(err, boom) {
		t.Fatalf("regenerate: %v", err)
	}
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: "dup?", StaleAfter: time.Minute, Resolve: failing}); !errors.Is(err, boom) {
		t.Fatalf("send: %v", err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	if len(ms) != 3 || ms[1].Content != "old answer" {
		t.Fatalf("failed turns modified the conversation: %+v", ms)
	}

	t2, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolveMock})
	if err != nil {
		t.Fatal(err)
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if len(ms) != 2 || ms[1].ID != t2.Assistant.ID || t2.User != nil || len(t2.History) != 1 || t2.Conversation.Title != "keep" {
		t.Fatalf("after regenerate: %+v", ms)
	}

	empty, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: empty.ID, Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: resolveMock}); !errors.Is(err, ErrNothingToRegenerate) {
		t.Fatalf("empty regenerate: %v", err)
	}
	if _, err := sendTurn(t, s, "00000000-0000-0000-0000-000000000000", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing conversation: %v", err)
	}
}

func TestTitleSetFlag(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	empty := ""
	if _, err := s.UpdateConversation(ctx, OwnerScope(), c.ID, ConversationPatch{Title: &empty}); err != nil {
		t.Fatal(err)
	}
	t1, err := sendTurn(t, s, c.ID, "should not become the title")
	if err != nil {
		t.Fatal(err)
	}
	if t1.Conversation.Title != "" {
		t.Fatalf("cleared title overwritten: %q", t1.Conversation.Title)
	}
}

func TestMarkStalePerConversation(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	a, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	b, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	ma, _ := s.CreateMessage(ctx, Message{ConversationID: a.ID, Role: RoleAssistant, Status: StatusStreaming})
	mb, _ := s.CreateMessage(ctx, Message{ConversationID: b.ID, Role: RoleAssistant, Status: StatusStreaming})
	if _, err := pool.Exec(ctx, "UPDATE messages SET updated_at = now() - interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.MarkStaleStreaming(ctx, 45*time.Second, a.ID); err != nil || n != 1 {
		t.Fatalf("per-conversation sweep: n=%d err=%v", n, err)
	}
	if n, err := s.MarkStaleStreaming(ctx, 45*time.Second, ""); err != nil || n != 1 {
		t.Fatalf("global sweep: n=%d err=%v", n, err)
	}
	for _, id := range []string{ma.ID, mb.ID} {
		var st string
		_ = pool.QueryRow(ctx, "SELECT status FROM messages WHERE id = $1", id).Scan(&st)
		if st != StatusInterrupted {
			t.Fatalf("%s status = %s", id, st)
		}
	}
}

func TestListConversationsPaged(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	var ids []string
	for i := 0; i < 5; i++ {
		c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{Title: fmt.Sprint(i)})
		ids = append(ids, c.ID)
	}
	// Two rows share updated_at: the id breaks the tie.
	if _, err := pool.Exec(ctx, "UPDATE conversations SET updated_at = '2026-01-01T00:00:00Z' WHERE id = ANY($1::uuid[])", ids[1:3]); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListConversations(ctx, OwnerScope(), 0, nil)
	if err != nil || len(all) != 5 {
		t.Fatal(len(all), err)
	}
	var paged []string
	var after *ConversationCursor
	for {
		page, err := s.ListConversations(ctx, OwnerScope(), 2, after)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page {
			paged = append(paged, c.ID)
		}
		if len(page) < 2 {
			break
		}
		last := page[len(page)-1]
		after = &ConversationCursor{UpdatedAt: last.UpdatedAt, ID: last.ID}
	}
	if len(paged) != 5 {
		t.Fatalf("paged %d rows", len(paged))
	}
	for i := range all {
		if all[i].ID != paged[i] {
			t.Fatalf("order differs at %d", i)
		}
	}
}

func TestEditTurnAndAutoTitle(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1, err := sendTurn(t, s, c.ID, "first")
	if err != nil {
		t.Fatal(err)
	}
	if t1.Conversation.Title != "first" || t1.Conversation.TitleSet {
		t.Fatalf("provisional: %+v", t1.Conversation)
	}
	if _, err := s.finish(ctx, t1.Assistant.ID, MessageFinal{Content: "a1", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	// A second send keeps the provisional title of the first message.
	t2, _ := sendTurn(t, s, c.ID, "second")
	if t2.Conversation.Title != "first" {
		t.Fatalf("title = %q", t2.Conversation.Title)
	}
	if _, err := s.finish(ctx, t2.Assistant.ID, MessageFinal{Content: "a2", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	edit := func(id, content string) (Turn, error) {
		return s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnEdit, EditMessageID: id, UserContent: content,
			ProvisionalTitle: content, StaleAfter: time.Minute, Resolve: resolveMock})
	}
	if _, err := edit(t1.User.ID, "x"); !errors.Is(err, ErrCannotEdit) {
		t.Fatalf("edit first: %v", err)
	}
	// While streaming, edits are refused like any turn.
	t3, err := edit(t2.User.ID, "second v2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := edit(t3.User.ID, "v3"); !errors.Is(err, ErrBusy) {
		t.Fatalf("edit while streaming: %v", err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	if len(ms) != 4 || ms[2].Content != "second v2" || *ms[2].ParentID != t1.Assistant.ID || ms[3].ID != t3.Assistant.ID ||
		len(t3.History) != 3 || t3.Conversation.Title != "first" {
		t.Fatalf("after edit: %+v", ms)
	}

	// Auto title: only over the same provisional title, only once.
	if ok, err := s.SetAutoTitle(ctx, c.ID, "stale", t1.User.ID, "Nope"); err != nil || ok {
		t.Fatalf("stale provisional applied: %v %v", ok, err)
	}
	if ok, err := s.SetAutoTitle(ctx, c.ID, "first", t2.User.ID, "Nope"); err != nil || ok {
		t.Fatalf("wrong first message applied: %v %v", ok, err)
	}
	if ok, err := s.SetAutoTitle(ctx, c.ID, "first", t1.User.ID, "Generated"); err != nil || !ok {
		t.Fatalf("auto title: %v %v", ok, err)
	}
	if ok, _ := s.SetAutoTitle(ctx, c.ID, "Generated", t1.User.ID, "Again"); ok {
		t.Fatal("auto title applied twice")
	}
	got, _ := s.GetConversation(ctx, OwnerScope(), c.ID)
	if got.Title != "Generated" || !got.TitleSet {
		t.Fatalf("conversation: %+v", got)
	}
	// User-set titles always win.
	c2, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	q, err := sendTurn(t, s, c2.ID, "q")
	if err != nil {
		t.Fatal(err)
	}
	mine := "Mine"
	if _, err := s.UpdateConversation(ctx, OwnerScope(), c2.ID, ConversationPatch{Title: &mine}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.SetAutoTitle(ctx, c2.ID, "Mine", q.User.ID, "Generated"); ok {
		t.Fatal("auto title overwrote a user title")
	}

	// Editing the first message invalidates a job based on the old text,
	// even when the provisional title (a prefix) stays the same.
	c3, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	long := strings.Repeat("same prefix ", 10)
	t4, err := sendTurn(t, s, c3.ID, long+"old ending")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.finish(ctx, t4.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	prov := t4.Conversation.Title
	t5, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c3.ID, Kind: TurnEdit, EditMessageID: t4.User.ID,
		UserContent: long + "new ending", ProvisionalTitle: prov, StaleAfter: time.Minute, Resolve: resolveMock})
	if err != nil {
		t.Fatal(err)
	}
	if t5.Conversation.Title != prov {
		t.Fatalf("provisional changed: %q", t5.Conversation.Title)
	}
	if ok, _ := s.SetAutoTitle(ctx, c3.ID, prov, t4.User.ID, "Obsolete"); ok {
		t.Fatal("job for the replaced first message applied")
	}
	if ok, _ := s.SetAutoTitle(ctx, c3.ID, prov, t5.User.ID, "Current"); !ok {
		t.Fatal("job for the current first message refused")
	}
}

// SetAutoTitle waits for an edit holding the conversation lock and then sees
// the replaced first message (no stale snapshot), so the old job is dropped.
func TestAutoTitleWaitsForConcurrentEdit(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1, err := sendTurn(t, s, c.ID, "same prefix")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.finish(ctx, t1.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	// An edit in progress: lock the row like StartTurn and replace the message.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT 1 FROM conversations WHERE id = $1 FOR UPDATE", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM messages WHERE conversation_id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO messages (conversation_id, role, content) VALUES ($1, 'user', 'same prefix, edited')", c.ID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := s.SetAutoTitle(ctx, c.ID, t1.Conversation.Title, t1.User.ID, "Obsolete")
		done <- result{ok, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("SetAutoTitle did not wait for the edit: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.ok {
		t.Fatalf("obsolete title applied: %+v", r)
	}
	if got, _ := s.GetConversation(ctx, OwnerScope(), c.ID); got.TitleSet {
		t.Fatalf("title set: %+v", got)
	}
	if ok, _ := s.SetAutoTitle(ctx, "00000000-0000-0000-0000-000000000000", "x", t1.User.ID, "y"); ok {
		t.Fatal("missing conversation applied")
	}
}

// The final write stores the error kind (NULL when empty) and every read
// path returns it.
func TestFinishStoresErrorKind(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1, err := sendTurn(t, s, c.ID, "q")
	if err != nil {
		t.Fatal(err)
	}
	if t1.Assistant.ErrorKind != "" {
		t.Fatalf("placeholder kind %q", t1.Assistant.ErrorKind)
	}
	fin, err := s.finish(ctx, t1.Assistant.ID, MessageFinal{Status: StatusError, Error: "the model only thought", ErrorKind: "thinking_only"})
	if err != nil || fin.ErrorKind != "thinking_only" {
		t.Fatalf("finish %+v %v", fin, err)
	}
	ms, _, err := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, "")
	if err != nil || len(ms) != 2 || ms[1].ErrorKind != "thinking_only" || ms[0].ErrorKind != "" {
		t.Fatalf("page %+v %v", ms, err)
	}
	var stored *string
	if err := s.pool.QueryRow(ctx, "SELECT error_kind FROM messages WHERE id = $1", ms[0].ID).Scan(&stored); err != nil || stored != nil {
		t.Fatalf("user row kind %v %v", stored, err)
	}
	// A complete answer stores NULL.
	t2, err := sendTurn(t, s, c.ID, "q2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.finish(ctx, t2.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, "SELECT error_kind FROM messages WHERE id = $1", t2.Assistant.ID).Scan(&stored); err != nil || stored != nil {
		t.Fatalf("complete row kind %v %v", stored, err)
	}
	// The history (provider) path reads the same columns.
	hs, err := listHistory(ctx, s.pool, c.ID, nil)
	if err != nil || len(hs) != 4 || hs[1].ErrorKind != "thinking_only" || hs[0].ErrorKind != "" || hs[3].ErrorKind != "" {
		t.Fatalf("history %+v %v", hs, err)
	}
}

// Renaming or changing the settings does not move a conversation in the
// list; a turn does.
func TestPatchKeepsListOrder(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	older, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{Title: "older"})
	if _, err := s.CreateConversation(ctx, OwnerScope(), Conversation{Title: "newer"}); err != nil {
		t.Fatal(err)
	}
	order := func() string {
		list, err := s.ListConversations(ctx, OwnerScope(), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range list {
			out = append(out, c.Title)
		}
		return strings.Join(out, ",")
	}
	if got := order(); got != "newer,older" {
		t.Fatalf("initial order %s", got)
	}
	title, model, sp := "older", "mock-smart", "be brief"
	if _, err := s.UpdateConversation(ctx, OwnerScope(), older.ID, ConversationPatch{Title: &title, Model: &model, SystemPrompt: &sp,
		Settings: json.RawMessage(`{"web_search":true}`)}); err != nil {
		t.Fatal(err)
	}
	if got := order(); got != "newer,older" {
		t.Fatalf("a PATCH reordered the list: %s", got)
	}
	if _, err := sendTurn(t, s, older.ID, "q"); err != nil {
		t.Fatal(err)
	}
	if got := order(); got != "older,newer" {
		t.Fatalf("a turn did not move the conversation up: %s", got)
	}
}
