-- conversations_updated_id_idx (0003, updated_at DESC, id DESC) covers every
-- query the single-column index served. Dropping an index is safe for the
-- previous version during a rolling update (it only affects plans). Plain
-- DROP INDEX: migrations run in a transaction and the table is tiny.
DROP INDEX IF EXISTS conversations_updated_at_idx;
