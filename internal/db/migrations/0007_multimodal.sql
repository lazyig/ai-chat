-- Additive: multimodal groundwork (docs/multimodal-design.md 2.1).
--
-- Rows written by older versions keep parts/provider_raw NULL and file_count
-- 0; every read path treats NULL parts as "one text part" (= content) and
-- NULL provider_raw as "re-send the text projection".

-- Don't queue the running app's queries behind a long wait for the table
-- locks; the migrator retries on a lock timeout.
SET LOCAL lock_timeout = '5s';

-- Per-conversation tool/thinking settings (app-level values only):
-- {"web_search":bool,"web_fetch":bool,"code_execution":bool,"show_thinking":bool,"effort":""|"low"|"medium"|"high"|"max"}
ALTER TABLE conversations ADD COLUMN settings jsonb NOT NULL DEFAULT '{}'::jsonb;

-- Display parts (thinking, text, tool calls, ...); NULL = text only.
ALTER TABLE messages ADD COLUMN parts jsonb;
-- Exact provider response frames for re-sending (text, not jsonb: byte
-- exact; never sent to the client).
ALTER TABLE messages ADD COLUMN provider_raw text;
-- Generated files published for this message (visible-output predicate).
ALTER TABLE messages ADD COLUMN file_count integer NOT NULL DEFAULT 0;

CREATE TABLE attachments (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id  uuid        REFERENCES conversations (id) ON DELETE CASCADE,  -- NULL = unsent draft
    kind             text        NOT NULL CHECK (kind IN ('upload', 'generated')),
    object_key       text        NOT NULL UNIQUE,
    mime_type        text        NOT NULL,
    filename         text        NOT NULL,
    size_bytes       bigint      NOT NULL,
    sha256           text        NOT NULL,
    width            integer,
    height           integer,
    -- Provider file cache. *_account = API key fingerprint (first 8 bytes of
    -- its sha256, hex); a different key invalidates the entry.
    anthropic_file_id       text,
    anthropic_account       text,
    anthropic_expires_at    timestamptz,
    gemini_file_name        text,
    gemini_file_uri         text,
    gemini_account          text,
    gemini_expires_at       timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX attachments_conversation_idx ON attachments (conversation_id);
CREATE INDEX attachments_unbound_idx ON attachments (created_at) WHERE conversation_id IS NULL;

CREATE TABLE message_attachments (
    message_id    uuid    NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
    attachment_id uuid    NOT NULL REFERENCES attachments (id) ON DELETE CASCADE,
    position      integer NOT NULL,
    PRIMARY KEY (message_id, attachment_id)
);
CREATE INDEX message_attachments_attachment_idx ON message_attachments (attachment_id);

-- Deletion queue for S3 objects and provider files. The trigger fills it
-- however an attachment row goes away (GC, conversation cascade, ...).
CREATE TABLE blob_deletions (
    id            bigserial   PRIMARY KEY,
    target        text        NOT NULL CHECK (target IN ('s3', 'anthropic', 'gemini')),
    ref           text        NOT NULL,          -- object key | file_id | files/...
    account       text,                           -- provider key fingerprint (skipped if it differs from the current key)
    size_bytes    bigint      NOT NULL DEFAULT 0, -- s3: subtracted from the quota counter once really deleted
    attempts      integer     NOT NULL DEFAULT 0,
    not_before    timestamptz NOT NULL DEFAULT now(),
    claimed_until timestamptz,                    -- worker claim (no DB lock held during the network call)
    failed_at     timestamptz,                    -- exhausted jobs are kept for inspection / manual retry
    last_error    text
);
CREATE INDEX blob_deletions_due_idx ON blob_deletions (not_before) WHERE failed_at IS NULL;

CREATE FUNCTION enqueue_attachment_blobs() RETURNS trigger AS $$
BEGIN
  INSERT INTO blob_deletions (target, ref, size_bytes) VALUES ('s3', OLD.object_key, OLD.size_bytes);
  IF OLD.anthropic_file_id IS NOT NULL THEN
    INSERT INTO blob_deletions (target, ref, account) VALUES ('anthropic', OLD.anthropic_file_id, OLD.anthropic_account);
  END IF;
  IF OLD.gemini_file_name IS NOT NULL THEN
    INSERT INTO blob_deletions (target, ref, account) VALUES ('gemini', OLD.gemini_file_name, OLD.gemini_account);
  END IF;
  RETURN OLD;
END $$ LANGUAGE plpgsql;
CREATE TRIGGER attachments_enqueue_blobs AFTER DELETE ON attachments
  FOR EACH ROW EXECUTE FUNCTION enqueue_attachment_blobs();

-- Storage quota: objects count until they are really deleted (queued
-- deletions included).
CREATE TABLE storage_usage (id smallint PRIMARY KEY CHECK (id = 1), bytes bigint NOT NULL);
INSERT INTO storage_usage VALUES (1, 0);
