package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"ai-chat/internal/share"
)

// MessageFinal is the terminal state written when a stream ends.
type MessageFinal struct {
	Content      string
	Status       string
	Error        string
	ErrorKind    string // "" stores NULL
	InputTokens  *int
	OutputTokens *int
	// Parts (JSON array) replaces the stored parts; nil stores NULL.
	Parts []byte
	// ProviderRaw is the exact provider response for re-sending; nil = NULL.
	ProviderRaw []byte
	// Settlement (guest turns; nil for the owner) charges the turn's
	// reservation in the same transaction as the final write (design 3.5).
	Settlement *share.Settlement
}

// TurnKind selects what StartTurn does.
type TurnKind int

const (
	TurnSend       TurnKind = iota // append a user message, then an assistant placeholder
	TurnRegenerate                 // replace trailing assistant messages with a placeholder
	TurnEdit                       // replace the last user message (and its answers), then add a placeholder
)

// StartTurnParams configures StartTurn.
type StartTurnParams struct {
	ConversationID string
	Kind           TurnKind
	UserContent    string // TurnSend and TurnEdit
	// EditMessageID is the user message replaced by TurnEdit; it must be the
	// conversation's last user message (otherwise ErrCannotEdit).
	EditMessageID string
	// ProvisionalTitle is applied only while the title was never set (by the
	// user or the auto-title job) and the conversation has no title yet, or
	// when this turn writes the first user message (edit of the first one).
	// A provisional title does not mark the title as set.
	ProvisionalTitle string
	// StaleAfter: streaming messages without a heartbeat for this long are
	// considered dead (marked interrupted) instead of blocking the turn.
	StaleAfter time.Duration
	// ExpectedLastMessageID, if non-nil, must equal the id of the
	// conversation's current last message ("" for an empty conversation);
	// otherwise ErrStale and nothing is written.
	ExpectedLastMessageID *string
	// MaxBytes, if > 0, caps the conversation's size: the bytes of the
	// messages that stay visible plus UserContent. Above it:
	// ErrConversationTooLarge and nothing is written.
	MaxBytes int64
	// Resolve picks provider and model for the locked conversation. An error
	// aborts the turn (nothing is written) and is returned unchanged.
	Resolve func(Conversation) (provider, model string, err error)
	// AttachmentIDs are bound to the new user message (send/edit), in this
	// order: each must exist and be unbound (a draft upload) or already
	// belong to this conversation (ErrAttachmentGone otherwise). Uses the
	// attachment lock order (rows FOR UPDATE by id).
	AttachmentIDs []string
	// CheckAttachments, if set, checks the bound attachments of the new user
	// message against the resolved provider/model and the conversation (as
	// locked, before Settings is merged); an error aborts the turn (nothing
	// is written) and is returned unchanged.
	CheckAttachments func(conv Conversation, provider, model string, atts []AttachmentMeta) error
	// Settings (a partial JSON object) is merged into the conversation's
	// settings in the same transaction, like provider/model, so the turn
	// uses exactly the settings the client showed.
	Settings json.RawMessage
	// MaxAttachments / MaxAttachmentBytes cap one message's attachments
	// (0 = unlimited); above them ErrAttachmentLimit.
	MaxAttachments     int
	MaxAttachmentBytes int64
	// GeneratedMaxBytes caps a generated file bound to a user message (the
	// upload image limit; 0 = none). Generated files must also be raster
	// images with known dimensions (within the pixel limits).
	GeneratedMaxBytes int64
	// Supersede is a streaming assistant message that does not make the
	// conversation busy: a stream of this process whose client is gone and
	// that only stores its generated files; the caller cancels those once
	// this turn has started (it then finishes on its own).
	Supersede string
	// Scope addresses the conversation: OwnerScope for the owner (Guest
	// nil), a SessionScope for a guest turn (Guest set); anything else is
	// ErrInvalidScope.
	Scope Scope
	// Guest reserves the guest turn's quota inside the transaction
	// (design 3.2); nil for the owner.
	Guest *GuestTurnParams
}

// Turn is the result of StartTurn.
type Turn struct {
	Conversation Conversation
	User         *Message         // nil for regenerate
	Assistant    Message          // status streaming
	History      []HistoryMessage // conversation up to and including the last user message
	// Replaced lists the messages this turn hid (regenerate/edit); they are
	// deleted or restored when the turn finishes.
	Replaced []string
	// Guest is the guest turn's reservation (nil for the owner).
	Guest *GuestTurn
}

