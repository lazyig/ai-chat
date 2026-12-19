package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Message is a row of the messages table. Rows replaced by a running
// regenerate/edit (replaced_at set) are never returned.
type Message struct {
	ID             string  `json:"id" db:"id"`
	ConversationID string  `json:"conversation_id" db:"conversation_id"`
	ParentID       *string `json:"parent_id" db:"parent_id"`
	Role           string  `json:"role" db:"role"`
	Content        string  `json:"content" db:"content"`
	Provider       string  `json:"provider" db:"provider"`
	Model          string  `json:"model" db:"model"`
	Status         string  `json:"status" db:"status"`
	Error          string  `json:"error" db:"error"`
	// ErrorKind is the machine-readable kind of Error (the SSE error
	// event's kind); empty when unknown (rows from before 0010).
	ErrorKind    string    `json:"error_kind,omitempty" db:"error_kind"`
	InputTokens  *int      `json:"input_tokens" db:"input_tokens"`
	OutputTokens *int      `json:"output_tokens" db:"output_tokens"`
	CreatedAt    time.Time `json:"created_at" db:"created_at"`
	UpdatedAt    time.Time `json:"updated_at" db:"updated_at"`
	// Parts are the display parts (JSON array); null for text-only rows,
	// whose single text part is Content.
	Parts json.RawMessage `json:"parts" db:"parts"`
	// FileCount counts the generated files published for this message.
	FileCount int `json:"file_count" db:"file_count"`
	// Attachments are a user message's attachments or an assistant
	// message's generated files (filled by a separate query).
	Attachments []AttachmentMeta `json:"attachments,omitempty" db:"-"`
}

// MarshalJSON is the client form: server-only part fields are removed.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	c := plain(m)
	c.Parts = ClientParts(m.Parts)
	return json.Marshal(c)
}

// HistoryMessage is a message as loaded for the provider history: the API
// row plus the raw provider frames for exact re-sending. pgx skips
// unexported fields, so ProviderRaw is exported and hidden from JSON.
type HistoryMessage struct {
	Message
	ProviderRaw []byte `db:"provider_raw" json:"-"`
}

// ListMessagesPage returns up to limit visible messages of a conversation of
// the scope in chronological order: the latest ones, or with before (a
// message id) the ones directly preceding that message. more reports
// whether older messages exist. A conversation outside the scope has no
// messages.
func (s *Store) ListMessagesPage(ctx context.Context, scope Scope, conversationID string, limit int, before string) (ms []Message, more bool, err error) {
	cond, cargs, err := scope.sqlCond("c", 3, false)
	if err != nil {
		return nil, false, err
	}
	inScope := " AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = $1 AND " + cond + ")"
	sql := "SELECT " + msgCols + " FROM messages WHERE conversation_id = $1 AND replaced_at IS NULL" + inScope
	args := append([]any{conversationID, limit + 1}, cargs...)
	if before != "" {
		var exists bool
		if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM messages WHERE id = $2 AND conversation_id = $1"+inScope+")",
			append([]any{conversationID, before}, cargs...)...).Scan(&exists); err != nil {
			return nil, false, notFound(err)
		}
		if !exists {
			return nil, false, ErrUnknownCursor
		}
		// A replaced cursor row still has its position, so it works too.
		sql += fmt.Sprintf(" AND (created_at, id) < (SELECT created_at, id FROM messages WHERE id = $%d)", len(args)+1)
		args = append(args, before)
	}
	sql += " ORDER BY created_at DESC, id DESC LIMIT $2"
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, false, notFound(err)
	}
	ms, err = pgx.CollectRows(rows, pgx.RowToStructByName[Message])
	if err != nil {
		return nil, false, notFound(err)
	}
	if len(ms) > limit {
		ms, more = ms[:limit], true
	}
	slices.Reverse(ms)
	if err := fillAttachments(ctx, s.pool, ms); err != nil {
		return nil, false, err
	}
	return ms, more, nil
}

func createMessage(ctx context.Context, q querier, m Message) (Message, error) {
	if m.Status == "" {
		m.Status = StatusComplete
	}
	rows, err := q.Query(ctx, `INSERT INTO messages
		(conversation_id, parent_id, role, content, provider, model, status, error, input_tokens, output_tokens)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+msgCols,
		m.ConversationID, m.ParentID, m.Role, m.Content, m.Provider, m.Model, m.Status, m.Error, m.InputTokens, m.OutputTokens)
	if err != nil {
		return Message{}, notFound(err)
	}
	out, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Message])
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" { // foreign_key_violation
			return Message{}, ErrNotFound
		}
		return Message{}, notFound(err)
	}
	return out, nil
}

func (m Message) role() string { return m.Role }

// GetMessageParts returns the stored parts (server-only fields included)
// of a message of a conversation of the scope that is not replaced;
// ErrNotFound otherwise.
func (s *Store) GetMessageParts(ctx context.Context, scope Scope, id string) ([]byte, error) {
	cond, args, err := scope.sqlCond("c", 2, false)
	if err != nil {
		return nil, err
	}
	var parts []byte
	err = s.pool.QueryRow(ctx, "SELECT m.parts FROM messages m JOIN conversations c ON c.id = m.conversation_id AND "+cond+
		" WHERE m.id = $1 AND m.replaced_at IS NULL", append([]any{id}, args...)...).Scan(&parts)
	if err != nil {
		return nil, notFound(err)
	}
	return parts, nil
}

// CountVisible returns how many of the given messages exist and are not
// hidden as replaced.
func (s *Store) CountVisible(ctx context.Context, ids []string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE id = ANY($1::uuid[]) AND replaced_at IS NULL", ids).Scan(&n)
	return n, err
}
