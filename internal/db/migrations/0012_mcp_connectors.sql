-- Additive: MCP connectors (remote MCP servers the owner connects; README
-- "커넥터 (MCP)"). New tables only; an older binary ignores them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE mcp_connectors (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text        NOT NULL,
    -- slug is how the model addresses the connector.
    slug         text        NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9_-]{0,39}$'),
    url          text        NOT NULL,
    description  text        NOT NULL DEFAULT '',
    auth_type    text        NOT NULL DEFAULT 'none' CHECK (auth_type IN ('none', 'headers', 'oauth')),
    -- secret is sealed (AES-256-GCM, MCP_ENCRYPTION_KEY): custom headers, or
    -- the OAuth client and tokens. Never stored or returned in the clear.
    secret       bytea,
    -- What happens when the model calls a tool: auto (tools marked read-only
    -- run, others ask), ask or allow; tool_modes overrides it per tool
    -- (allow, ask, off).
    default_mode text        NOT NULL DEFAULT 'auto' CHECK (default_mode IN ('auto', 'ask', 'allow')),
    tool_modes   jsonb       NOT NULL DEFAULT '{}',
    -- Cached server info and tool list (loaded on first use, then by TTL).
    server_info  jsonb,
    tools        jsonb,
    tools_at     timestamptz,
    last_error   text        NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

-- Pending OAuth authorizations (single use, short lived). state_hash is the
-- SHA-256 of the state parameter; secret the sealed PKCE verifier and client.
CREATE TABLE mcp_oauth_flows (
    state_hash   bytea       PRIMARY KEY CHECK (octet_length(state_hash) = 32),
    connector_id uuid        NOT NULL REFERENCES mcp_connectors (id) ON DELETE CASCADE,
    secret       bytea       NOT NULL,
    expires_at   timestamptz NOT NULL
);

-- Tool calls waiting for the owner's decision. In the database, so the
-- answer may reach another process than the one streaming the turn.
CREATE TABLE mcp_approvals (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id uuid        NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
    connector_id uuid      NOT NULL REFERENCES mcp_connectors (id) ON DELETE CASCADE,
    tool       text        NOT NULL,
    decision   text        CHECK (decision IN ('allow', 'deny')),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mcp_approvals_message_idx ON mcp_approvals (message_id);
