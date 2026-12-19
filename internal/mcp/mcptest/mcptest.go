// Package mcptest has an in-memory connector store and a small MCP server
// for tests and local development.
package mcptest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ai-chat/internal/db"
)

// Store is an in-memory mcp.Store.
type Store struct {
	mu         sync.Mutex
	order      []string
	connectors map[string]db.Connector
	flows      map[string]flow
	approvals  map[string]*approval
}

type flow struct {
	id      string
	secret  []byte
	expires time.Time
}

type approval struct{ connector, tool, decision string }

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{connectors: map[string]db.Connector{}, flows: map[string]flow{}, approvals: map[string]*approval{}}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func clone(c db.Connector) db.Connector {
	m := map[string]string{}
	for k, v := range c.ToolModes {
		m[k] = v
	}
	c.ToolModes = m
	return c
}

func (s *Store) ListConnectors(ctx context.Context) ([]db.Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.Connector
	for _, id := range s.order {
		if c, ok := s.connectors[id]; ok {
			out = append(out, clone(c))
		}
	}
	return out, ctx.Err()
}

func (s *Store) GetConnector(ctx context.Context, id string) (db.Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connectors[id]
	if !ok {
		return c, db.ErrNotFound
	}
	return clone(c), ctx.Err()
}

func (s *Store) CreateConnector(ctx context.Context, c db.Connector) (db.Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.connectors {
		if x.Slug == c.Slug {
			return c, db.ErrConflict
		}
	}
	c = clone(c)
	c.ID, c.CreatedAt, c.UpdatedAt = newID(), time.Now(), time.Now()
	s.connectors[c.ID] = c
	s.order = append(s.order, c.ID)
	return clone(c), nil
}

func (s *Store) UpdateConnector(ctx context.Context, id string, edit func(*db.Connector) error) (db.Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.connectors[id]
	if !ok {
		return c, db.ErrNotFound
	}
	c = clone(c)
	if err := edit(&c); err != nil {
		return db.Connector{}, err
	}
	c.UpdatedAt = time.Now()
	s.connectors[id] = c
	return clone(c), nil
}

func (s *Store) DeleteConnector(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.connectors[id]; !ok {
		return db.ErrNotFound
	}
	delete(s.connectors, id)
	return nil
}

func (s *Store) PutOAuthFlow(ctx context.Context, stateHash []byte, connectorID string, secret []byte, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flows[string(stateHash)] = flow{connectorID, secret, time.Now().Add(ttl)}
	return nil
}

func (s *Store) TakeOAuthFlow(ctx context.Context, stateHash []byte) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flows[string(stateHash)]
	delete(s.flows, string(stateHash))
	if !ok || time.Now().After(f.expires) {
		return "", nil, db.ErrNotFound
	}
	return f.id, f.secret, nil
}

func (s *Store) CreateApproval(ctx context.Context, messageID, connectorID, tool string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := newID()
	s.approvals[id] = &approval{connector: connectorID, tool: tool}
	return id, nil
}

func (s *Store) ApprovalDecision(ctx context.Context, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.approvals[id]
	if a == nil {
		return "", db.ErrNotFound
	}
	return a.decision, nil
}

func (s *Store) DecideApproval(ctx context.Context, id, decision string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.approvals[id]
	if a == nil || a.decision != "" {
		return "", "", db.ErrNotFound
	}
	a.decision = decision
	return a.connector, a.tool, nil
}

func (s *Store) DeleteApproval(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.approvals, id)
	return nil
}

// Approvals is the number of calls waiting (or decided, not yet removed).
func (s *Store) Approvals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.approvals)
}

// NewServer is an MCP server with a few note tools: list_notes and
// get_note (read-only), create_note (asks by default), fail (reports an
// error).
func NewServer() *sdk.Server {
	var mu sync.Mutex
	notes := []string{"buy milk", "call the plumber"}
	s := sdk.NewServer(&sdk.Implementation{Name: "notes", Title: "Notes", Version: "1.0.0"},
		&sdk.ServerOptions{Instructions: "Personal notes: list, read and create short notes."})
	text := func(t string, isErr bool) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: t}}, IsError: isErr}, nil, nil
	}
	ro := &sdk.ToolAnnotations{ReadOnlyHint: true}
	sdk.AddTool(s, &sdk.Tool{Name: "list_notes", Title: "List notes", Description: "Lists all notes with their numbers.", Annotations: ro},
		func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
			mu.Lock()
			defer mu.Unlock()
			b, _ := json.Marshal(notes)
			return text(string(b), false)
		})
	sdk.AddTool(s, &sdk.Tool{Name: "get_note", Title: "Get a note", Description: "Returns one note by its number (from 0).", Annotations: ro},
		func(_ context.Context, _ *sdk.CallToolRequest, in struct {
			Number int `json:"number"`
		}) (*sdk.CallToolResult, any, error) {
			mu.Lock()
			defer mu.Unlock()
			if in.Number < 0 || in.Number >= len(notes) {
				return text("no such note", true)
			}
			return text(notes[in.Number], false)
		})
	sdk.AddTool(s, &sdk.Tool{Name: "create_note", Title: "Create a note", Description: "Adds a note."},
		func(_ context.Context, _ *sdk.CallToolRequest, in struct {
			Text string `json:"text" jsonschema:"the text of the note"`
		}) (*sdk.CallToolResult, any, error) {
			mu.Lock()
			defer mu.Unlock()
			notes = append(notes, in.Text)
			return text(fmt.Sprintf("created note %d", len(notes)-1), false)
		})
	return s
}

// Handler serves s over streamable HTTP.
func Handler(s *sdk.Server) http.Handler {
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
}