// StartTurn atomically begins a generation: it locks the conversation row,
// expires dead streams, refuses with ErrBusy if a live stream exists (and
// with ErrStale / ErrConversationTooLarge per the params), and writes the
// user message (send/edit) together with a new streaming assistant
// placeholder and the conversation update. Messages that the turn replaces
// (regenerate: the trailing assistant messages; edit: the last user message
// and everything after it) are only marked replaced (hidden) and point to
// the placeholder; FinishMessage deletes or restores them. Any error leaves
// the conversation unchanged.
func (s *Store) StartTurn(ctx context.Context, p StartTurnParams) (Turn, error) {
	switch {
	case p.Guest == nil && !p.Scope.IsOwner(), p.Guest != nil && !p.Scope.IsSession():
		if err := p.Scope.valid(true); err != nil {
			return Turn{}, err
		}
		return Turn{}, ErrInvalidScope
	}
	var t Turn
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// L2: the conversation row, within the scope.
		conv, err := getConversation(ctx, tx, p.Scope, p.ConversationID, true)
		if err != nil {
			return err
		}
		if p.Guest != nil && (conv.GuestSessionID == nil || conv.LinkID == nil ||
			*conv.GuestSessionID != p.Scope.sessionID || *conv.LinkID != p.Scope.linkID) {
			return ErrInvalidScope // the metering identity comes from the locked row
		}
		if _, err := markStale(ctx, tx, p.StaleAfter, conv.ID); err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM messages WHERE conversation_id = $1 AND status = 'streaming' AND id::text <> $2)",
			conv.ID, p.Supersede).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return ErrBusy
		}
		// Sizes only: the size limit is checked before the history (up to
		// MaxBytes of text) is loaded.
		sizes, err := listMessageSizes(ctx, tx, conv.ID)
		if err != nil {
			return err
		}
		if p.ExpectedLastMessageID != nil {
			last := ""
			if n := len(sizes); n > 0 {
				last = sizes[n-1].ID
			}
			if !strings.EqualFold(strings.TrimSpace(*p.ExpectedLastMessageID), last) {
				return ErrStale
			}
		}
		providerID, model, err := p.Resolve(conv)
		if err != nil {
			return err
		}

		var replaced []string
		kept := sizes
		switch p.Kind {
		case TurnSend, TurnEdit:
			if p.Kind == TurnEdit {
				idx := lastUserIndex(sizes)
				if idx < 0 || sizes[idx].ID != p.EditMessageID {
					return ErrCannotEdit
				}
				for _, m := range sizes[idx:] {
					replaced = append(replaced, m.ID)
				}
				kept = sizes[:idx]
			}
			if err := checkSize(kept, int64(len(p.UserContent)), p.MaxBytes); err != nil {
				return err
			}
		case TurnRegenerate:
			for len(kept) > 0 && kept[len(kept)-1].Role == RoleAssistant {
				replaced = append(replaced, kept[len(kept)-1].ID)
				kept = kept[:len(kept)-1]
			}
			if len(kept) == 0 || kept[len(kept)-1].Role != RoleUser {
				return ErrNothingToRegenerate
			}
			if err := checkSize(kept, 0, p.MaxBytes); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown turn kind %d", p.Kind)
		}
		msgs, err := listHistory(ctx, tx, conv.ID, replaced)
		if err != nil {
			return err
		}

		var prevTitle, turnTitle *string // provisional title change by this turn
		if p.Kind == TurnSend || p.Kind == TurnEdit {
			firstUser := lastUserIndex(msgs) < 0
			var parent *string
			if n := len(msgs); n > 0 {
				parent = &msgs[n-1].ID
			}
			u, err := createMessage(ctx, tx, Message{
				ConversationID: conv.ID, ParentID: parent, Role: RoleUser, Content: p.UserContent, Status: StatusComplete,
			})
			if err != nil {
				return err
			}
			if u.Attachments, err = bindAttachments(ctx, tx, conv.ID, conv.GuestSessionID, u.ID, p.AttachmentIDs, p.MaxAttachments, p.MaxAttachmentBytes, p.GeneratedMaxBytes); err != nil {
				return err
			}
			if p.CheckAttachments != nil && len(u.Attachments) > 0 {
				if err := p.CheckAttachments(conv, providerID, model, u.Attachments); err != nil {
					return err
				}
			}
			t.User = &u
			msgs = append(msgs, HistoryMessage{Message: u})
			title := p.ProvisionalTitle
			if title == "" {
				title = AttachmentsTitle(u.Attachments)
			}
			if !conv.TitleSet && title != "" && (conv.Title == "" || firstUser) && conv.Title != title {
				if _, err := tx.Exec(ctx, "UPDATE conversations SET title = $2 WHERE id = $1", conv.ID, title); err != nil {
					return err
				}
				prevTitle, turnTitle = &conv.Title, &title
			}
		}

		parent := msgs[len(msgs)-1].ID
		a, err := createMessage(ctx, tx, Message{
			ConversationID: conv.ID, ParentID: &parent, Role: RoleAssistant,
			Provider: providerID, Model: model, Status: StatusStreaming,
		})
		if err != nil {
			return err
		}
		if len(replaced) > 0 {
			if _, err := tx.Exec(ctx, "UPDATE messages SET replaced_at = clock_timestamp(), replaced_by = $2 WHERE id = ANY($1::uuid[])",
				replaced, a.ID); err != nil {
				return err
			}
			if prevTitle != nil {
				if _, err := tx.Exec(ctx, "UPDATE messages SET prev_title = $2, turn_title = $3 WHERE id = $1", a.ID, *prevTitle, *turnTitle); err != nil {
					return err
				}
			}
		}

		conv, err = updateConversation(ctx, tx, conv.ID, ConversationPatch{Provider: &providerID, Model: &model, Settings: p.Settings})
		if err != nil {
			return err
		}
		t = Turn{Conversation: conv, User: t.User, Assistant: a, History: msgs, Replaced: replaced}
		if p.Guest != nil {
			// L5 -> L6 -> L7, after the attachments (L4) and the placeholder.
			g, err := reserveGuestTurn(ctx, tx, p, conv, t, p.StaleAfter)
			if err != nil {
				return err
			}
			t.Guest = g
		}
		return nil
	})
	if err != nil {
		return Turn{}, err
	}
	return t, nil
}

