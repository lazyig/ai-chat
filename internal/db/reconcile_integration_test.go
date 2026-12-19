//go:build integration

package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// A previous app version (rolling update) can finish or expire a
// replacement placeholder without settling it; the sweep reconciles.
func TestSweepReconcilesUnsettledReplacements(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()

	// Old pod expired the placeholder (no output): originals come back.
	c, t1 := answered(t, s)
	t2, _ := regen(s, c.ID, nil)
	if _, err := pool.Exec(ctx, "UPDATE messages SET status = 'interrupted' WHERE id = $1", t2.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkStaleStreaming(ctx, time.Minute, ""); err != nil {
		t.Fatal(err)
	}
	ms, _ := s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a:a:complete" || ms[1].ID != t1.Assistant.ID {
		t.Fatalf("not restored: %s", got)
	}

	// Old pod completed it: originals are deleted.
	t3, _ := regen(s, c.ID, nil)
	if _, err := pool.Exec(ctx, "UPDATE messages SET status = 'complete', content = 'new' WHERE id = $1", t3.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkStaleStreaming(ctx, time.Minute, c.ID); err != nil { // per-conversation path (GET)
		t.Fatal(err)
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a:new:complete" || countAll(t, s, c.ID) != 2 {
		t.Fatalf("not settled: %s (%d rows)", got, countAll(t, s, c.ID))
	}

	// Old pod deleted the placeholder: hidden rows become visible again.
	t4, _ := regen(s, c.ID, nil)
	if _, err := pool.Exec(ctx, "DELETE FROM messages WHERE id = $1", t4.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkStaleStreaming(ctx, time.Minute, ""); err != nil {
		t.Fatal(err)
	}
	if ms, _ = s.ListMessages(ctx, c.ID); contents(ms) != "u:q:complete a:new:complete" {
		t.Fatalf("orphans not restored: %s", contents(ms))
	}

	// StartTurn reconciles too, and a live replacement is left alone.
	t5, _ := regen(s, c.ID, nil)
	if _, err := s.MarkStaleStreaming(ctx, time.Minute, ""); err != nil {
		t.Fatal(err)
	}
	if countAll(t, s, c.ID) != 3 {
		t.Fatal("sweep touched a live replacement")
	}
	if _, err := pool.Exec(ctx, "UPDATE messages SET status = 'error' WHERE id = $1", t5.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := regen(s, c.ID, nil); err != nil {
		t.Fatal(err)
	}
	ms, _ = s.ListMessages(ctx, c.ID)
	if got := contents(ms); got != "u:q:complete a::streaming" || countAll(t, s, c.ID) != 3 {
		t.Fatalf("StartTurn did not reconcile first: %s (%d rows)", got, countAll(t, s, c.ID))
	}
}

// Finalization and conversation deletion take the locks in the same order
// (conversation first): no deadlock, whichever wins.
func TestConcurrentDeleteAndFinalize(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	for i := 0; i < 40; i++ {
		c, _ := answered(t, s)
		t2, err := regen(s, c.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var delErr, finErr error
		wg.Add(2)
		go func() { defer wg.Done(); delErr = s.DeleteConversation(ctx, OwnerScope(), c.ID) }()
		go func() {
			defer wg.Done()
			_, _, finErr = s.FinishMessage(ctx, t2.Assistant.ID, MessageFinal{Status: StatusError, Error: "x"})
		}()
		wg.Wait()
		for _, err := range []error{delErr, finErr} {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				t.Fatalf("iteration %d: %v (code %s)", i, err, pgErr.Code)
			}
		}
		if delErr != nil {
			t.Fatalf("delete: %v", delErr)
		}
		if finErr != nil && !errors.Is(finErr, ErrNotStreaming) {
			t.Fatalf("finish: %v", finErr)
		}
	}
}

// A failed edit of the first message restores the old provisional title,
// unless the title changed meanwhile.
func TestFailedFirstEditRestoresTitle(t *testing.T) {
	_, s := setup(t)
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, OwnerScope(), Conversation{})
	t1, _ := sendTurn(t, s, c.ID, "original question")
	if _, err := s.finish(ctx, t1.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete}); err != nil {
		t.Fatal(err)
	}
	edit := func() Turn {
		tr, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), ConversationID: c.ID, Kind: TurnEdit, EditMessageID: t1.User.ID,
			UserContent: "edited question", ProvisionalTitle: "edited question", StaleAfter: time.Minute, Resolve: resolveMock})
		if err != nil {
			t.Fatal(err)
		}
		if tr.Conversation.Title != "edited question" {
			t.Fatalf("provisional title = %q", tr.Conversation.Title)
		}
		return tr
	}
	t2 := edit()
	if _, restored, _ := s.FinishMessage(ctx, t2.Assistant.ID, MessageFinal{Status: StatusError, Error: "x"}); !restored {
		t.Fatal("not restored")
	}
	if got, _ := s.GetConversation(ctx, OwnerScope(), c.ID); got.Title != "original question" {
		t.Fatalf("title = %q", got.Title)
	}
	// The user renames the chat during the edit: the new title stays.
	t3 := edit()
	mine := "Mine"
	if _, err := s.UpdateConversation(ctx, OwnerScope(), c.ID, ConversationPatch{Title: &mine}); err != nil {
		t.Fatal(err)
	}
	if _, restored, _ := s.FinishMessage(ctx, t3.Assistant.ID, MessageFinal{Status: StatusError}); !restored {
		t.Fatal("not restored")
	}
	if got, _ := s.GetConversation(ctx, OwnerScope(), c.ID); got.Title != "Mine" {
		t.Fatalf("explicit title overwritten: %q", got.Title)
	}
}
