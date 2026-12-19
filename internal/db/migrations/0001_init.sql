-- Initial schema. Migrations must stay backward compatible (additive first)
-- because during a rolling update the previous version keeps running.

CREATE TABLE conversations (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    title         text        NOT NULL DEFAULT '',
    provider      text        NOT NULL DEFAULT '',
    model         text        NOT NULL DEFAULT '',
    system_prompt text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX conversations_updated_at_idx ON conversations (updated_at DESC);

CREATE TABLE messages (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id uuid        NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
    parent_id       uuid        REFERENCES messages (id) ON DELETE SET NULL,
    role            text        NOT NULL CHECK (role IN ('user', 'assistant', 'system')),
    content         text        NOT NULL DEFAULT '',
    provider        text        NOT NULL DEFAULT '',
    model           text        NOT NULL DEFAULT '',
    status          text        NOT NULL DEFAULT 'complete'
                                CHECK (status IN ('complete', 'streaming', 'interrupted', 'error')),
    error           text        NOT NULL DEFAULT '',
    input_tokens    integer,
    output_tokens   integer,
    -- clock_timestamp() (not now()) so rows inserted in one transaction still order correctly.
    created_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at      timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX messages_conversation_created_idx ON messages (conversation_id, created_at, id);
CREATE INDEX messages_streaming_idx ON messages (updated_at) WHERE status = 'streaming';
