-- Add the OpenAI Files API cache without changing existing provider copies.
SET LOCAL lock_timeout = '5s';
ALTER TABLE attachments ADD COLUMN openai_file_id text;
ALTER TABLE attachments ADD COLUMN openai_account text;
ALTER TABLE attachments ADD COLUMN openai_expires_at timestamptz;

ALTER TABLE blob_deletions DROP CONSTRAINT blob_deletions_target_check;
ALTER TABLE blob_deletions ADD CONSTRAINT blob_deletions_target_check
    CHECK (target IN ('s3', 'anthropic', 'gemini', 'openai'));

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
  IF OLD.openai_file_id IS NOT NULL THEN
    INSERT INTO blob_deletions (target, ref, account) VALUES ('openai', OLD.openai_file_id, OLD.openai_account);
  END IF;
  RETURN OLD;
END $$ LANGUAGE plpgsql;
