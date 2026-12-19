// Package db holds the PostgreSQL connection pool, migrations and repository.
package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNotFound is returned when a row does not exist.
	ErrNotFound = errors.New("not found")
	// ErrBusy is returned by StartTurn when the conversation already has a
	// live (recently heart-beaten) streaming message.
	ErrBusy = errors.New("a response is already being generated for this conversation")
	// ErrNothingToRegenerate is returned by StartTurn(TurnRegenerate) when
	// the conversation does not end with a user message.
	ErrNothingToRegenerate = errors.New("nothing to regenerate")
	// ErrNotStreaming is returned by FinishMessage when the message no longer
	// exists or is not in status "streaming" (lease lost / deleted).
	ErrNotStreaming = errors.New("message is not streaming")
	// ErrCannotEdit is returned by StartTurn(TurnEdit) when the target is not
	// the conversation's last user message (stale client state).
	ErrCannotEdit = errors.New("only the last user message can be edited")
	// ErrStale is returned by StartTurn when ExpectedLastMessageID does not
	// match the conversation's current last message.
	ErrStale = errors.New("the conversation changed; reload it and try again")
	// ErrConversationTooLarge is returned by StartTurn when the conversation
	// would exceed StartTurnParams.MaxBytes.
	ErrConversationTooLarge = errors.New("this conversation is too large to continue; start a new chat")
	// ErrUnknownCursor is returned by ListMessagesPage when the before
	// message does not exist in the conversation.
	ErrUnknownCursor = errors.New("unknown message cursor")
	// ErrAttachmentGone is returned by StartTurn when an attachment to bind
	// does not exist (expired draft, deleted) or belongs to another
	// conversation.
	ErrAttachmentGone = errors.New("an attachment is no longer available; attach it again")
	// (StartTurn returns it as an *AttachmentGoneError naming the ids.)
	// ErrAttachmentLimit is returned by StartTurn when the attachments of one
	// message exceed StartTurnParams.MaxAttachments / MaxAttachmentBytes.
	ErrAttachmentLimit = errors.New("too many attachments for one message")
	// ErrAttachmentNotUsable is returned by StartTurn when a generated file
	// to bind is not an image within the upload limits (only those can be
	// sent as an attachment: "use as attachment").
	ErrAttachmentNotUsable = errors.New("this generated file cannot be attached (only images within the attachment limits)")
)

// Message roles and statuses.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleSystem    = "system"

	StatusComplete    = "complete"
	StatusStreaming   = "streaming"
	StatusInterrupted = "interrupted"
	StatusError       = "error"
)

// Open creates a pool. It does not wait for the database to be reachable.
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	// Single user: keep memory and server connections low, but always room
	// for the streams' heartbeats next to the uploads that hold a pooled
	// connection (shared storage lock) for their whole transfer (the
	// default is max(4, CPUs)). pool_max_conns in the DSN still wins.
	if !strings.Contains(dsn, "pool_max_conns") || cfg.MaxConns > 8 {
		cfg.MaxConns = 8
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

// Store implements the repository on top of a pool.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore wraps pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// querier is satisfied by *pgxpool.Pool and pgx.Tx.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const convCols = "id, title, title_set, provider, model, system_prompt, settings, created_at, updated_at, link_id::text AS link_id, guest_session_id::text AS guest_session_id"
const summaryCols = "id, title, title_set, provider, model, created_at, updated_at"

// prefixed qualifies a column list with a table alias.
func prefixed(cols, alias string) string {
	parts := strings.Split(cols, ", ")
	for i, c := range parts {
		parts[i] = alias + "." + c
	}
	return strings.Join(parts, ", ")
}

// argList renumbers nothing; it joins args for a query built in pieces.
func nextArg(args []any) string { return fmt.Sprintf("$%d", len(args)+1) }

// msgCols are the API columns of a message; historyCols add the raw
// provider frames (only read for the provider history).
const msgCols = "id, conversation_id, parent_id, role, content, provider, model, status, error, COALESCE(error_kind, '') AS error_kind, input_tokens, output_tokens, created_at, updated_at, parts, file_count"
const historyCols = msgCols + ", provider_raw"

// jsonArg passes raw JSON as a jsonb parameter (nil/empty = NULL).
func jsonArg(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// textArg passes bytes as a nullable text parameter.
func textArg(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22P02" { // invalid_text_representation (bad uuid)
		return ErrNotFound
	}
	return err
}
