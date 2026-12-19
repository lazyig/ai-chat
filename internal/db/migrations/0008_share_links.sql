-- Additive: public share links (docs/share-links-design.md 5.1).
--
-- Guest data lives in the existing conversations / messages / attachments
-- tables, told apart by the scope columns link_id + guest_session_id (both
-- NULL = the owner). Every owner query filters guest_session_id IS NULL
-- (db.Scope); a binary older than this migration's release does not, so it
-- must not run against a database that holds guest rows (rollback floor,
-- docs/deploy.md).

-- Bounds only the wait for the table locks (not the run time); the
-- migrator retries on a lock timeout.
SET LOCAL lock_timeout = '5s';

CREATE TABLE share_settings (
    id smallint PRIMARY KEY CHECK (id = 1),
    enabled boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO share_settings (id) VALUES (1);

CREATE TABLE share_policies (
    id                       uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name                     text        NOT NULL UNIQUE,
    description              text        NOT NULL DEFAULT '',
    policy                   jsonb       NOT NULL,
    default_duration_seconds bigint      CHECK (default_duration_seconds IS NULL OR default_duration_seconds > 0),
    created_at               timestamptz NOT NULL DEFAULT now(),
    updated_at               timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE share_links (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    public_id      text        NOT NULL UNIQUE CHECK (public_id ~ '^[a-z2-7]{12}$'),
    token_hash     bytea       NOT NULL CHECK (octet_length(token_hash) = 32),
    label          text        NOT NULL DEFAULT '',
    note           text        NOT NULL DEFAULT '',
    template_id    uuid        REFERENCES share_policies (id) ON DELETE SET NULL,
    policy         jsonb       NOT NULL,
    policy_version integer     NOT NULL DEFAULT 1,
    state          text        NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'revoked', 'deleting')),
    expires_at     timestamptz,                 -- NULL = never expires
    revoked_at     timestamptz,
    deleting_at    timestamptz,
    purge_after    timestamptz,                 -- recomputed by the UPDATE that changes state / expires_at (6.2)
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    last_used_at   timestamptz,
    turns_used int NOT NULL DEFAULT 0,        turns_reserved int NOT NULL DEFAULT 0,
    in_used bigint NOT NULL DEFAULT 0,        in_reserved bigint NOT NULL DEFAULT 0,
    out_used bigint NOT NULL DEFAULT 0,       out_reserved bigint NOT NULL DEFAULT 0,
    searches_used int NOT NULL DEFAULT 0,     searches_reserved int NOT NULL DEFAULT 0,
    fetches_used int NOT NULL DEFAULT 0,      fetches_reserved int NOT NULL DEFAULT 0,
    code_used int NOT NULL DEFAULT 0,         code_reserved int NOT NULL DEFAULT 0,
    sessions_created int NOT NULL DEFAULT 0,
    attach_bytes bigint NOT NULL DEFAULT 0
);
CREATE INDEX share_links_purge_idx ON share_links (purge_after) WHERE state <> 'deleting' AND purge_after IS NOT NULL;
CREATE INDEX share_links_deleting_idx ON share_links (deleting_at) WHERE state = 'deleting';
CREATE INDEX share_links_created_idx ON share_links (created_at DESC, id DESC);

CREATE TABLE guest_sessions (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    link_id       uuid        NOT NULL REFERENCES share_links (id) ON DELETE CASCADE,
    secret_hash   bytea       NOT NULL UNIQUE CHECK (octet_length(secret_hash) = 32),
    display_name  text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_seen_at  timestamptz NOT NULL DEFAULT now(),
    expires_at    timestamptz NOT NULL,
    revoked_at    timestamptz,
    turns_used int NOT NULL DEFAULT 0,        turns_reserved int NOT NULL DEFAULT 0,
    in_used bigint NOT NULL DEFAULT 0,        in_reserved bigint NOT NULL DEFAULT 0,
    out_used bigint NOT NULL DEFAULT 0,       out_reserved bigint NOT NULL DEFAULT 0,
    searches_used int NOT NULL DEFAULT 0,     searches_reserved int NOT NULL DEFAULT 0,
    fetches_used int NOT NULL DEFAULT 0,      fetches_reserved int NOT NULL DEFAULT 0,
    code_used int NOT NULL DEFAULT 0,         code_reserved int NOT NULL DEFAULT 0,
    conversations_created int NOT NULL DEFAULT 0,
    UNIQUE (id, link_id)                      -- target of the composite foreign keys
);
CREATE INDEX guest_sessions_link_idx ON guest_sessions (link_id, created_at DESC);
CREATE INDEX guest_sessions_expiry_idx ON guest_sessions (expires_at);

