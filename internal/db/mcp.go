package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// MCP connectors (owner only; guests have no access to any of this).

// Connector auth types.
const (
	ConnectorAuthNone    = "none"
	ConnectorAuthHeaders = "headers"
	ConnectorAuthOAuth   = "oauth"
)

// Connector is a stored MCP server.
type Connector struct {
	ID          string
	Name        string
	Slug        string
	URL         string
	Description string
	AuthType    string
	// Secret is sealed (see mcp.Sealer); nil = none.
	Secret      []byte
	DefaultMode string
	// ToolModes maps a tool name to allow, ask or off.
	ToolModes map[string]string
	// ServerInfo and Tools are the cached handshake info and tool list
	// (JSON written by package mcp); ToolsAt is when they were loaded.
	ServerInfo json.RawMessage
	Tools      json.RawMessage
	ToolsAt    *time.Time
	LastError  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const connectorCols = `id::text, name, slug, url, description, auth_type, secret, default_mode, tool_modes, server_info, tools, tools_at, last_error, created_at, updated_at`

func scanConnector(row pgx.Row) (Connector, error) {
	var c Connector
	var modes []byte
	err := row.Scan(&c.ID, &c.Name, &c.Slug, &c.URL, &c.Description, &c.AuthType, &c.Secret, &c.DefaultMode, &modes,
		&c.ServerInfo, &c.Tools, &c.ToolsAt, &c.LastError, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	c.ToolModes = map[string]string{}
	if len(modes) > 0 {
		_ = json.Unmarshal(modes, &c.ToolModes)
	}
	return c, nil
}

func modesJSON(m map[string]string) []byte {
	if m == nil {
		m = map[string]string{}
	}
	b, _ := json.Marshal(m)
	return b
}

// ListConnectors returns all connectors, oldest first.
func (s *Store) ListConnectors(ctx context.Context) ([]Connector, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+connectorCols+" FROM mcp_connectors ORDER BY created_at, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connector
	for rows.Next() {
		c, err := scanConnector(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetConnector returns one connector or ErrNotFound.
func (s *Store) GetConnector(ctx context.Context, id string) (Connector, error) {
	return scanConnector(s.pool.QueryRow(ctx, "SELECT "+connectorCols+" FROM mcp_connectors WHERE id = $1", id))
}

// CreateConnector stores a connector (ErrConflict: the slug is taken).
func (s *Store) CreateConnector(ctx context.Context, c Connector) (Connector, error) {
	out, err := scanConnector(s.pool.QueryRow(ctx, `INSERT INTO mcp_connectors (name, slug, url, description, auth_type, secret, default_mode, tool_modes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+connectorCols,
		c.Name, c.Slug, c.URL, c.Description, c.AuthType, c.Secret, c.DefaultMode, modesJSON(c.ToolModes)))
	if uniqueViolation(err) {
		return out, ErrConflict
	}
	return out, err
}

// UpdateConnector applies edit to the connector under a row lock and saves
// every field of it.
func (s *Store) UpdateConnector(ctx context.Context, id string, edit func(*Connector) error) (Connector, error) {
	var out Connector
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := scanConnector(tx.QueryRow(ctx, "SELECT "+connectorCols+" FROM mcp_connectors WHERE id = $1 FOR UPDATE", id))
		if err != nil {
			return err
		}
		if err := edit(&c); err != nil {
			return err
		}
		out, err = scanConnector(tx.QueryRow(ctx, `UPDATE mcp_connectors SET name = $2, url = $3, description = $4, auth_type = $5, secret = $6,
			default_mode = $7, tool_modes = $8, server_info = $9, tools = $10, tools_at = $11, last_error = $12, updated_at = now()
			WHERE id = $1 RETURNING `+connectorCols,
			id, c.Name, c.URL, c.Description, c.AuthType, c.Secret, c.DefaultMode, modesJSON(c.ToolModes),
			nullJSON(c.ServerInfo), nullJSON(c.Tools), c.ToolsAt, c.LastError))
		return err
	})
	return out, err
}

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return []byte(b)
}

// DeleteConnector removes a connector with its secrets (ErrNotFound).
func (s *Store) DeleteConnector(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM mcp_connectors WHERE id = $1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// PutOAuthFlow stores a pending authorization, replacing the connector's
// earlier ones, and drops expired ones.
func (s *Store) PutOAuthFlow(ctx context.Context, stateHash []byte, connectorID string, secret []byte, ttl time.Duration) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM mcp_oauth_flows WHERE expires_at < now() OR connector_id = $1", connectorID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO mcp_oauth_flows (state_hash, connector_id, secret, expires_at)
			VALUES ($1, $2, $3, now() + make_interval(secs => $4))`, stateHash, connectorID, secret, ttl.Seconds())
		return err
	})
}

// TakeOAuthFlow returns and deletes a pending authorization (single use);
// ErrNotFound if it is unknown or expired.
func (s *Store) TakeOAuthFlow(ctx context.Context, stateHash []byte) (connectorID string, secret []byte, err error) {
	var live bool
	err = s.pool.QueryRow(ctx, `DELETE FROM mcp_oauth_flows WHERE state_hash = $1
		RETURNING connector_id::text, secret, expires_at > now()`, stateHash).Scan(&connectorID, &secret, &live)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !live {
		return "", nil, ErrNotFound
	}
	return connectorID, secret, err
}

// CreateApproval records a tool call waiting for the owner.
func (s *Store) CreateApproval(ctx context.Context, messageID, connectorID, tool string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `INSERT INTO mcp_approvals (message_id, connector_id, tool) VALUES ($1, $2, $3) RETURNING id::text`,
		messageID, connectorID, tool).Scan(&id)
	return id, err
}

// ApprovalDecision is the decision so far ("" = none yet); ErrNotFound once
// the approval is gone (its message or connector was deleted).
func (s *Store) ApprovalDecision(ctx context.Context, id string) (string, error) {
	var d *string
	err := s.pool.QueryRow(ctx, "SELECT decision FROM mcp_approvals WHERE id = $1", id).Scan(&d)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil || d == nil {
		return "", err
	}
	return *d, nil
}

// DecideApproval records the owner's decision; ErrNotFound if the call no
// longer waits (decided, stopped or timed out). It only succeeds while the
// message still streams, so an answer to a dead turn is not accepted.
func (s *Store) DecideApproval(ctx context.Context, id, decision string) (connectorID, tool string, err error) {
	err = s.pool.QueryRow(ctx, `UPDATE mcp_approvals a SET decision = $2 FROM messages m
		WHERE a.id = $1 AND a.decision IS NULL AND m.id = a.message_id AND m.status = 'streaming'
		RETURNING a.connector_id::text, a.tool`, id, decision).Scan(&connectorID, &tool)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return connectorID, tool, err
}

// DeleteApproval removes a finished approval, and any left behind by
// crashed processes.
func (s *Store) DeleteApproval(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM mcp_approvals WHERE id = $1 OR created_at < now() - interval '1 day'", id)
	return err
}