// msgSize is a message's position and size for CONVERSATION_MAX_BYTES (text
// + parts). provider_raw is not counted: it is a re-send cache bounded by
// ProviderRawKeep and the turn budget, and the history falls back to text
// without it.
type msgSize struct {
	ID   string
	Role string
	Size int64
}

func (m msgSize) role() string { return m.Role }

// listMessageSizes returns the visible messages' ids, roles and sizes in
// order, without loading their content.
func listMessageSizes(ctx context.Context, q querier, conversationID string) ([]msgSize, error) {
	rows, err := q.Query(ctx, `SELECT id::text, role,
		octet_length(content) + coalesce(octet_length(parts::text), 0)
		FROM messages WHERE conversation_id = $1 AND replaced_at IS NULL ORDER BY created_at, id`, conversationID)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (msgSize, error) {
		var m msgSize
		err := r.Scan(&m.ID, &m.Role, &m.Size)
		return m, err
	})
}

// listHistory loads the visible messages except the excluded ones (the
// rows a turn replaces), with their raw frames and attachments.
func listHistory(ctx context.Context, q querier, conversationID string, exclude []string) ([]HistoryMessage, error) {
	if exclude == nil {
		exclude = []string{}
	}
	rows, err := q.Query(ctx, "SELECT "+historyCols+` FROM messages
		WHERE conversation_id = $1 AND replaced_at IS NULL AND NOT (id = ANY($2::uuid[])) ORDER BY created_at, id`,
		conversationID, exclude)
	if err != nil {
		return nil, notFound(err)
	}
	hs, err := pgx.CollectRows(rows, pgx.RowToStructByName[HistoryMessage])
	if err != nil {
		return nil, notFound(err)
	}
	ms := make([]*Message, len(hs))
	for i := range hs {
		ms[i] = &hs[i].Message
	}
	return hs, fillAttachmentsPtr(ctx, q, ms)
}

// checkSize enforces StartTurnParams.MaxBytes over the messages that stay
// visible plus the new user content.
func checkSize(msgs []msgSize, extra, maxBytes int64) error {
	if maxBytes <= 0 {
		return nil
	}
	total := extra
	for _, m := range msgs {
		total += m.Size
	}
	if total > maxBytes {
		return ErrConversationTooLarge
	}
	return nil
}

func lastUserIndex[T interface{ role() string }](msgs []T) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].role() == RoleUser {
			return i
		}
	}
	return -1
}

// SaveMessageProgress stores partial streamed content (text and display
// parts, nil = NULL) and renews the lease. It reports false if the message
// is no longer streaming (lease lost).
func (s *Store) SaveMessageProgress(ctx context.Context, id, content string, parts []byte) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		"UPDATE messages SET content = $2, parts = $3::jsonb, updated_at = clock_timestamp() WHERE id = $1 AND status = 'streaming'",
		id, content, jsonArg(parts))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// HeartbeatMessage renews the stream lease without changing content. It