CREATE TABLE share_usage (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    link_id           uuid        NOT NULL REFERENCES share_links (id) ON DELETE CASCADE,
    session_id        uuid        NOT NULL,      -- no FK: session purge order (4) and audit; deleted with the link
    conversation_id   uuid,                      -- no FK
    message_id        uuid,                      -- no FK (the ledger outlives the message)
    provider text NOT NULL, model text NOT NULL,
    policy_version    integer     NOT NULL,
    status            text        NOT NULL CHECK (status IN ('reserved', 'settled')),
    reserved_in bigint NOT NULL, reserved_out bigint NOT NULL,
    reserved_searches int NOT NULL DEFAULT 0, reserved_fetches int NOT NULL DEFAULT 0, reserved_code int NOT NULL DEFAULT 0,
    continuations     int         NOT NULL DEFAULT 0,
    dispatched        boolean,
    usage_final       boolean,
    input_tokens bigint, output_tokens bigint, web_searches int, web_fetches int, code_exec_turns int,
    counts_turn       boolean,
    outcome           text,
    created_at        timestamptz NOT NULL DEFAULT now(),
    settled_at        timestamptz
);
CREATE INDEX share_usage_session_time_idx ON share_usage (session_id, created_at);
CREATE INDEX share_usage_link_time_idx    ON share_usage (link_id, created_at);
CREATE INDEX share_usage_reserved_idx     ON share_usage (created_at) WHERE status = 'reserved';
CREATE INDEX share_usage_message_idx      ON share_usage (message_id) WHERE message_id IS NOT NULL;

CREATE TABLE share_audit (
    id      bigserial   PRIMARY KEY,
    at      timestamptz NOT NULL DEFAULT now(),
    actor   text        NOT NULL,               -- 'owner:<email>' | 'system'
    action  text        NOT NULL,
    link_id uuid,                               -- no FK
    detail  jsonb       NOT NULL DEFAULT '{}'   -- never secrets, hashes or IP addresses
);
CREATE INDEX share_audit_link_idx ON share_audit (link_id, at DESC);
CREATE INDEX share_audit_at_idx ON share_audit (at DESC, id DESC);

CREATE TABLE share_storage_usage (id smallint PRIMARY KEY CHECK (id = 1), bytes bigint NOT NULL);
INSERT INTO share_storage_usage VALUES (1, 0);

-- Scope columns (NULL = owner).
ALTER TABLE conversations ADD COLUMN link_id uuid;
ALTER TABLE conversations ADD COLUMN guest_session_id uuid;
ALTER TABLE conversations ADD CONSTRAINT conversations_scope_chk CHECK ((link_id IS NULL) = (guest_session_id IS NULL));
ALTER TABLE conversations ADD CONSTRAINT conversations_guest_fk FOREIGN KEY (guest_session_id, link_id)
    REFERENCES guest_sessions (id, link_id) ON DELETE CASCADE;          -- MATCH SIMPLE: owner rows (NULL) are not checked
ALTER TABLE conversations ADD CONSTRAINT conversations_id_scope_uq UNIQUE (id, guest_session_id);   -- target of the attachment FK
CREATE INDEX conversations_owner_updated_idx ON conversations (updated_at DESC, id DESC) WHERE guest_session_id IS NULL;
CREATE INDEX conversations_guest_idx ON conversations (guest_session_id, updated_at DESC, id DESC) WHERE guest_session_id IS NOT NULL;
CREATE INDEX conversations_link_idx  ON conversations (link_id) WHERE link_id IS NOT NULL;

ALTER TABLE attachments ADD COLUMN link_id uuid;
ALTER TABLE attachments ADD COLUMN guest_session_id uuid;
ALTER TABLE attachments ADD CONSTRAINT attachments_scope_chk CHECK ((link_id IS NULL) = (guest_session_id IS NULL));
ALTER TABLE attachments ADD CONSTRAINT attachments_guest_fk FOREIGN KEY (guest_session_id, link_id)
    REFERENCES guest_sessions (id, link_id) ON DELETE CASCADE;
-- A bound guest attachment can only belong to a conversation of the same
-- session. Owner attachments (guest_session_id NULL) are not checked
-- (MATCH SIMPLE): INSERT ... SELECT and the binding conditions cover them.
ALTER TABLE attachments ADD CONSTRAINT attachments_conv_scope_fk FOREIGN KEY (conversation_id, guest_session_id)
    REFERENCES conversations (id, guest_session_id) ON DELETE CASCADE;
CREATE INDEX attachments_guest_session_idx ON attachments (guest_session_id) WHERE guest_session_id IS NOT NULL;
CREATE INDEX attachments_link_idx ON attachments (link_id) WHERE link_id IS NOT NULL;

-- Storage owned by a link is released only after the object is really
-- deleted (the deletion worker). The trigger copies the attribution and
-- never touches share_links (lock order, design 4).
ALTER TABLE blob_deletions ADD COLUMN share_link_id uuid;
ALTER TABLE blob_deletions ADD COLUMN guest boolean NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION enqueue_attachment_blobs() RETURNS trigger AS $$
BEGIN
  INSERT INTO blob_deletions (target, ref, size_bytes, share_link_id, guest)
    VALUES ('s3', OLD.object_key, OLD.size_bytes, OLD.link_id, OLD.guest_session_id IS NOT NULL);
  IF OLD.anthropic_file_id IS NOT NULL THEN
    INSERT INTO blob_deletions (target, ref, account) VALUES ('anthropic', OLD.anthropic_file_id, OLD.anthropic_account);
  END IF;
  IF OLD.gemini_file_name IS NOT NULL THEN
    INSERT INTO blob_deletions (target, ref, account) VALUES ('gemini', OLD.gemini_file_name, OLD.gemini_account);
  END IF;
  RETURN OLD;
END $$ LANGUAGE plpgsql;
