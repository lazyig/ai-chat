package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"ai-chat/internal/share"
)

// Conversation is a row of the conversations table.
type Conversation struct {
	ID           string `json:"id" db:"id"`
	Title        string `json:"title" db:"title"`
	TitleSet     bool   `json:"-" db:"title_set"`
	Provider     string `json:"provider" db:"provider"`
	Model        string `json:"model" db:"model"`
	SystemPrompt string `json:"system_prompt" db:"system_prompt"`
	// Settings holds the per-conversation tool/thinking settings (JSON
	// object, "{}" by default; see api.ConversationSettings).
	Settings  json.RawMessage `json:"settings" db:"settings"`
	CreatedAt time.Time       `json:"created_at" db:"created_at"`
	UpdatedAt time.Time       `json:"updated_at" db:"updated_at"`
	// LinkID / GuestSessionID are the scope of a guest conversation (nil
	// for the owner's). Never serialized.
	LinkID         *string `json:"-" db:"link_id"`
	GuestSessionID *string `json:"-" db:"guest_session_id"`
}

// IsGuest reports a guest conversation.
func (c Conversation) IsGuest() bool { return c.GuestSessionID != nil }

// ConversationSummary is the list projection of a conversation (no system
// prompt, which can be large).
type ConversationSummary struct {
	ID        string    `json:"id" db:"id"`
	Title     string    `json:"title" db:"title"`
	TitleSet  bool      `json:"-" db:"title_set"`
	Provider  string    `json:"provider" db:"provider"`
	Model     string    `json:"model" db:"model"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// ConversationPatch holds optional fields for UpdateConversation. Setting
// Title (even to "") marks the title as set. Settings (a JSON object) is
// merged key by key into the stored settings.
type ConversationPatch struct {
	Title        *string
	Provider     *string
	Model        *string
	SystemPrompt *string
	Settings     json.RawMessage
}

// ConversationCursor is a position in the conversation list (keyset
// pagination over updated_at DESC, id DESC).
type ConversationCursor struct {
	UpdatedAt time.Time
	ID        string
}

// ListConversations returns the scope's conversations, most recently
// updated first (ties by id, descending). limit <= 0 returns all; after, if
// non-nil, returns only rows strictly after that position.
func (s *Store) ListConversations(ctx context.Context, scope Scope, limit int, after *ConversationCursor) ([]ConversationSummary, error) {
	cond, args, err := scope.sqlCond("c", 1, false)
	if err != nil {
		return nil, err
	}
	sql := "SELECT " + prefixed(summaryCols, "c") + " FROM conversations c WHERE " + cond
	if after != nil {
		sql += fmt.Sprintf(" AND (c.updated_at, c.id) < ($%d, $%d)", len(args)+1, len(args)+2)
		args = append(args, after.UpdatedAt, after.ID)
	}
	sql += " ORDER BY c.updated_at DESC, c.id DESC"
	if limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, notFound(err)
	}
	cs, err := pgx.CollectRows(rows, pgx.RowToStructByName[ConversationSummary])
	return cs, notFound(err)
}

// CreateConversation inserts a conversation in the scope. ID, TitleSet and
// timestamps are ignored; a non-empty title counts as set. A guest
// conversation never stores a system prompt (the link's fixed prompt is
// applied per turn) and counts toward the session's conversation quota
// (*share.QuotaError beyond it): the session row is updated first (L5),
// then the conversation inserted (design 4).
func (s *Store) CreateConversation(ctx context.Context, scope Scope, c Conversation) (Conversation, error) {
	if err := scope.valid(true); err != nil {
		return Conversation{}, err
	}
	if scope.IsOwner() {
		rows, err := s.pool.Query(ctx,
			"INSERT INTO conversations (title, title_set, provider, model, system_prompt, settings) VALUES ($1, $1 <> '', $2, $3, $4, COALESCE($5::jsonb, '{}'::jsonb)) RETURNING "+convCols,
			c.Title, c.Provider, c.Model, c.SystemPrompt, jsonArg(c.Settings))
		if err != nil {
			return Conversation{}, err
		}
		return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Conversation])
	}
	var out Conversation
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var raw []byte
		var state string
		var expired bool
		err := tx.QueryRow(ctx, `SELECT policy, state, expires_at IS NOT NULL AND expires_at <= now() FROM share_links WHERE id = $1`,
			scope.linkID).Scan(&raw, &state, &expired)
		if err != nil {
			return notFound(err)
		}
		if state != LinkActive || expired {
			return ErrLinkRevoked
		}
		pol, err := share.ParseStored(raw)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE guest_sessions SET conversations_created = conversations_created + 1
			WHERE id = $1 AND link_id = $2 AND revoked_at IS NULL AND ($3::bigint IS NULL OR conversations_created < $3)`,
			scope.sessionID, scope.linkID, pol.Limits.Session.Conversations)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return &share.QuotaError{Scope: share.ScopeSession, Metric: share.MetricConversations}
		}
		rows, err := tx.Query(ctx, `INSERT INTO conversations (title, title_set, provider, model, system_prompt, settings, link_id, guest_session_id)
			VALUES ($1, $1 <> '', $2, $3, '', COALESCE($4::jsonb, '{}'::jsonb), $5, $6) RETURNING `+convCols,
			c.Title, c.Provider, c.Model, jsonArg(c.Settings), scope.linkID, scope.sessionID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Conversation])
		return err
	})
	return out, err
}

