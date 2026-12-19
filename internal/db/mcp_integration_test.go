//go:build integration

package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestConnectors(t *testing.T) {
	pool, s := setup(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "TRUNCATE mcp_connectors CASCADE"); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConnector(ctx, Connector{Name: "Notes", Slug: "notes", URL: "https://x.example/mcp", AuthType: ConnectorAuthOAuth, DefaultMode: "auto"})
	if err != nil || c.ID == "" || c.ToolModes == nil || c.ToolsAt != nil || c.Tools != nil {
		t.Fatalf("%v %+v", err, c)
	}
	if _, err := s.CreateConnector(ctx, Connector{Name: "Other", Slug: "notes", URL: "https://y.example", AuthType: ConnectorAuthNone, DefaultMode: "auto"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("%v", err)
	}
	now := time.Now().Truncate(time.Second)
	c, err = s.UpdateConnector(ctx, c.ID, func(c *Connector) error {
		c.Secret, c.ToolModes, c.Tools, c.ToolsAt, c.LastError = []byte{1, 2}, map[string]string{"a": "off"}, json.RawMessage(`[{"name":"a"}]`), &now, "x"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetConnector(ctx, c.ID)
	if err != nil || string(got.Secret) != "\x01\x02" || got.ToolModes["a"] != "off" || len(got.Tools) == 0 || !got.ToolsAt.Equal(now) || got.LastError != "x" {
		t.Fatalf("%v %+v", err, got)
	}
	boom := errors.New("boom")
	if _, err := s.UpdateConnector(ctx, c.ID, func(c *Connector) error { c.Name = "changed"; return boom }); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	if l, err := s.ListConnectors(ctx); err != nil || len(l) != 1 || l[0].Name != "Notes" {
		t.Fatalf("%v %+v", err, l)
	}

	// Pending authorizations: single use, expiring, one per connector.
	hash := func(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }
	put := func(state string, ttl time.Duration) {
		if err := s.PutOAuthFlow(ctx, hash(state), c.ID, []byte("sealed"), ttl); err != nil {
			t.Fatal(err)
		}
	}
	put("one", time.Minute)
	put("two", time.Minute)
	if _, _, err := s.TakeOAuthFlow(ctx, hash("one")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a replaced flow: %v", err)
	}
	if id, sec, err := s.TakeOAuthFlow(ctx, hash("two")); err != nil || id != c.ID || string(sec) != "sealed" {
		t.Fatalf("%v %v %s", err, id, sec)
	}
	if _, _, err := s.TakeOAuthFlow(ctx, hash("two")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("used twice: %v", err)
	}
	put("old", -time.Second)
	if _, _, err := s.TakeOAuthFlow(ctx, hash("old")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired: %v", err)
	}

	// Approvals are decided once and only while the message streams.
	conv, err := s.CreateConversation(ctx, OwnerScope(), Conversation{Provider: "mock", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var msg string
	if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id, role, content, status) VALUES ($1, 'assistant', '', 'streaming') RETURNING id::text`, conv.ID).Scan(&msg); err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateApproval(ctx, msg, c.ID, "a")
	if err != nil {
		t.Fatal(err)
	}
	if d, err := s.ApprovalDecision(ctx, a); err != nil || d != "" {
		t.Fatalf("%v %q", err, d)
	}
	if id, tool, err := s.DecideApproval(ctx, a, "allow"); err != nil || id != c.ID || tool != "a" {
		t.Fatalf("%v %s %s", err, id, tool)
	}
	if _, _, err := s.DecideApproval(ctx, a, "deny"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("decided twice: %v", err)
	}
	if d, _ := s.ApprovalDecision(ctx, a); d != "allow" {
		t.Fatalf("%q", d)
	}
	b, _ := s.CreateApproval(ctx, msg, c.ID, "a")
	if _, err := pool.Exec(ctx, "UPDATE messages SET status = 'complete' WHERE id = $1", msg); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DecideApproval(ctx, b, "allow"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("decided after the turn: %v", err)
	}
	if err := s.DeleteApproval(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteConnector(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApprovalDecision(ctx, b); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the approval outlives its connector: %v", err)
	}
	if err := s.DeleteConnector(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
}
