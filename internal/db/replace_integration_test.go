//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// answered creates a conversation with one finished turn (q -> a).
func answered(t *testing.T, s *Store) (Conversation, Turn) {
	t.Helper()
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1, err := sendTurn(t, s, c.ID, "q")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.finish(ctx, t1.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	return c, t1
}

func countAll(t *testing.T, s *Store, convID string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), "SELECT count(*) FROM messages WHERE conversation_id = $1", convID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func contents(ms []Message) string {
	var parts []string
	for _, m := range ms {
		parts = append(parts, m.Role[:1]+":"+m.Content+":"+m.Status)
	}
	return strings.Join(parts, " ")
}

func regen(s *Store, convID string, expected *string) (Turn, error) {
	return s.StartTurn(context.Background(), StartTurnParams{Scope: OwnerScope(), ConversationID: convID, Kind: TurnRegenerate,
		StaleAfter: time.Minute, Resolve: resolveMock, ExpectedLastMessageID: expected})
}

func TestRegenerateSuccessDeletesReplaced(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, t1 := answered(t, s)
	t2, err := regen(s, c.ID, &t1.Assistant.ID)
	if err != nil {
		t.Fatal(err)
	}
	// While streaming the old answer is hidden everywhere but still stored.
	ms, _ := s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a::streaming" {
		t.Fatalf("during regenerate: %s", got)
	}
	if page, more, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 10, ""); len(page) != 2 || more {
		t.Fatalf("page: %d %v", len(page), more)
	}
	if countAll(t, s, c.ID) != 3 {
		t.Fatal("old answer not kept while streaming")
	}
	_, restored, err := s.FinishMessage(ctx, t2.Assistant.ID, MessageFinal{Content: "b", Status: StatusComplete})
	if err != nil || restored {
		t.Fatal(restored, err)
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a:b:complete" || countAll(t, s, c.ID) != 2 {
		t.Fatalf("after success: %s (%d rows)", got, countAll(t, s, c.ID))
	}

	// Interrupted with text also counts as success.
	t3, _ := regen(s, c.ID, nil)
	if _, restored, _ := s.FinishMessage(ctx, t3.Assistant.ID, MessageFinal{Content: "par", Status: StatusInterrupted}); restored {
		t.Fatal("interrupted with content restored")
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a:par:interrupted" || countAll(t, s, c.ID) != 2 {
		t.Fatalf("after interrupted: %s", got)
	}
}

func TestRegenerateFailureRestores(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, t1 := answered(t, s)
	for _, final := range []MessageFinal{
		{Content: "half", Status: StatusError, Error: "boom"},
		{Content: "  ", Status: StatusInterrupted},
	} {
		t2, err := regen(s, c.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		m, restored, err := s.FinishMessage(ctx, t2.Assistant.ID, final)
		if err != nil || !restored || m.Status != final.Status {
			t.Fatalf("%+v: %v %v", final, restored, err)
		}
		ms, _ := s.ListMessages(ctx, c.ID)
		if got := contents(ms); got != "u:q:complete a:a:complete" || ms[1].ID != t1.Assistant.ID || countAll(t, s, c.ID) != 2 {
			t.Fatalf("%+v: not restored: %s", final, got)
		}
	}
	// A failed plain send keeps its error row (nothing was replaced).
	t3, _ := sendTurn(t, s, c.ID, "q2")
	if _, restored, _ := s.FinishMessage(ctx, t3.Assistant.ID, MessageFinal{Status: StatusError, Error: "x"}); restored {
		t.Fatal("send restored")
	}
	if ms, _ := s.ListMessages(ctx, c.ID); len(ms) != 4 {
		t.Fatalf("send error row missing: %s", contents(ms))
	}
}

func TestEditFailureRestoresAndSuccessDeletes(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, t1 := answered(t, s)
	edit := func(content string) Turn {
		t.Helper()
		ms, _ := s.ListMessages(ctx, c.ID)
		last := ms[len(ms)-1].ID
		tr, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnEdit, EditMessageID: ms[len(ms)-2].ID,
			UserContent: content, StaleAfter: time.Minute, Resolve: resolveMock, ExpectedLastMessageID: &last})
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	t2 := edit("q edited")
	ms, _ := s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q edited:complete a::streaming" {
		t.Fatalf("during edit: %s", got)
	}
	if _, restored, err := s.FinishMessage(ctx, t2.Assistant.ID, MessageFinal{Status: StatusError, Error: "boom"}); err != nil || !restored {
		t.Fatal(restored, err)
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a:a:complete" || ms[0].ID != t1.User.ID || countAll(t, s, c.ID) != 2 {
		t.Fatalf("edit not restored: %s (%d rows)", got, countAll(t, s, c.ID))
	}
	t3 := edit("q v3")
	if _, restored, _ := s.FinishMessage(ctx, t3.Assistant.ID, MessageFinal{Content: "a3", Status: StatusComplete}); restored {
		t.Fatal("restored on success")
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q v3:complete a:a3:complete" || countAll(t, s, c.ID) != 2 {
		t.Fatalf("after edit success: %s", got)
	}
}

