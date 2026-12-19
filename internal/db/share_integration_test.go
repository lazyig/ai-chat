//go:build integration

package db

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Share link integration tests (docs/share-links-design.md 10, S1/S2).

func shareSetup(t *testing.T) (*pgxpool.Pool, *Store) {
	t.Helper()
	pool, s := setup(t)
	ctx := context.Background()
	for _, q := range []string{
		"TRUNCATE share_links, share_policies, share_audit, blob_deletions CASCADE",
		"DELETE FROM attachments",
		"UPDATE share_settings SET enabled = true, credit_weights = NULL",
		"UPDATE share_storage_usage SET bytes = 0",
		"UPDATE storage_usage SET bytes = 0",
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return pool, s
}

// testPolicy is a valid policy with generous limits unless changed.
func testPolicy() share.Policy {
	p := share.DefaultPolicy("mock", "mock-fast")
	p.Limits.Rate = share.RateLimits{}
	p.Limits.Concurrency = share.Concurrency{SessionStreams: 100, LinkStreams: 100}
	return p
}

func newLink(t *testing.T, s *Store, p share.Policy, exp *time.Time) (Link, string) {
	t.Helper()
	secret := share.NewSecret()
	l, err := s.CreateLink(context.Background(), NewLink{PublicID: share.NewLID(), TokenHash: share.Hash(secret), Label: "t",
		Policy: p.MustJSON(), ExpiresAt: exp}, 720*time.Hour, "owner:test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	linkSecrets.Store(l.ID, secret)
	return l, secret
}

// linkSecrets remembers each test link's secret (session creation checks it).
var linkSecrets sync.Map

func secretOf(linkID string) string {
	v, _ := linkSecrets.Load(linkID)
	s, _ := v.(string)
	return s
}

func newSession(t *testing.T, s *Store, linkID string) (GuestSession, Scope) {
	t.Helper()
	g, err := s.CreateGuestSession(context.Background(), linkID, secretOf(linkID), share.Hash(share.NewSecret()), "", 24*time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	return g, SessionScope(g.ID, linkID)
}

func newConv(t *testing.T, s *Store, scope Scope) Conversation {
	t.Helper()
	c, err := s.CreateConversation(context.Background(), scope, Conversation{Provider: "mock", Model: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// simplePlan reserves like the API would for a 100-byte turn with web
// search wanted.
func simplePlan(in GuestPlanInput) (share.Reservation, error) {
	return share.Plan(share.PlanInput{Policy: in.Policy, Session: in.Session, Link: in.Link, Bound: share.InputBound{TextBytes: 100},
		Want: share.Tools{WebSearch: true}, HasCounter: true, Weights: in.Weights})
}

func guestTurn(ctx context.Context, s *Store, scope Scope, convID, content string) (Turn, error) {
	return s.StartTurn(ctx, StartTurnParams{Scope: scope, Guest: &GuestTurnParams{Plan: simplePlan}, ConversationID: convID,
		Kind: TurnSend, UserContent: content, StaleAfter: time.Minute,
		Resolve: func(Conversation) (string, string, error) { return "mock", "mock-fast", nil }})
}

func linkCounters(t *testing.T, s *Store, id string) share.Counters {
	t.Helper()
	l, err := s.GetLink(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return l.Counters
}

func sessCounters(t *testing.T, s *Store, sid, lid string) share.Counters {
	t.Helper()
	g, err := s.GetGuestSession(context.Background(), sid, lid)
	if err != nil {
		t.Fatal(err)
	}
	return g.Counters
}

func reservedZero(c share.Counters) bool {
	return c.TurnsReserved == 0 && c.InReserved == 0 && c.OutReserved == 0 && c.SearchesReserved == 0 && c.FetchesReserved == 0 && c.CodeReserved == 0
}

// --- scope ---------------------------------------------------------------------

func TestShareZeroScopeFailsClosed(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	old := PanicOnInvalidScope
	PanicOnInvalidScope = false
	defer func() { PanicOnInvalidScope = old }()
	var zero Scope
	id := "00000000-0000-0000-0000-000000000001"
	checks := map[string]error{}
	_, checks["ListConversations"] = s.ListConversations(ctx, zero, 10, nil)
	_, checks["CreateConversation"] = s.CreateConversation(ctx, zero, Conversation{})
	_, checks["GetConversation"] = s.GetConversation(ctx, zero, id)
	_, checks["UpdateConversation"] = s.UpdateConversation(ctx, zero, id, ConversationPatch{})
	checks["DeleteConversation"] = s.DeleteConversation(ctx, zero, id)
	_, _, checks["ListMessagesPage"] = s.ListMessagesPage(ctx, zero, id, 10, "")
	_, checks["GetMessageParts"] = s.GetMessageParts(ctx, zero, id)
	_, checks["CreateAttachment"] = s.CreateAttachment(ctx, zero, NewAttachment{Kind: AttachmentUpload, ObjectKey: "k", MimeType: "image/png", Filename: "x", SizeBytes: 1, SHA256: "x"})
	_, checks["GetAttachment"] = s.GetAttachment(ctx, zero, id)
	_, checks["StartTurn"] = s.StartTurn(ctx, StartTurnParams{ConversationID: id})
	_, checks["ListGuestConversations"] = s.ListGuestConversations(ctx, zero, "", 10, nil)
	for name, err := range checks {
		if !errors.Is(err, ErrInvalidScope) {
			t.Errorf("%s with a zero scope: %v", name, err)
		}
	}
	// The read-only link scope cannot change anything.
	l, _ := newLink(t, s, testPolicy(), nil)
	ro := LinkReadScope(l.ID)
	if _, err := s.CreateConversation(ctx, ro, Conversation{}); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("create: %v", err)
	}
	if _, err := s.UpdateConversation(ctx, ro, id, ConversationPatch{}); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("update: %v", err)
	}
	if err := s.DeleteConversation(ctx, ro, id); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("delete: %v", err)
	}
	if _, err := s.CreateAttachment(ctx, ro, NewAttachment{Kind: AttachmentUpload, ObjectKey: "k2", MimeType: "image/png", Filename: "x", SizeBytes: 1, SHA256: "x"}); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("attach: %v", err)
	}
	// A turn's kind and scope must agree.
	_, sc := newSession(t, s, l.ID)
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: sc, ConversationID: id}); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("guest scope without Guest: %v", err)
	}
	if _, err := s.StartTurn(ctx, StartTurnParams{Scope: OwnerScope(), Guest: &GuestTurnParams{Plan: simplePlan}, ConversationID: id}); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("owner scope with Guest: %v", err)
	}
	// A guest may not set a system prompt.
	c := newConv(t, s, sc)
	sp := "x"
	if _, err := s.UpdateConversation(ctx, sc, c.ID, ConversationPatch{SystemPrompt: &sp}); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("guest system prompt: %v", err)
	}
	// A zero scope panics in tests by default.
	PanicOnInvalidScope = true
	func() {
		defer func() {
			if recover() == nil {
				t.Error("zero scope did not panic in a test binary")
			}
		}()
		_, _ = s.ListConversations(ctx, zero, 1, nil)
	}()
}

