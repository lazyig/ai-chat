-- Additive: an edit of the first user message replaces the provisional
-- title right away. The new assistant placeholder remembers the title
-- before (prev_title) and the one the turn set (turn_title), so a failed
-- edit can restore the old provisional title (only while the title is
-- still the one this turn set and was never set explicitly).
ALTER TABLE messages ADD COLUMN prev_title text;
ALTER TABLE messages ADD COLUMN turn_title text;
