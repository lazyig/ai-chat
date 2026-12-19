-- Additive: keyset pagination of the conversation list (updated_at DESC, id DESC).
CREATE INDEX conversations_updated_id_idx ON conversations (updated_at DESC, id DESC);
