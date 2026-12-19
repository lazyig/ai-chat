-- Additive: supports the DB-backed stream lease and the "title was set" flag.

-- Provisional/auto titles are only applied while this is false, so a title
-- the user deliberately cleared is not overwritten.
ALTER TABLE conversations ADD COLUMN title_set boolean NOT NULL DEFAULT false;
UPDATE conversations SET title_set = true WHERE title <> '';

-- Per-conversation lookup of live streams (lease check in StartTurn).
CREATE INDEX messages_conversation_streaming_idx ON messages (conversation_id) WHERE status = 'streaming';
