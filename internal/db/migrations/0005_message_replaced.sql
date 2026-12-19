-- Additive: regenerate/edit no longer delete the answer they replace up
-- front. StartTurn marks the replaced rows (replaced_at, replaced_by = the
-- new assistant placeholder); the turn's final write deletes them when the
-- replacement succeeded, or restores them (clearing both columns) when it
-- failed. Rows with replaced_at set are invisible to every read path.
-- replaced_by has no foreign key on purpose: deleting the failed placeholder
-- must not cascade to the rows being restored.
ALTER TABLE messages ADD COLUMN replaced_at timestamptz;
ALTER TABLE messages ADD COLUMN replaced_by uuid;
CREATE INDEX messages_replaced_by_idx ON messages (replaced_by) WHERE replaced_by IS NOT NULL;
