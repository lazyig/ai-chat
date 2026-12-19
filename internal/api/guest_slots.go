package api

import (
	"context"
	"errors"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/share"
)

// Guest database slots (design 3.8, security review): guest requests other
// than turn streams (which have their own generation slots) may hold at
// most GuestDBConcurrency database operations at once, so guests never
// take the owner's pooled connections. A slot is held for one database
// call only — never while a request body is read or a response is
// transferred — so slow clients cannot occupy slots. Cleanup calls
// (releasing reservations, queueing deletions) are never limited.

// guestSlotsKey marks a request context whose database calls take a slot.
type guestSlotsKey struct{}

func withGuestSlots(ctx context.Context) context.Context {
	return context.WithValue(ctx, guestSlotsKey{}, true)
}

func usesGuestSlots(ctx context.Context) bool { return ctx.Value(guestSlotsKey{}) != nil }

// errGuestDBBusy: no guest database slot within guestDBWait (429 busy).
var errGuestDBBusy = errors.New("the server is busy; try again shortly")

// guestDBWait bounds the wait for a guest database slot.
const guestDBWait = 5 * time.Second

// slotStore wraps the store: the main calls of guest requests take a slot.
type slotStore struct {
	Store
	sem chan struct{}
}

func (s *slotStore) acquire(ctx context.Context) (func(), error) {
	if !usesGuestSlots(ctx) {
		return func() {}, nil
	}
	t := time.NewTimer(guestDBWait)
	defer t.Stop()
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem }, nil
	case <-t.C:
		return nil, errGuestDBBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func slot[T any](s *slotStore, ctx context.Context, fn func() (T, error)) (T, error) {
	release, err := s.acquire(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	defer release()
	return fn()
}

func (s *slotStore) AuthenticateGuest(ctx context.Context, publicID string, secretHash []byte) (db.GuestAuth, error) {
	return slot(s, ctx, func() (db.GuestAuth, error) { return s.Store.AuthenticateGuest(ctx, publicID, secretHash) })
}

func (s *slotStore) VerifyLinkSecret(ctx context.Context, publicID, secret string) (db.LinkForExchange, error) {
	return slot(s, ctx, func() (db.LinkForExchange, error) { return s.Store.VerifyLinkSecret(ctx, publicID, secret) })
}

func (s *slotStore) CreateGuestSession(ctx context.Context, linkID, linkSecret string, secretHash []byte, name string, ttl time.Duration, perHour int) (db.GuestSession, error) {
	return slot(s, ctx, func() (db.GuestSession, error) {
		return s.Store.CreateGuestSession(ctx, linkID, linkSecret, secretHash, name, ttl, perHour)
	})
}

func (s *slotStore) AppSignIn(ctx context.Context, p db.AppSignInParams) (db.AppSignInResult, error) {
	return slot(s, ctx, func() (db.AppSignInResult, error) { return s.Store.AppSignIn(ctx, p) })
}

func (s *slotStore) RenewDevice(ctx context.Context, deviceID string, ttl time.Duration) (time.Time, error) {
	return slot(s, ctx, func() (time.Time, error) { return s.Store.RenewDevice(ctx, deviceID, ttl) })
}

func (s *slotStore) SignOutDevice(ctx context.Context, publicID string, secretHash []byte) (bool, error) {
	return slot(s, ctx, func() (bool, error) { return s.Store.SignOutDevice(ctx, publicID, secretHash) })
}

func (s *slotStore) SetSessionDisplayName(ctx context.Context, sessionID, linkID, name string) (db.GuestSession, error) {
	return slot(s, ctx, func() (db.GuestSession, error) { return s.Store.SetSessionDisplayName(ctx, sessionID, linkID, name) })
}

func (s *slotStore) GuestQuota(ctx context.Context, sessionID, linkID string) (share.Quota, error) {
	return slot(s, ctx, func() (share.Quota, error) { return s.Store.GuestQuota(ctx, sessionID, linkID) })
}

func (s *slotStore) ListConversations(ctx context.Context, scope db.Scope, limit int, after *db.ConversationCursor) ([]db.ConversationSummary, error) {
	return slot(s, ctx, func() ([]db.ConversationSummary, error) { return s.Store.ListConversations(ctx, scope, limit, after) })
}

func (s *slotStore) CreateConversation(ctx context.Context, scope db.Scope, c db.Conversation) (db.Conversation, error) {
	return slot(s, ctx, func() (db.Conversation, error) { return s.Store.CreateConversation(ctx, scope, c) })
}

func (s *slotStore) GetConversation(ctx context.Context, scope db.Scope, id string) (db.Conversation, error) {
	return slot(s, ctx, func() (db.Conversation, error) { return s.Store.GetConversation(ctx, scope, id) })
}

func (s *slotStore) UpdateConversation(ctx context.Context, scope db.Scope, id string, p db.ConversationPatch) (db.Conversation, error) {
	return slot(s, ctx, func() (db.Conversation, error) { return s.Store.UpdateConversation(ctx, scope, id, p) })
}

func (s *slotStore) DeleteConversation(ctx context.Context, scope db.Scope, id string) error {
	_, err := slot(s, ctx, func() (struct{}, error) { return struct{}{}, s.Store.DeleteConversation(ctx, scope, id) })
	return err
}

func (s *slotStore) MarkStaleStreaming(ctx context.Context, olderThan time.Duration, conversationID string) (int64, error) {
	return slot(s, ctx, func() (int64, error) { return s.Store.MarkStaleStreaming(ctx, olderThan, conversationID) })
}

func (s *slotStore) ListMessagesPage(ctx context.Context, scope db.Scope, conversationID string, limit int, before string) ([]db.Message, bool, error) {
	type page struct {
		ms   []db.Message
		more bool
	}
	p, err := slot(s, ctx, func() (page, error) {
		ms, more, err := s.Store.ListMessagesPage(ctx, scope, conversationID, limit, before)
		return page{ms, more}, err
	})
	return p.ms, p.more, err
}

func (s *slotStore) GetMessageParts(ctx context.Context, scope db.Scope, id string) ([]byte, error) {
	return slot(s, ctx, func() ([]byte, error) { return s.Store.GetMessageParts(ctx, scope, id) })
}

func (s *slotStore) GetAttachment(ctx context.Context, scope db.Scope, id string) (db.StoredAttachment, error) {
	return slot(s, ctx, func() (db.StoredAttachment, error) { return s.Store.GetAttachment(ctx, scope, id) })
}

func (s *slotStore) CreateAttachment(ctx context.Context, scope db.Scope, n db.NewAttachment) (db.AttachmentMeta, error) {
	return slot(s, ctx, func() (db.AttachmentMeta, error) { return s.Store.CreateAttachment(ctx, scope, n) })
}

func (s *slotStore) ReserveShareStorage(ctx context.Context, linkID string, n, guestQuota int64) error {
	_, err := slot(s, ctx, func() (struct{}, error) { return struct{}{}, s.Store.ReserveShareStorage(ctx, linkID, n, guestQuota) })
	return err
}

func (s *slotStore) ReserveStorage(ctx context.Context, n, quota int64) error {
	_, err := slot(s, ctx, func() (struct{}, error) { return struct{}{}, s.Store.ReserveStorage(ctx, n, quota) })
	return err
}