// reports false if the message is no longer streaming.
func (s *Store) HeartbeatMessage(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		"UPDATE messages SET updated_at = clock_timestamp() WHERE id = $1 AND status = 'streaming'", id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// FinishMessage writes the terminal state of a streamed message and, in
// the same transaction, settles the messages its turn replaced (see
// settleReplaced). It only applies while the message is still streaming;
// otherwise ErrNotStreaming. restored reports that the replacement failed
// and the replaced messages were restored: the returned message (and, for
// an edit, the new user message) no longer exists.
func (s *Store) FinishMessage(ctx context.Context, id string, f MessageFinal) (m Message, restored bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Lock order: conversation row first, then messages (like StartTurn
		// and DeleteConversation), or settling could deadlock with a delete.
		if err := lockConversationOf(ctx, tx, id); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE messages SET
			content = $2, status = $3, error = $4, input_tokens = $5, output_tokens = $6,
			parts = $7::jsonb, provider_raw = $8, error_kind = NULLIF($9, ''), updated_at = clock_timestamp()
			WHERE id = $1 AND status = 'streaming' RETURNING `+msgCols,
			id, f.Content, f.Status, f.Error, f.InputTokens, f.OutputTokens, jsonArg(f.Parts), textArg(f.ProviderRaw), f.ErrorKind)
		if err != nil {
			return err
		}
		m, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Message])
		if errors.Is(notFound(err), ErrNotFound) {
			return ErrNotStreaming
		}
		if err != nil {
			return err
		}
		if f.ProviderRaw != nil {
			// Keep raw frames only for the most recent answers (older ones
			// are re-sent as text anyway, see api.BuildHistory).
			// Rows being replaced (hidden, deleted by settleReplaced on
			// success, restored with their raw on failure) neither count
			// nor lose theirs.
			rows, err := tx.Query(ctx, `UPDATE messages SET provider_raw = NULL
				WHERE conversation_id = $1 AND provider_raw IS NOT NULL AND replaced_at IS NULL AND id NOT IN (
					SELECT id FROM messages WHERE conversation_id = $1 AND provider_raw IS NOT NULL AND replaced_at IS NULL
					ORDER BY created_at DESC, id DESC LIMIT $2) RETURNING id::text`, m.ConversationID, ProviderRawKeep)
			if err != nil {
				return err
			}
			pruned, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			// Their generated files' provider copies are re-sent no more.
			if err := releaseProviderCopies(ctx, tx, pruned); err != nil {
				return err
			}
		} else if m.FileCount > 0 {
			// No raw frames: nothing re-sends this answer's provider copies.
			if err := releaseProviderCopies(ctx, tx, []string{m.ID}); err != nil {
				return err
			}
		}
		restored, err = settleReplaced(ctx, tx, m)
		if err != nil {
			return err
		}
		if f.Settlement != nil {
			// Same transaction as the final write: L5 -> L6 -> L7 after the
			// conversation and message rows.
			return settleTx(ctx, tx, *f.Settlement)
		}
		return nil
	})
	if err != nil {
		return Message{}, false, err
	}
	return m, restored, nil
}

// ProviderRawKeep is how many answers per conversation keep their raw
// provider frames (the newest; older ones are set to NULL when a new one is
// stored, and only these are re-sent verbatim).
const ProviderRawKeep = 4

// lockConversationOf locks the conversation of message id (ErrNotStreaming
// if the message or its conversation is gone).
func lockConversationOf(ctx context.Context, q querier, id string) error {
	var cid string
	err := q.QueryRow(ctx, `SELECT c.id FROM conversations c JOIN messages m ON m.conversation_id = c.id
		WHERE m.id = $1 FOR UPDATE OF c`, id).Scan(&cid)
	if errors.Is(notFound(err), ErrNotFound) {
		return ErrNotStreaming
	}
	return err
}

// settleReplaced resolves the rows replaced by the finished assistant
// message a. If the replacement succeeded they are deleted (no history of
// alternatives is kept, so storage stays bounded). Otherwise they are
// restored, and a itself is deleted, together with the new user message for
// an edit (the replaced rows then include a user message). It reports
// whether a restore happened; a turn that replaced nothing is left alone.
func settleReplaced(ctx context.Context, q querier, a Message) (bool, error) {
	if ReplacementSucceeded(a.Status, HasVisibleOutputRaw(a.Content, a.Parts, a.FileCount)) {
		_, err := q.Exec(ctx, "DELETE FROM messages WHERE replaced_by = $1", a.ID)
		return false, err
	}
	rows, err := q.Query(ctx, "UPDATE messages SET replaced_at = NULL, replaced_by = NULL WHERE replaced_by = $1 RETURNING role", a.ID)
	if err != nil {
		return false, err
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(roles) == 0 {
		return false, err
	}
	// A failed edit of the first message: put the old provisional title
	// back unless the title changed since (user, auto title, later turn).
	if _, err := q.Exec(ctx, `UPDATE conversations c SET title = m.prev_title FROM messages m
		WHERE m.id = $1 AND c.id = m.conversation_id AND m.prev_title IS NOT NULL
		  AND NOT c.title_set AND c.title = m.turn_title`, a.ID); err != nil {
		return false, err
	}
	drop := []string{a.ID}
	if slices.Contains(roles, RoleUser) && a.ParentID != nil {
		drop = append(drop, *a.ParentID) // the edited user message
	}
	_, err = q.Exec(ctx, "DELETE FROM messages WHERE id = ANY($1::uuid[])", drop)
	return err == nil, err
}

// markStale expires the conversation's dead streams and reconciles its
// replacements. The caller holds the conversation row lock.
func markStale(ctx context.Context, q querier, olderThan time.Duration, conversationID string) (int64, error) {
	rows, err := q.Query(ctx, `UPDATE messages SET status = 'interrupted', updated_at = clock_timestamp()
		WHERE conversation_id = $2 AND status = 'streaming'
		  AND updated_at < clock_timestamp() - make_interval(secs => $1) RETURNING id::text`,
		olderThan.Seconds(), conversationID)
	if err != nil {
		return 0, notFound(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, notFound(err)
	}
	// A crashed stream stores no raw frames: nothing re-sends the provider
	// copies of the files it published.
	if err := releaseProviderCopies(ctx, q, ids); err != nil {
		return 0, err
	}
	return int64(len(ids)), reconcileReplaced(ctx, q, conversationID)
}

// reconcileReplaced settles replacements whose placeholder is no longer
// streaming but still has hidden rows pointing at it: a crashed stream
// expired by the sweep, or one that a previous app version (which does not
// know replaced_at, e.g. during a rolling update) finished or expired
// without settling. Same keep-or-restore rule as FinishMessage. Hidden rows
// whose placeholder no longer exists are made visible again. The caller
// holds the conversation row lock.
func reconcileReplaced(ctx context.Context, q querier, conversationID string) error {
	rows, err := q.Query(ctx, "SELECT "+msgCols+` FROM messages a
		WHERE conversation_id = $1 AND status <> 'streaming'
		  AND EXISTS (SELECT 1 FROM messages r WHERE r.replaced_by = a.id)`, conversationID)
	if err != nil {
		return notFound(err)
	}
	ms, err := pgx.CollectRows(rows, pgx.RowToStructByName[Message])
	if err != nil {
		return notFound(err)
	}
	for _, m := range ms {
		if _, err := settleReplaced(ctx, q, m); err != nil {
			return err
		}
	}
	_, err = q.Exec(ctx, `UPDATE messages r SET replaced_at = NULL, replaced_by = NULL
		WHERE r.conversation_id = $1 AND r.replaced_by IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM messages a WHERE a.id = r.replaced_by)`, conversationID)
	return err
}

// MarkStaleStreaming flips streaming messages whose lease (updated_at
// heartbeat) is older than olderThan to "interrupted" — e.g. after a crash —
// and reconciles unsettled replacements (see reconcileReplaced).
// conversationID limits the sweep to one conversation ("" = all that need
// it). Each conversation is handled in its own transaction under its row
// lock.
func (s *Store) MarkStaleStreaming(ctx context.Context, olderThan time.Duration, conversationID string) (int64, error) {
	ids := []string{conversationID}
	if conversationID == "" {
		rows, err := s.pool.Query(ctx, `SELECT DISTINCT conversation_id::text FROM messages
			WHERE (status = 'streaming' AND updated_at < clock_timestamp() - make_interval(secs => $1))
			   OR replaced_by IS NOT NULL`, olderThan.Seconds())
		if err != nil {
			return 0, err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return 0, err
		}
	}
	var total int64
	for _, id := range ids {
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			// Global sweep / a conversation the caller already scoped.
			if _, err := getConversationAny(ctx, tx, id); err != nil {
				return err
			}
			n, err := markStale(ctx, tx, olderThan, id)
			total += n
			return err
		})
		if errors.Is(err, ErrNotFound) {
			continue // deleted meanwhile
		}
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
