//go:build integration

package db

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var testDSN string

func freePort() (uint32, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return uint32(l.Addr().(*net.TCPAddr).Port), nil
}

func TestMain(m *testing.M) {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		testDSN = dsn // use an external database instead of embedded-postgres
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "aichat-pg-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	port, err := freePort()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V17).
		Port(port).
		Database("test").Username("test").Password("test").
		RuntimePath(filepath.Join(dir, "runtime")).
		DataPath(filepath.Join(dir, "data")).
		BinariesPath(filepath.Join(dir, "bin")).
		Logger(nil))
	if err := pg.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "embedded postgres:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	testDSN = fmt.Sprintf("postgres://test:test@127.0.0.1:%d/test?sslmode=disable", port)
	code := m.Run()
	_ = pg.Stop()
	os.RemoveAll(dir)
	os.Exit(code)
}

func setup(t *testing.T) (*pgxpool.Pool, *Store) {
	t.Helper()
	ctx := context.Background()
	pool, err := Open(ctx, testDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE conversations CASCADE"); err != nil {
		t.Fatal(err)
	}
	return pool, NewStore(pool)
}

// Test-only repository helpers (production code goes through StartTurn).

// CreateMessage inserts a message. ID and timestamps are ignored; an empty
// status defaults to complete.
func (s *Store) CreateMessage(ctx context.Context, m Message) (Message, error) {
	return createMessage(ctx, s.pool, m)
}

// DeleteMessage removes one message.
func (s *Store) DeleteMessage(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM messages WHERE id = $1", id)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchConversation bumps updated_at (moves it to the top of the list).
func (s *Store) TouchConversation(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "UPDATE conversations SET updated_at = now() WHERE id = $1", id)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListMessages returns all of a conversation's (visible) messages in
// chronological order (unscoped: tests only).
func (s *Store) ListMessages(ctx context.Context, conversationID string) ([]Message, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT "+msgCols+" FROM messages WHERE conversation_id = $1 AND replaced_at IS NULL ORDER BY created_at, id", conversationID)
	if err != nil {
		return nil, notFound(err)
	}
	ms, err := pgx.CollectRows(rows, pgx.RowToStructByName[Message])
	return ms, notFound(err)
}

// finish is FinishMessage without the restored flag.
func (s *Store) finish(ctx context.Context, id string, f MessageFinal) (Message, error) {
	m, _, err := s.FinishMessage(ctx, id, f)
	return m, err
}