func getConversation(ctx context.Context, q querier, scope Scope, id string, forUpdate bool) (Conversation, error) {
	cond, args, err := scope.sqlCond("c", 2, forUpdate)
	if err != nil {
		return Conversation{}, err
	}
	sql := "SELECT " + prefixed(convCols, "c") + " FROM conversations c WHERE c.id = $1 AND " + cond
	if forUpdate {
		sql += " FOR UPDATE"
	}
	rows, err := q.Query(ctx, sql, append([]any{id}, args...)...)
	if err != nil {
		return Conversation{}, notFound(err)
	}
	c, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Conversation])
	return c, notFound(err)
}

// getConversationAny locks a conversation already addressed through a
// scope earlier (its own turn's rows), whoever owns it.
func getConversationAny(ctx context.Context, q querier, id string) (Conversation, error) {
	rows, err := q.Query(ctx, "SELECT "+convCols+" FROM conversations WHERE id = $1 FOR UPDATE", id)
	if err != nil {
		return Conversation{}, notFound(err)
	}
	c, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Conversation])
	return c, notFound(err)
}

// GetConversation fetches one conversation of the scope.
func (s *Store) GetConversation(ctx context.Context, scope Scope, id string) (Conversation, error) {
	return getConversation(ctx, s.pool, scope, id, false)
}

// UpdateConversation applies non-nil fields of p to a conversation of the
// scope. It does not bump updated_at: the list is ordered by the last turn
// (StartTurn bumps it), so renaming or changing settings never moves a
// conversation. A guest scope cannot set the system prompt.
func (s *Store) UpdateConversation(ctx context.Context, scope Scope, id string, p ConversationPatch) (Conversation, error) {
	cond, args, err := scope.sqlCond("c", 7, true)
	if err != nil {
		return Conversation{}, err
	}
	if !scope.IsOwner() && p.SystemPrompt != nil {
		return Conversation{}, ErrInvalidScope
	}
	rows, err := s.pool.Query(ctx, `UPDATE conversations c SET
		title         = COALESCE($2, title),
		title_set     = title_set OR $2 IS NOT NULL,
		provider      = COALESCE($3, provider),
		model         = COALESCE($4, model),
		system_prompt = COALESCE($5, system_prompt),
		settings      = settings || COALESCE($6::jsonb, '{}'::jsonb)
		WHERE c.id = $1 AND `+cond+` RETURNING `+prefixed(convCols, "c"),
		append([]any{id, p.Title, p.Provider, p.Model, p.SystemPrompt, jsonArg(p.Settings)}, args...)...)
	if err != nil {
		return Conversation{}, notFound(err)
	}
	c, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Conversation])
	return c, notFound(err)
}

// updateConversation applies a turn's patch and bumps updated_at (the
// conversation's last activity).
func updateConversation(ctx context.Context, q querier, id string, p ConversationPatch) (Conversation, error) {
	rows, err := q.Query(ctx, `UPDATE conversations SET
		title         = COALESCE($2, title),
		title_set     = title_set OR $2 IS NOT NULL,
		provider      = COALESCE($3, provider),
		model         = COALESCE($4, model),
		system_prompt = COALESCE($5, system_prompt),
		settings      = settings || COALESCE($6::jsonb, '{}'::jsonb),
		updated_at    = now()
		WHERE id = $1 RETURNING `+convCols,
		id, p.Title, p.Provider, p.Model, p.SystemPrompt, jsonArg(p.Settings))
	if err != nil {
		return Conversation{}, notFound(err)
	}
	c, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Conversation])
	return c, notFound(err)
}

// DeleteConversation removes a conversation of the scope and (via cascade)
// its messages and attachments.
func (s *Store) DeleteConversation(ctx context.Context, scope Scope, id string) error {
	cond, args, err := scope.sqlCond("c", 2, true)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, "DELETE FROM conversations c WHERE c.id = $1 AND "+cond, append([]any{id}, args...)...)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetAutoTitle replaces a provisional title with a generated one and marks
// the title as set. It applies only while the title was never set, is still
// exactly the provisional title the job started from, and the conversation's
// first user message is still firstUserID (an edit replaces the message with
// a new row, so a job based on the old text is dropped even when the
// provisional title, a 60-character prefix, did not change). It takes the
// conversation row lock that StartTurn holds while it edits, so the checks
// see any edit that committed before and no edit can slip in between. It
// does not bump updated_at. Reports whether it applied.
func (s *Store) SetAutoTitle(ctx context.Context, id, provisional, firstUserID, title string) (bool, error) {
	applied := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		conv, err := getConversationAny(ctx, tx, id)
		if err != nil {
			return err
		}
		if conv.TitleSet || conv.Title != provisional {
			return nil
		}
		// A new statement after the lock: it sees edits committed meanwhile.
		var first string
		err = tx.QueryRow(ctx, `SELECT id FROM messages WHERE conversation_id = $1 AND role = 'user' AND replaced_at IS NULL
			ORDER BY created_at, id LIMIT 1`, id).Scan(&first)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && first != firstUserID) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE conversations SET title = $2, title_set = true WHERE id = $1", id, title); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return applied, err
}