func TestShareCompositeForeignKeys(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	l1, _ := newLink(t, s, testPolicy(), nil)
	l2, _ := newLink(t, s, testPolicy(), nil)
	g1, sc1 := newSession(t, s, l1.ID)
	g2, sc2 := newSession(t, s, l1.ID)
	fk := func(err error) bool {
		var pe *pgconn.PgError
		return errors.As(err, &pe) && (pe.Code == "23503" || pe.Code == "23514")
	}
	// A conversation cannot pair a session with another link.
	_, err := pool.Exec(ctx, "INSERT INTO conversations (link_id, guest_session_id) VALUES ($1, $2)", l2.ID, g1.ID)
	if !fk(err) {
		t.Fatalf("session of link 1 with link 2: %v", err)
	}
	// Half a scope is refused.
	if _, err := pool.Exec(ctx, "INSERT INTO conversations (link_id) VALUES ($1)", l1.ID); !fk(err) {
		t.Fatalf("link without session: %v", err)
	}
	// A guest attachment cannot be bound to another session's conversation.
	c2 := newConv(t, s, sc2)
	a, err := s.CreateAttachment(ctx, sc1, NewAttachment{Kind: AttachmentUpload, ObjectKey: "fk-a", MimeType: "image/png", Filename: "a", SizeBytes: 1, SHA256: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE attachments SET conversation_id = $1 WHERE id = $2", c2.ID, a.ID); !fk(err) {
		t.Fatalf("bound to another session's conversation: %v", err)
	}
	// CreateAttachment derives the scope from the conversation: another
	// session's conversation is not found.
	if _, err := s.CreateAttachment(ctx, sc1, NewAttachment{ConversationID: c2.ID, Kind: AttachmentUpload, ObjectKey: "fk-b", MimeType: "image/png", Filename: "b", SizeBytes: 1, SHA256: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("attach to another session's conversation: %v", err)
	}
	_ = g2
}

func TestShareOwnerNeverSeesGuestRows(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	l, _ := newLink(t, s, testPolicy(), nil)
	_, sc := newSession(t, s, l.ID)
	_, other := newSession(t, s, l.ID)
	gc := newConv(t, s, sc)
	if gc.GuestSessionID == nil || gc.SystemPrompt != "" {
		t.Fatalf("%+v", gc)
	}
	turn, err := guestTurn(ctx, s, sc, gc.ID, "guest secret text")
	if err != nil {
		t.Fatal(err)
	}
	ga, err := s.CreateAttachment(ctx, sc, NewAttachment{ConversationID: gc.ID, Kind: AttachmentUpload, ObjectKey: "g-a", MimeType: "image/png", Filename: "a", SizeBytes: 1, SHA256: "x"})
	if err != nil {
		t.Fatal(err)
	}
	oc := newConv(t, s, OwnerScope())

	for name, sc := range map[string]Scope{"owner": OwnerScope(), "other guest": other} {
		cs, err := s.ListConversations(ctx, sc, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			if c.ID == gc.ID {
				t.Fatalf("%s lists the guest conversation", name)
			}
		}
		if _, err := s.GetConversation(ctx, sc, gc.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s get: %v", name, err)
		}
		title := "x"
		if _, err := s.UpdateConversation(ctx, sc, gc.ID, ConversationPatch{Title: &title}); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s update: %v", name, err)
		}
		if err := s.DeleteConversation(ctx, sc, gc.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s delete: %v", name, err)
		}
		if ms, _, err := s.ListMessagesPage(ctx, sc, gc.ID, 10, ""); err != nil || len(ms) != 0 {
			t.Errorf("%s messages: %d %v", name, len(ms), err)
		}
		if _, err := s.GetMessageParts(ctx, sc, turn.Assistant.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s parts: %v", name, err)
		}
		if _, err := s.GetAttachment(ctx, sc, ga.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s attachment: %v", name, err)
		}
	}
	// The guest does not see the owner's conversation.
	if _, err := s.GetConversation(ctx, sc, oc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("guest sees owner conversation: %v", err)
	}
	// The owner's read-only view of the link sees the guest data.
	ro := LinkReadScope(l.ID)
	if _, err := s.GetConversation(ctx, ro, gc.ID); err != nil {
		t.Fatal(err)
	}
	if ms, _, err := s.ListMessagesPage(ctx, ro, gc.ID, 10, ""); err != nil || len(ms) != 2 {
		t.Fatalf("read view messages: %d %v", len(ms), err)
	}
	if _, err := s.GetAttachment(ctx, ro, ga.ID); err != nil {
		t.Fatal(err)
	}
	if cs, err := s.ListGuestConversations(ctx, ro, "", 10, nil); err != nil || len(cs) != 1 || cs[0].SessionID != *gc.GuestSessionID {
		t.Fatalf("%+v %v", cs, err)
	}
	// Mixed versions (rollback floor): the owner SQL of a release before
	// the scope refactor lists guest rows; the current one does not.
	rows, err := pool.Query(ctx, "SELECT id::text FROM conversations ORDER BY updated_at DESC")
	if err != nil {
		t.Fatal(err)
	}
	ids, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	found := false
	for _, id := range ids {
		found = found || id == gc.ID
	}
	if !found {
		t.Fatal("the pre-floor query should expose the guest row (this is why the rollback floor exists)")
	}
}

func TestShareAtomicDraftBinding(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	l, _ := newLink(t, s, testPolicy(), nil)
	_, scA := newSession(t, s, l.ID)
	_, scB := newSession(t, s, l.ID)
	draft := func(sc Scope, key string) string {
		a, err := s.CreateAttachment(ctx, sc, NewAttachment{Kind: AttachmentUpload, ObjectKey: key, MimeType: "image/png", Filename: key, SizeBytes: 1, SHA256: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	ownerDraft, aDraft, bDraft := draft(OwnerScope(), "own"), draft(scA, "ga"), draft(scB, "gb")
	oc, ac := newConv(t, s, OwnerScope()), newConv(t, s, scA)
	send := func(sc Scope, conv string, ids ...string) error {
		p := StartTurnParams{Scope: sc, ConversationID: conv, Kind: TurnSend, UserContent: "x", AttachmentIDs: ids, StaleAfter: time.Minute,
			Resolve: func(Conversation) (string, string, error) { return "mock", "mock-fast", nil }}
		if sc.IsSession() {
			p.Guest = &GuestTurnParams{Plan: simplePlan}
		}
		_, err := s.StartTurn(ctx, p)
		return err
	}
	if err := send(OwnerScope(), oc.ID, aDraft); !errors.Is(err, ErrAttachmentGone) {
		t.Errorf("owner binds a guest draft: %v", err)
	}
	if err := send(scA, ac.ID, ownerDraft); !errors.Is(err, ErrAttachmentGone) {
		t.Errorf("guest binds the owner's draft: %v", err)
	}
	if err := send(scA, ac.ID, bDraft); !errors.Is(err, ErrAttachmentGone) {
		t.Errorf("guest binds another guest's draft: %v", err)
	}
	if err := send(scA, ac.ID, aDraft); err != nil {
		t.Errorf("guest binds its own draft: %v", err)
	}
	// Two conversations race for one draft: exactly one binds it.
	d := draft(OwnerScope(), "race")
	c1, c2 := newConv(t, s, OwnerScope()), newConv(t, s, OwnerScope())
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []string{c1.ID, c2.ID} {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = send(OwnerScope(), c, d) }()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrAttachmentGone) {
			t.Fatal(err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d bindings succeeded: %v", ok, errs)
	}
}

// --- lifecycle -------------------------------------------------------------------

func TestShareLinkLifecycle(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	ret := 720 * time.Hour
	exp := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	l, secret := newLink(t, s, testPolicy(), &exp)
	if l.PurgeAfter == nil || !l.PurgeAfter.Equal(exp.Add(ret)) {
		t.Fatalf("purge_after %v", l.PurgeAfter)
	}
	// Changing the expiry recomputes purge_after (none without expiry).
	l, err := s.UpdateLink(ctx, l.ID, LinkPatch{SetExpiry: true}, ret, "owner:x")
	if err != nil || l.ExpiresAt != nil || l.PurgeAfter != nil {
		t.Fatalf("%+v %v", l, err)
	}
	// A past expiry: expired at once (derived state).
	past := time.Now().Add(-time.Minute)
	l, _ = s.UpdateLink(ctx, l.ID, LinkPatch{SetExpiry: true, ExpiresAt: &past}, ret, "owner:x")
	if l.DisplayState(time.Now()) != LinkExpired {
		t.Fatalf("state %s", l.DisplayState(time.Now()))
	}
	var le *LinkExpiredError
	if _, err := s.VerifyLinkSecret(ctx, l.PublicID, secret); !errors.As(err, &le) {
		t.Fatalf("expired exchange: %v", err)
	}
	// Revoke: purge_after = now + retention; changes then need active.
	l, _ = s.UpdateLink(ctx, l.ID, LinkPatch{SetExpiry: true}, ret, "owner:x")
	l, err = s.RevokeLink(ctx, l.ID, ret, "owner:x")
	if err != nil || l.State != LinkRevoked || l.PurgeAfter == nil || time.Until(*l.PurgeAfter) < ret-time.Minute {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := s.UpdateLink(ctx, l.ID, LinkPatch{Policy: testPolicy().MustJSON()}, ret, "owner:x"); !errors.Is(err, ErrLinkNotActive) {
		t.Fatalf("policy of a revoked link: %v", err)
	}
	if _, err := s.RotateLink(ctx, l.ID, share.Hash(share.NewSecret()), false, "owner:x"); !errors.Is(err, ErrLinkNotActive) {
		t.Fatalf("rotate revoked: %v", err)
	}
	if _, err := s.VerifyLinkSecret(ctx, l.PublicID, secret); !errors.Is(err, ErrLinkRevoked) {
		t.Fatalf("revoked exchange: %v", err)
	}
	// Delete claim: irreversible; every write refused.
	l, err = s.DeleteLink(ctx, l.ID, "owner:x")
	if err != nil || l.State != LinkDeleting {
		t.Fatalf("%+v %v", l, err)
	}
	label := "y"
	if _, err := s.UpdateLink(ctx, l.ID, LinkPatch{Label: &label}, ret, "owner:x"); !errors.Is(err, ErrLinkNotActive) {
		t.Fatalf("label of a deleting link: %v", err)
	}
	if _, err := s.RevokeLink(ctx, l.ID, ret, "owner:x"); !errors.Is(err, ErrLinkNotActive) {
		t.Fatalf("revoke deleting: %v", err)
	}
	// Rotation with end_sessions revokes the sessions.
	l2, s2 := newLink(t, s, testPolicy(), nil)
	g, _ := newSession(t, s, l2.ID)
	if _, err := s.RotateLink(ctx, l2.ID, share.Hash(share.NewSecret()), true, "owner:x"); err != nil {
		t.Fatal(err)
	}
	if gs, _ := s.GetGuestSession(ctx, g.ID, l2.ID); gs.RevokedAt == nil {
		t.Fatal("session not revoked by rotate end_sessions")
	}
	if _, err := s.VerifyLinkSecret(ctx, l2.PublicID, s2); !errors.Is(err, ErrLinkNotFound) {
		t.Fatalf("old secret after rotate: %v", err)
	}
	// Unknown link and wrong secret give the same answer.
	if _, err := s.VerifyLinkSecret(ctx, share.NewLID(), share.NewSecret()); !errors.Is(err, ErrLinkNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	// Audit details never carry secrets or hashes.
	rows, _ := pool.Query(ctx, "SELECT detail::text FROM share_audit")
	details, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	h := share.Hash(s2)
	for _, d := range details {
		for _, bad := range []string{secret, s2, hex.EncodeToString(h), base64.StdEncoding.EncodeToString(h)} {
			if strings.Contains(d, bad) {
				t.Fatalf("audit detail leaks a secret or hash: %s", d)
			}
		}
	}
	if len(details) < 6 {
		t.Fatalf("audit rows %d", len(details))
	}
}

func TestShareDeletingBlocksWork(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	l, secret := newLink(t, s, testPolicy(), nil)
	g, sc := newSession(t, s, l.ID)
	c := newConv(t, s, sc)
	if _, err := s.DeleteLink(ctx, l.ID, "owner:x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyLinkSecret(ctx, l.PublicID, secret); !errors.Is(err, ErrLinkRevoked) {
		t.Errorf("exchange: %v", err)
	}
	if _, err := s.CreateGuestSession(ctx, l.ID, secret, share.Hash(share.NewSecret()), "", time.Hour, 0); !errors.Is(err, ErrLinkRevoked) {
		t.Errorf("session: %v", err)
	}
	if _, err := s.CreateConversation(ctx, sc, Conversation{}); !errors.Is(err, ErrLinkRevoked) {
		t.Errorf("conversation: %v", err)
	}
	if _, err := guestTurn(ctx, s, sc, c.ID, "x"); !errors.Is(err, ErrLinkRevoked) {
		t.Errorf("turn: %v", err)
	}
	var sfe *StorageFullError
	if err := s.ReserveShareStorage(ctx, l.ID, 10, 1<<30); !errors.As(err, &sfe) {
		t.Errorf("upload reservation: %v", err)
	}
	ok, err := s.GuestStreamAllowed(ctx, g.ID)
	if err != nil || ok {
		t.Errorf("watcher: %v %v", ok, err)
	}
	// The kill switch, too.
	l2, _ := newLink(t, s, testPolicy(), nil)
	g2, sc2 := newSession(t, s, l2.ID)
	c2 := newConv(t, s, sc2)
	_ = s.SetShareEnabled(ctx, false, "owner:x")
	if _, err := guestTurn(ctx, s, sc2, c2.ID, "x"); !errors.Is(err, ErrShareDisabled) {
		t.Errorf("turn with sharing off: %v", err)
	}
	if ok, _ := s.GuestStreamAllowed(ctx, g2.ID); ok {
		t.Error("watcher allows with sharing off")
	}
	_ = s.SetShareEnabled(ctx, true, "owner:x")
}

// --- metering ------------------------------------------------------------------

// secondStore is another pool on the same database (a second pod).
func secondStore(t *testing.T) *Store {
	t.Helper()
	pool, err := Open(context.Background(), testDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewStore(pool)
}

func TestShareReservationRaceTurns(t *testing.T) {
	_, s1 := shareSetup(t)
	s2 := secondStore(t)
	ctx := context.Background()
	p := testPolicy()
	p.Limits.Link.Turns = 5
	l, _ := newLink(t, s1, p, nil)
	const n = 20
	convs := make([]Conversation, n)
	scopes := make([]Scope, n)
	for i := range convs {
		if i%5 == 0 {
			_, scopes[i] = newSession(t, s1, l.ID)
		} else {
			scopes[i] = scopes[i-i%5]
		}
		convs[i] = newConv(t, s1, scopes[i])
	}
	var ok, quota atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			st := s1
			if i%2 == 1 {
				st = s2
			}
			_, err := guestTurn(ctx, st, scopes[i], convs[i].ID, "hi")
			var qe *share.QuotaError
			switch {
			case err == nil:
				ok.Add(1)
			case errors.As(err, &qe) && qe.Metric == share.MetricTurns:
				quota.Add(1)
			default:
				t.Errorf("turn %d: %v", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok.Load() != 5 || quota.Load() != n-5 {
		t.Fatalf("ok %d quota %d", ok.Load(), quota.Load())
	}
	if c := linkCounters(t, s1, l.ID); c.TurnsReserved != 5 {
		t.Fatalf("reserved %d", c.TurnsReserved)
	}
}

func TestShareReservationRaceSearches(t *testing.T) {
	_, s1 := shareSetup(t)
	s2 := secondStore(t)
	ctx := context.Background()
	p := testPolicy()
	p.Limits.Link.WebSearches = 4
	p.Limits.Turn.MaxWebSearches = 3
	p.Limits.Session = share.SessionLimits{}
	l, _ := newLink(t, s1, p, nil)
	_, sc := newSession(t, s1, l.ID)
	c1, c2 := newConv(t, s1, sc), newConv(t, s1, sc)
	var wg sync.WaitGroup
	turns := make([]Turn, 2)
	for i, st := range []*Store{s1, s2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			turns[i], err = guestTurn(ctx, st, sc, []string{c1.ID, c2.ID}[i], "hi")
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	total := int64(0)
	for _, tr := range turns {
		if tr.Guest != nil {
			total += tr.Guest.Reservation.Searches
		}
	}
	if total != 4 {
		t.Fatalf("searches reserved %d, want exactly the 4 left", total)
	}
}

func TestShareConcurrencyAndRateWindows(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	p := testPolicy()
	p.Limits.Concurrency = share.Concurrency{SessionStreams: 1, LinkStreams: 2}
	l, _ := newLink(t, s, p, nil)
	_, a := newSession(t, s, l.ID)
	_, b := newSession(t, s, l.ID)
	_, c := newSession(t, s, l.ID)
	a1, a2 := newConv(t, s, a), newConv(t, s, a)
	if _, err := guestTurn(ctx, s, a, a1.ID, "x"); err != nil {
		t.Fatal(err)
	}
	var be *share.BusyError
	if _, err := guestTurn(ctx, s, a, a2.ID, "x"); !errors.As(err, &be) || be.Scope != share.ScopeSession {
		t.Fatalf("second stream of a session: %v", err)
	}
	if _, err := guestTurn(ctx, s, b, newConv(t, s, b).ID, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := guestTurn(ctx, s, c, newConv(t, s, c).ID, "x"); !errors.As(err, &be) || be.Scope != share.ScopeLink {
		t.Fatalf("third stream of the link: %v", err)
	}

	// Rate: two turns per minute per session (finished turns still count).
	p = testPolicy()
	two := int64(2)
	p.Limits.Rate = share.RateLimits{SessionTurnsPerMinute: &two}
	l2, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l2.ID)
	conv := newConv(t, s, sc)
	for i := 0; i < 2; i++ {
		tr, err := guestTurn(ctx, s, sc, conv.ID, "x")
		if err != nil {
			t.Fatal(err)
		}
		st := share.Settlement{UsageID: tr.Guest.UsageID, Outcome: "complete", Dispatched: true, UsageFinal: true, CountsTurn: true, Input: 10, Output: 10}
		if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "ok", Status: StatusComplete, Settlement: &st}); err != nil {
			t.Fatal(err)
		}
	}
	var re *share.RateError
	if _, err := guestTurn(ctx, s, sc, conv.ID, "x"); !errors.As(err, &re) || re.Scope != share.ScopeSession || re.RetryAfter < 1 || re.RetryAfter > 60 {
		t.Fatalf("third turn in a minute: %v", err)
	}
}

func TestShareSettlementPaths(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	l, _ := newLink(t, s, testPolicy(), nil)
	g, sc := newSession(t, s, l.ID)
	conv := newConv(t, s, sc)

	// Settled with the final write.
	tr, err := guestTurn(ctx, s, sc, conv.ID, "one")
	if err != nil {
		t.Fatal(err)
	}
	rsv := tr.Guest.Reservation
	if c := linkCounters(t, s, l.ID); c.TurnsReserved != 1 || c.InReserved != rsv.In || c.OutReserved != rsv.Out || c.SearchesReserved != rsv.Searches {
		t.Fatalf("reserved %+v rsv %+v", c, rsv)
	}
	st := share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 50, OutputTokens: 20, WebSearches: 1, Final: true}, Outcome: share.OutcomeComplete}, rsv)
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	c := linkCounters(t, s, l.ID)
	if !reservedZero(c) || c.TurnsUsed != 1 || c.InUsed != 50 || c.OutUsed != 20 || c.SearchesUsed != 1 {
		t.Fatalf("after final: %+v", c)
	}
	// Idempotent: settling again changes nothing.
	if err := s.SettleUsage(ctx, st); err != nil {
		t.Fatal(err)
	}
	if c2 := linkCounters(t, s, l.ID); c2 != c {
		t.Fatalf("double settlement: %+v", c2)
	}

	// The message was ended by someone else: ErrNotStreaming, settled alone.
	tr, _ = guestTurn(ctx, s, sc, conv.ID, "two")
	if _, err := pool.Exec(ctx, "UPDATE messages SET status = 'interrupted' WHERE id = $1", tr.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	st = share.Settle(share.TurnResult{Dispatched: true, Outcome: share.OutcomeLeaseLost}, tr.Guest.Reservation) // no usage: full charge
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusInterrupted, Settlement: &st}); !errors.Is(err, ErrNotStreaming) {
		t.Fatalf("finish: %v", err)
	}
	if c := linkCounters(t, s, l.ID); c.TurnsReserved != 1 {
		t.Fatal("rolled back finish must not settle")
	}
	if err := s.SettleUsage(ctx, st); err != nil {
		t.Fatal(err)
	}
	c = linkCounters(t, s, l.ID)
	if !reservedZero(c) || c.TurnsUsed != 2 || c.OutUsed != 20+tr.Guest.Reservation.Out {
		t.Fatalf("after lone settlement: %+v", c)
	}

	// Pre-dispatch failure: full refund, no turn.
	tr, _ = guestTurn(ctx, s, sc, conv.ID, "three")
	st = share.Settle(share.TurnResult{Dispatched: false}, tr.Guest.Reservation)
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusError, Error: "x", Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	if c2 := linkCounters(t, s, l.ID); !reservedZero(c2) || c2.TurnsUsed != 2 || c2.InUsed != c.InUsed {
		t.Fatalf("pre-dispatch refund: %+v", c2)
	}

	// A failed regenerate deletes its placeholder; the ledger row stays.
	tr, err = s.StartTurn(ctx, StartTurnParams{Scope: sc, Guest: &GuestTurnParams{Plan: simplePlan}, ConversationID: conv.ID,
		Kind: TurnRegenerate, StaleAfter: time.Minute, Resolve: func(Conversation) (string, string, error) { return "mock", "mock-fast", nil }})
	if err != nil {
		t.Fatal(err)
	}
	st = share.Settle(share.TurnResult{Dispatched: true, Rejected: true}, tr.Guest.Reservation)
	st.UsageID = tr.Guest.UsageID
	_, restored, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusError, Error: "429", Settlement: &st})
	if err != nil || !restored {
		t.Fatalf("restored %v %v", restored, err)
	}
	var status, outcome string
	if err := pool.QueryRow(ctx, "SELECT status, outcome FROM share_usage WHERE id = $1", tr.Guest.UsageID).Scan(&status, &outcome); err != nil || status != "settled" || outcome != share.OutcomeRejected {
		t.Fatalf("ledger row of a deleted placeholder: %s %s %v", status, outcome, err)
	}

	// Crash: a reserved turn whose message died is charged in full.
	tr, _ = guestTurn(ctx, s, sc, newConv(t, s, sc).ID, "crash")
	before := linkCounters(t, s, l.ID)
	if _, err := pool.Exec(ctx, "UPDATE messages SET status = 'interrupted', updated_at = now() - interval '3 minutes' WHERE id = $1", tr.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE share_usage SET created_at = now() - interval '3 minutes' WHERE id = $1", tr.Guest.UsageID); err != nil {
		t.Fatal(err)
	}
	n, err := s.SettleOrphans(ctx, 2*time.Minute, 50)
	if err != nil || n != 1 {
		t.Fatalf("orphans %d %v", n, err)
	}
	after := linkCounters(t, s, l.ID)
	r := tr.Guest.Reservation
	if !reservedZero(after) || after.TurnsUsed != before.TurnsUsed+1 || after.InUsed != before.InUsed+r.In || after.OutUsed != before.OutUsed+r.Out || after.SearchesUsed != before.SearchesUsed+r.Searches {
		t.Fatalf("crash charge: before %+v after %+v rsv %+v", before, after, r)
	}
	if n, _ := s.SettleOrphans(ctx, 2*time.Minute, 50); n != 0 {
		t.Fatal("a settled orphan was charged again")
	}

	// The recount from the ledger matches the live counters.
	sess := sessCounters(t, s, g.ID, l.ID)
	if err := s.RecalcShareCounters(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if got := linkCounters(t, s, l.ID); got.TurnsUsed != after.TurnsUsed || got.InUsed != after.InUsed || got.OutUsed != after.OutUsed ||
		got.SearchesUsed != after.SearchesUsed || !reservedZero(got) {
		t.Fatalf("recount link: %+v vs %+v", got, after)
	}
	if got := sessCounters(t, s, g.ID, l.ID); got.TurnsUsed != sess.TurnsUsed || got.OutUsed != sess.OutUsed || !reservedZero(got) {
		t.Fatalf("recount session: %+v vs %+v", got, sess)
	}
}

func TestShareTrueUpAndContinuationGate(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	p := testPolicy()
	p.Limits.Session = share.SessionLimits{}
	p.Limits.Link.InputTokens = 50_000
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	tr, err := guestTurn(ctx, s, sc, newConv(t, s, sc).ID, "x")
	if err != nil {
		t.Fatal(err)
	}
	id := tr.Guest.UsageID
	if err := adjustIn(ctx, s, id, 20_000, 0); err != nil {
		t.Fatal(err)
	}
	if c := linkCounters(t, s, l.ID); c.InReserved != 20_000 {
		t.Fatalf("true-up up: %d", c.InReserved)
	}
	if err := adjustIn(ctx, s, id, 800, 0); err != nil {
		t.Fatal(err)
	}
	if c := linkCounters(t, s, l.ID); c.InReserved != 800 {
		t.Fatalf("true-up down: %d", c.InReserved)
	}
	var ce *share.ContextBudgetError
	if err := adjustIn(ctx, s, id, 200_000, 0); !errors.As(err, &ce) {
		t.Fatalf("over the turn cap: %v", err)
	}
	var qe *share.QuotaError
	if err := s.ReserveContinuation(ctx, id, 800+49_500, 0); !errors.As(err, &qe) || qe.Scope != share.ScopeLink {
		t.Fatalf("continuation over quota: %v", err)
	}
	if c := linkCounters(t, s, l.ID); c.InReserved != 800 {
		t.Fatalf("refused continuation changed the reservation: %d", c.InReserved)
	}
	if err := s.ReserveContinuation(ctx, id, 5000, 4000); !errors.As(err, &qe) || qe.Scope != share.ScopeTurn {
		t.Fatalf("continuation over the turn cap: %v", err)
	}
	if err := s.ReserveContinuation(ctx, id, 1800, 0); err != nil {
		t.Fatal(err)
	}
	if c := linkCounters(t, s, l.ID); c.InReserved != 1800 {
		t.Fatalf("continuation: %d", c.InReserved)
	}
	// A revoked link refuses continuations (the gate fails closed).
	if _, err := s.RevokeLink(ctx, l.ID, time.Hour, "owner:x"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveContinuation(ctx, id, 1810, 0); !errors.Is(err, ErrLinkRevoked) {
		t.Fatalf("continuation on a revoked link: %v", err)
	}
	st := share.Settlement{UsageID: id, Outcome: share.OutcomeRevoked, Dispatched: true, CountsTurn: true, Input: 1800, Output: 10}
	if err := s.SettleUsage(ctx, st); err != nil {
		t.Fatal(err)
	}
}

// --- storage ---------------------------------------------------------------------

func TestShareStorageReleasedOnlyAfterDeletion(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	l, _ := newLink(t, s, testPolicy(), nil)
	_, sc := newSession(t, s, l.ID)
	conv := newConv(t, s, sc)
	const n = 1000
	if err := s.ReserveShareStorage(ctx, l.ID, n, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveStorage(ctx, n, 1<<40); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAttachment(ctx, sc, NewAttachment{ConversationID: conv.ID, Kind: AttachmentUpload, ObjectKey: "st-1", MimeType: "image/png", Filename: "a", SizeBytes: n, SHA256: "x"}); err != nil {
		t.Fatal(err)
	}
	counters := func() (link, guests, global int64) {
		link = linkCounters(t, s, l.ID).AttachBytes
		guests, _ = s.ShareStorageUsed(ctx)
		global, _ = s.StorageUsed(ctx)
		return
	}
	if a, b, c := counters(); a != n || b != n || c != n {
		t.Fatalf("reserved %d %d %d", a, b, c)
	}
	// Deleting the row only queues the object: nothing is released yet.
	if err := s.DeleteConversation(ctx, sc, conv.ID); err != nil {
		t.Fatal(err)
	}
	if a, b, c := counters(); a != n || b != n || c != n {
		t.Fatalf("released before the object was deleted: %d %d %d", a, b, c)
	}
	jobs, err := s.ClaimBlobDeletions(ctx, 10, time.Minute)
	if err != nil || len(jobs) != 1 || jobs[0].ShareLinkID == nil || !jobs[0].Guest {
		t.Fatalf("%+v %v", jobs, err)
	}
	// S3 deletion failed: still counted.
	if err := s.RetryBlobDeletion(ctx, jobs[0], "s3 down"); err != nil {
		t.Fatal(err)
	}
	if a, b, c := counters(); a != n || b != n || c != n {
		t.Fatalf("released after a failed deletion: %d %d %d", a, b, c)
	}
	// Deleted: released everywhere.
	if err := s.CompleteBlobDeletion(ctx, jobs[0]); err != nil {
		t.Fatal(err)
	}
	if a, b, c := counters(); a != 0 || b != 0 || c != 0 {
		t.Fatalf("not released after deletion: %d %d %d", a, b, c)
	}
	// Quotas: the link's, then the guests' total.
	var sfe *StorageFullError
	if err := s.ReserveShareStorage(ctx, l.ID, 200<<20, 1<<40); !errors.As(err, &sfe) || sfe.Scope != StorageLink {
		t.Fatalf("link quota: %v", err)
	}
	if err := s.ReserveShareStorage(ctx, l.ID, 10, 5); !errors.As(err, &sfe) || sfe.Scope != StorageGuests {
		t.Fatalf("guests quota: %v", err)
	}
	if a, b, _ := counters(); a != 0 || b != 0 {
		t.Fatalf("a refused reservation left bytes: %d %d", a, b)
	}
	// The recount includes queued deletions.
	if _, err := pool.Exec(ctx, "INSERT INTO blob_deletions (target, ref, size_bytes, share_link_id, guest) VALUES ('s3', 'q', 7, $1, true)", l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecalcStorage(ctx); err != nil {
		t.Fatal(err)
	}
	if a, b, c := counters(); a != 7 || b != 7 || c != 7 {
		t.Fatalf("recount: %d %d %d", a, b, c)
	}
}

// --- purge -------------------------------------------------------------------------

func TestSharePurge(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	pp := testPolicy()
	pp.Limits.Session = share.SessionLimits{}
	l, _ := newLink(t, s, pp, nil)
	_, sc := newSession(t, s, l.ID)
	for i := 0; i < purgeBatch+7; i++ {
		c := newConv(t, s, sc)
		if _, err := s.CreateAttachment(ctx, sc, NewAttachment{ConversationID: c.ID, Kind: AttachmentUpload, ObjectKey: "p-" + strconv.Itoa(i), MimeType: "image/png", Filename: "a", SizeBytes: 1, SHA256: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateAttachment(ctx, sc, NewAttachment{Kind: AttachmentUpload, ObjectKey: "p-draft", MimeType: "image/png", Filename: "d", SizeBytes: 1, SHA256: "x"}); err != nil {
		t.Fatal(err)
	}
	// A live stream holds the purge off.
	tr, err := guestTurn(ctx, s, sc, newConv(t, s, sc).ID, "x")
	if err != nil {
		t.Fatal(err)
	}
	// Discovery: past purge_after -> deleting.
	if _, err := pool.Exec(ctx, "UPDATE share_links SET purge_after = now() - interval '1 second' WHERE id = $1", l.ID); err != nil {
		t.Fatal(err)
	}
	ids, err := s.ClaimExpiredLinks(ctx)
	if err != nil || len(ids) != 1 || ids[0] != l.ID {
		t.Fatalf("claim %v %v", ids, err)
	}
	if done, err := s.PurgeLink(ctx, l.ID, time.Minute); err != nil || done {
		t.Fatalf("purged with a live stream: %v %v", done, err)
	}
	st := share.Settlement{UsageID: tr.Guest.UsageID, Outcome: share.OutcomeRevoked, Dispatched: true, CountsTurn: true}
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusInterrupted, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	done, err := s.PurgeLink(ctx, l.ID, time.Minute)
	if err != nil || !done {
		t.Fatalf("purge %v %v", done, err)
	}
	for _, q := range []string{
		"SELECT count(*) FROM conversations WHERE link_id = $1", "SELECT count(*) FROM attachments WHERE link_id = $1",
		"SELECT count(*) FROM guest_sessions WHERE link_id = $1", "SELECT count(*) FROM share_links WHERE id = $1",
		"SELECT count(*) FROM share_usage WHERE link_id = $1",
	} {
		var n int
		if err := pool.QueryRow(ctx, q, l.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: %d %v", q, n, err)
		}
	}
	var queued int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM blob_deletions WHERE share_link_id = $1", l.ID).Scan(&queued)
	if queued != purgeBatch+8 {
		t.Fatalf("queued deletions %d", queued)
	}
	var purged int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM share_audit WHERE link_id = $1 AND action IN ('link.purge_claim', 'link.purged')", l.ID).Scan(&purged)
	if purged != 2 {
		t.Fatalf("audit rows %d", purged)
	}

	// The purge re-checks the state: an active link is never purged.
	l2, _ := newLink(t, s, testPolicy(), nil)
	if done, err := s.PurgeLink(ctx, l2.ID, time.Minute); err != nil || done {
		t.Fatalf("active link purged: %v %v", done, err)
	}
	// Sessions past expiry + retention are deleted with their data.
	g, sc2 := newSession(t, s, l2.ID)
	newConv(t, s, sc2)
	if _, err := pool.Exec(ctx, "UPDATE guest_sessions SET expires_at = now() - interval '31 days' WHERE id = $1", g.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PurgeExpiredSessions(ctx, 30*24*time.Hour, time.Minute, 10); err != nil || n != 1 {
		t.Fatalf("session purge %d %v", n, err)
	}
	var left int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM conversations WHERE guest_session_id = $1", g.ID).Scan(&left)
	if left != 0 {
		t.Fatalf("conversations of a purged session: %d", left)
	}
}

// --- lock order ----------------------------------------------------------------

// TestShareDeadlockFreedom runs bindings, GC, guest turns with settlement,
// conversation deletion, upload reservations, deletion completion, counter
// and storage recounts, orphan settlement and purges at once on two pools
// and requires no deadlock (SQLSTATE 40P01). SHARE_STRESS_SECONDS sets the
// duration (default 12).
func TestShareDeadlockFreedom(t *testing.T) {
	_, s1 := shareSetup(t)
	s2 := secondStore(t)
	secs := 12
	if v, err := strconv.Atoi(os.Getenv("SHARE_STRESS_SECONDS")); err == nil && v > 0 {
		secs = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(secs)*time.Second)
	defer cancel()
	p := testPolicy()
	p.Limits.Link.Turns, p.Limits.Link.InputTokens, p.Limits.Link.OutputTokens = 1e6, 1e10, 1e9
	p.Limits.Session = share.SessionLimits{}
	p.Limits.Link.AttachBytes = 1 << 30
	l, _ := newLink(t, s1, p, nil)
	_, sc := newSession(t, s1, l.ID)
	var deadlocks, ops atomic.Int64
	// checkAt counts an operation; op is a label for the report.
	checkAt := func(op int, err error) {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "40P01" {
			deadlocks.Add(1)
			t.Errorf("deadlock at op %d: %v\n%s\n%s", op, err, pe.Detail, pe.Where)
		}
		ops.Add(1)
	}
	var wg sync.WaitGroup
	// SHARE_STRESS_GROUPS selects worker groups by number for bisection
	// (e.g. "13"; default all): 1 turns, 2 uploads, 3 maintenance.
	groups := os.Getenv("SHARE_STRESS_GROUPS")
	group := 0
	worker := func(fn func(st *Store, i int)) {
		group++
		if groups != "" && !strings.Contains(groups, strconv.Itoa(group)) {
			return
		}
		for w := 0; w < 2; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				st := []*Store{s1, s2}[w]
				for i := 0; ctx.Err() == nil; i++ {
					fn(st, i)
				}
			}()
		}
	}
	bg := context.Background()
	var keyN atomic.Int64
	key := func() string { return fmt.Sprintf("dl-%d", keyN.Add(1)) }
	// Guest turns with a draft binding, settled in the final write.
	worker(func(st *Store, i int) {
		c, err := st.CreateConversation(bg, sc, Conversation{})
		checkAt(43, err)
		if err != nil {
			return
		}
		a, err := st.CreateAttachment(bg, sc, NewAttachment{Kind: AttachmentUpload, ObjectKey: key(), MimeType: "image/png", Filename: "a", SizeBytes: 3, SHA256: "x"})
		checkAt(48, err)
		if err != nil {
			return
		}
		tr, err := st.StartTurn(bg, StartTurnParams{Scope: sc, Guest: &GuestTurnParams{Plan: simplePlan}, ConversationID: c.ID, Kind: TurnSend,
			UserContent: "x", AttachmentIDs: []string{a.ID}, StaleAfter: time.Minute,
			Resolve: func(Conversation) (string, string, error) { return "mock", "mock-fast", nil }})
		checkAt(55, err)
		if err != nil {
			return
		}
		checkAt(59, adjustIn(bg, st, tr.Guest.UsageID, 150, 0))
		checkAt(60, st.ReserveContinuation(bg, tr.Guest.UsageID, 160, 0))
		stl := share.Settlement{UsageID: tr.Guest.UsageID, Outcome: "complete", Dispatched: true, UsageFinal: true, CountsTurn: true, Input: 10, Output: 5}
		_, _, err = st.FinishMessage(bg, tr.Assistant.ID, MessageFinal{Content: "ok", Status: StatusComplete, Settlement: &stl})
		checkAt(63, err)
		if i%3 == 0 {
			checkAt(65, st.DeleteConversation(bg, sc, c.ID))
		}
	})
	// Upload reservations under the shared storage lock, released or kept.
	worker(func(st *Store, i int) {
		unlock, err := st.UploadGuard(bg)
		checkAt(71, err)
		if err != nil {
			return
		}
		defer unlock()
		if err := st.ReserveShareStorage(bg, l.ID, 3, 1<<40); err != nil {
			checkAt(77, err)
			return
		}
		checkAt(80, st.ReserveStorage(bg, 3, 1<<40))
		if i%2 == 0 {
			_, err = st.CreateAttachment(bg, sc, NewAttachment{Kind: AttachmentUpload, ObjectKey: key(), MimeType: "image/png", Filename: "u", SizeBytes: 3, SHA256: "x"})
			checkAt(83, err)
		} else {
			checkAt(85, st.ReleaseStorage(bg, 3))
			checkAt(86, st.ReleaseShareStorage(bg, l.ID, 3))
		}
	})
	// GC, deletion completion, recounts, orphans, claims and purges.
	worker(func(st *Store, i int) {
		_, err := st.CollectGarbage(bg, GCParams{UnboundAfter: time.Nanosecond, UploadAfter: time.Nanosecond, GeneratedAfter: time.Nanosecond, Limit: 20})
		checkAt(92, err)
		jobs, err := st.ClaimBlobDeletions(bg, 20, time.Second)
		checkAt(94, err)
		for _, j := range jobs {
			checkAt(96, st.CompleteBlobDeletion(bg, j))
		}
		if err := st.RecalcShareCounters(bg, l.ID); !errors.Is(err, ErrStorageBusy) {
			checkAt(99, err)
		}
		if _, err := st.RecalcStorage(bg); !errors.Is(err, ErrStorageBusy) {
			checkAt(102, err)
		}
		_, err = st.SettleOrphans(bg, 0, 10)
		checkAt(105, err)
		// A throwaway link deleted and purged meanwhile.
		plSecret := share.NewSecret()
		pl, err := st.CreateLink(bg, NewLink{PublicID: share.NewLID(), TokenHash: share.Hash(plSecret), Policy: p.MustJSON()}, time.Hour, "system")
		checkAt(108, err)
		if err == nil {
			g, err := st.CreateGuestSession(bg, pl.ID, plSecret, share.Hash(share.NewSecret()), "", time.Hour, 0)
			checkAt(111, err)
			if err == nil {
				psc := SessionScope(g.ID, pl.ID)
				pc, err := st.CreateConversation(bg, psc, Conversation{})
				checkAt(115, err)
				if err == nil {
					_, err = st.CreateAttachment(bg, psc, NewAttachment{ConversationID: pc.ID, Kind: AttachmentUpload, ObjectKey: key(), MimeType: "image/png", Filename: "p", SizeBytes: 1, SHA256: "x"})
					checkAt(118, err)
				}
			}
			_, err = st.DeleteLink(bg, pl.ID, "system")
			checkAt(122, err)
			_, err = st.PurgeLink(bg, pl.ID, time.Minute)
			checkAt(124, err)
		}
	})
	wg.Wait()
	if deadlocks.Load() != 0 {
		t.Fatalf("%d deadlocks in %d operations", deadlocks.Load(), ops.Load())
	}
	t.Logf("%d operations, no deadlock", ops.Load())
}

// --- migration onto 0007 data ------------------------------------------------------

// TestShareMigrationOnExistingData applies 0001–0007 to a fresh database,
// writes owner data, then migrates (0008): the owner data stays readable
// in the owner scope and has no guest scope.
func TestShareMigrationOnExistingData(t *testing.T) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, testDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := fmt.Sprintf("m0007_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Skipf("cannot create a database: %v", err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") }()
	dsn := strings.Replace(testDSN, "/test?", "/"+name+"?", 1)
	if dsn == testDSN {
		t.Skip("unexpected DSN shape")
	}
	pool, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ms, _ := loadMigrations(migrationsFS)
	if _, err := pool.Exec(ctx, "CREATE TABLE schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.version >= "0008" {
			break
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.sql); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", m.version)
			return err
		}); err != nil {
			t.Fatal(m.version, err)
		}
	}
	var cid string
	if err := pool.QueryRow(ctx, "INSERT INTO conversations (title, system_prompt) VALUES ('old', 'sys') RETURNING id::text").Scan(&cid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO messages (conversation_id, role, content) VALUES ($1, 'user', 'hello')", cid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO attachments (conversation_id, kind, object_key, mime_type, filename, size_bytes, sha256) VALUES ($1, 'upload', 'k', 'image/png', 'a', 1, 'x')", cid); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := NewStore(pool)
	c, err := s.GetConversation(ctx, OwnerScope(), cid)
	if err != nil || c.SystemPrompt != "sys" || c.GuestSessionID != nil || c.LinkID != nil {
		t.Fatalf("%+v %v", c, err)
	}
	if cs, err := s.ListConversations(ctx, OwnerScope(), 10, nil); err != nil || len(cs) != 1 {
		t.Fatalf("%+v %v", cs, err)
	}
	if ms, _, err := s.ListMessagesPage(ctx, OwnerScope(), cid, 10, ""); err != nil || len(ms) != 1 {
		t.Fatalf("%d %v", len(ms), err)
	}
	// The replaced trigger copies the (empty) attribution.
	if err := s.DeleteConversation(ctx, OwnerScope(), cid); err != nil {
		t.Fatal(err)
	}
	var link *string
	var guest bool
	if err := pool.QueryRow(ctx, "SELECT share_link_id::text, guest FROM blob_deletions WHERE ref = 'k'").Scan(&link, &guest); err != nil || link != nil || guest {
		t.Fatalf("trigger: %v %v %v", link, guest, err)
	}
}

// TestShareIncompleteSettlesCurrentReservation (review #2): an incomplete
// turn is charged the ledger's CURRENT reservation (after true-up and a
// continuation), not the snapshot taken when the turn started.
func TestShareIncompleteSettlesCurrentReservation(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	p := testPolicy()
	p.Limits.Session = share.SessionLimits{}
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	tr, err := guestTurn(ctx, s, sc, newConv(t, s, sc).ID, "x")
	if err != nil {
		t.Fatal(err)
	}
	id := tr.Guest.UsageID
	before := linkCounters(t, s, l.ID)
	if err := adjustIn(ctx, s, id, 4000, 0); err != nil { // reserve 4000
		t.Fatal(err)
	}
	stale := tr.Guest.Reservation
	stale.In = 4000
	if err := adjustIn(ctx, s, id, 1000, 0); err != nil { // true-up to 1000
		t.Fatal(err)
	}
	if err := s.ReserveContinuation(ctx, id, 21_000, 0); err != nil { // continuation +20000
		t.Fatal(err)
	}
	// Disconnect before the continuation's usage: incomplete.
	st := share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 900, InputFinal: true},
		Outcome: share.OutcomeInterrupted}, stale)
	st.UsageID = id
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusInterrupted, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	after := linkCounters(t, s, l.ID)
	if got := after.InUsed - before.InUsed; got != 21_000 {
		t.Fatalf("charged input %d, want the current reservation 21000", got)
	}
	if !reservedZero(after) {
		t.Fatalf("reserved left: %+v", after)
	}
	// Pre-dispatch and provider refusals keep their refunds.
	tr, _ = guestTurn(ctx, s, sc, newConv(t, s, sc).ID, "y")
	_ = adjustIn(ctx, s, tr.Guest.UsageID, 5000, 0)
	st = share.Settle(share.TurnResult{Dispatched: false}, tr.Guest.Reservation)
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusError, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	if c := linkCounters(t, s, l.ID); c.InUsed != after.InUsed || !reservedZero(c) {
		t.Fatalf("pre-dispatch charged: %+v", c)
	}
}