func TestStaleExpectedIDChangesNothing(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, t1 := answered(t, s)
	wrong := t1.User.ID
	if _, err := regen(s, c.ID, &wrong); !errors.Is(err, ErrStale) {
		t.Fatalf("regenerate: %v", err)
	}
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: "x",
		StaleAfter: time.Minute, Resolve: resolveMock, ExpectedLastMessageID: &wrong}); !errors.Is(err, ErrStale) {
		t.Fatalf("send: %v", err)
	}
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnEdit, EditMessageID: t1.User.ID, UserContent: "x",
		StaleAfter: time.Minute, Resolve: resolveMock, ExpectedLastMessageID: &wrong}); !errors.Is(err, ErrStale) {
		t.Fatalf("edit: %v", err)
	}
	empty := ""
	if _, err := regen(s, c.ID, &empty); !errors.Is(err, ErrStale) {
		t.Fatalf("empty expected: %v", err)
	}
	if countAll(t, s, c.ID) != 2 {
		t.Fatal("stale turn wrote rows")
	}
	// Upper-case ids match too; an empty conversation matches "".
	upper := strings.ToUpper(t1.Assistant.ID)
	if _, err := regen(s, c.ID, &upper); err != nil {
		t.Fatal(err)
	}
	c2, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c2.ID, Kind: TurnSend, UserContent: "x",
		StaleAfter: time.Minute, Resolve: resolveMock, ExpectedLastMessageID: &empty}); err != nil {
		t.Fatal(err)
	}
}

func TestConversationSizeCap(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	send := func(content string, max int64) (Turn, error) {
		return s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnSend, UserContent: content,
			StaleAfter: time.Minute, Resolve: resolveMock, MaxBytes: max})
	}
	t1, err := send(strings.Repeat("x", 60), 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.finish(ctx, t1.Assistant.ID, MessageFinal{Content: strings.Repeat("y", 30), Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	if _, err := send("0123456789+", 100); !errors.Is(err, ErrConversationTooLarge) {
		t.Fatalf("over cap: %v", err)
	}
	if countAll(t, s, c.ID) != 2 {
		t.Fatal("refused turn stored the user message")
	}
	if _, err := send("0123456789", 100); err != nil {
		t.Fatalf("exactly at cap: %v", err)
	}
}

func TestListMessagesPage(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	for i := 0; i < 7; i++ {
		if _, err := s.CreateMessage(ctx, Message{ConversationID: c.ID, Role: RoleUser, Content: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	join := func(ms []Message) string {
		var b strings.Builder
		for _, m := range ms {
			b.WriteString(m.Content)
		}
		return b.String()
	}
	p1, more, err := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 3, "")
	if err != nil || join(p1) != "456" || !more {
		t.Fatalf("latest: %q %v %v", join(p1), more, err)
	}
	p2, more, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 3, p1[0].ID)
	if join(p2) != "123" || !more {
		t.Fatalf("page 2: %q %v", join(p2), more)
	}
	p3, more, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 3, p2[0].ID)
	if join(p3) != "0" || more {
		t.Fatalf("page 3: %q %v", join(p3), more)
	}
	if _, _, err := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 3, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, ErrUnknownCursor) {
		t.Fatalf("unknown cursor: %v", err)
	}
	other, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	if _, _, err := s.ListMessagesPage(ctx, OwnerScope(), other.ID, 3, p1[0].ID); !errors.Is(err, ErrUnknownCursor) {
		t.Fatalf("cursor of another conversation: %v", err)
	}
	all, more, _ := s.ListMessagesPage(ctx, OwnerScope(), c.ID, 7, "")
	if len(all) != 7 || more {
		t.Fatalf("exact page: %d %v", len(all), more)
	}
}

// A crashed regenerate (stream lease expired) is settled by the sweep: with
// no text the previous answer comes back; the title logic ignores replaced rows.
func TestStaleSweepSettlesReplaced(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	c, t1 := answered(t, s)
	t2, err := regen(s, c.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE messages SET updated_at = now() - interval '1 hour' WHERE id = $1", t2.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.MarkStaleStreaming(ctx, 45*time.Second, ""); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a:a:complete" || ms[1].ID != t1.Assistant.ID {
		t.Fatalf("not restored by sweep: %s", got)
	}

	// Edit of the first message in flight: SetAutoTitle sees the new first message only.
	t3, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnEdit, EditMessageID: t1.User.ID,
		UserContent: "q2", ProvisionalTitle: "q2", StaleAfter: time.Minute, Resolve: resolveMock})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.SetAutoTitle(ctx, c.ID, t3.Conversation.Title, t1.User.ID, "Old"); ok {
		t.Fatal("title job for the replaced first message applied")
	}
	if ok, _ := s.SetAutoTitle(ctx, c.ID, t3.Conversation.Title, t3.User.ID, "New"); !ok {
		t.Fatal("title job for the new first message refused")
	}
}