// TestShareRotateEndSessionsRace (review #3): an exchange that verified the
// old secret concurrently with a rotation (end_sessions) never leaves a
// live session behind.
func TestShareRotateEndSessionsRace(t *testing.T) {
	_, s1 := shareSetup(t)
	s2 := secondStore(t)
	ctx := context.Background()
	p := testPolicy()
	p.Limits.Link.Sessions = 1000
	for round := 0; round < 20; round++ {
		l, secret := newLink(t, s1, p, nil)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				st := []*Store{s1, s2}[i%2]
				_, _ = st.CreateGuestSession(ctx, l.ID, secret, share.Hash(share.NewSecret()), "", time.Hour, 0)
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s2.RotateLink(ctx, l.ID, share.Hash(share.NewSecret()), true, "owner:x"); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		gs, err := s1.ListSessions(ctx, l.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range gs {
			if g.RevokedAt == nil {
				t.Fatalf("round %d: a session of the old secret survived the rotation", round)
			}
		}
		// The old secret creates nothing any more.
		if _, err := s1.CreateGuestSession(ctx, l.ID, secret, share.Hash(share.NewSecret()), "", time.Hour, 0); !errors.Is(err, ErrLinkNotFound) {
			t.Fatalf("old secret after rotation: %v", err)
		}
	}
}

// TestShareLinkSessionRate: sessions per link per hour are capped across
// all clients.
func TestShareLinkSessionRate(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	l, secret := newLink(t, s, testPolicy(), nil)
	for i := 0; i < 3; i++ {
		if _, err := s.CreateGuestSession(ctx, l.ID, secret, share.Hash(share.NewSecret()), "", time.Hour, 3); err != nil {
			t.Fatal(err)
		}
	}
	var re *share.RateError
	if _, err := s.CreateGuestSession(ctx, l.ID, secret, share.Hash(share.NewSecret()), "", time.Hour, 3); !errors.As(err, &re) || re.Scope != share.ScopeLink {
		t.Fatalf("4th session in an hour: %v", err)
	}
}

// TestShareShrinkThenCancelChargesCurrentReservation (review follow-up): a
// true-up that shrinks the reservation 4,000 -> 1,000 followed by a
// cancellation charges the current 1,000, not the original 4,000.
func TestShareShrinkThenCancelChargesCurrentReservation(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	p := testPolicy()
	p.Limits.Session = share.SessionLimits{}
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	tr, err := guestTurn(ctx, s, sc, newConv(t, s, sc).ID, "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := adjustIn(ctx, s, tr.Guest.UsageID, 4000, 0); err != nil {
		t.Fatal(err)
	}
	original := tr.Guest.Reservation
	original.In = 4000
	if err := adjustIn(ctx, s, tr.Guest.UsageID, 1000, 0); err != nil {
		t.Fatal(err)
	}
	before := linkCounters(t, s, l.ID)
	st := share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 300, InputFinal: true},
		Outcome: share.OutcomeInterrupted}, original)
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusInterrupted, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	after := linkCounters(t, s, l.ID)
	if got := after.InUsed - before.InUsed; got != 1000 {
		t.Fatalf("charged input %d, want the current reservation 1000 (not the original 4000)", got)
	}
	if got := after.OutUsed - before.OutUsed; got != original.Out {
		t.Fatalf("charged output %d, want the reserved %d", got, original.Out)
	}
	if !reservedZero(after) {
		t.Fatalf("reserved left: %+v", after)
	}
}
