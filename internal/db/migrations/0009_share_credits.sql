-- Credit-based usage limits for share links (docs/share-links-design.md 2.6).
-- Additive: new nullable/defaulted columns only (no table rewrite).
--
-- The tables are altered in the application's lock order (design 4: L5
-- guest_sessions -> L6 share_links -> L7 share_usage, share_settings read
-- last) so the ACCESS EXCLUSIVE locks cannot deadlock with a running guest
-- transaction; a lock timeout or deadlock is retried by the migrator.
SET LOCAL lock_timeout = '5s';

-- Credit counters (micro-credits: 1 credit = 1,000,000).
ALTER TABLE guest_sessions ADD COLUMN credits_used bigint NOT NULL DEFAULT 0;
ALTER TABLE guest_sessions ADD COLUMN credits_reserved bigint NOT NULL DEFAULT 0;
ALTER TABLE share_links ADD COLUMN credits_used bigint NOT NULL DEFAULT 0;
ALTER TABLE share_links ADD COLUMN credits_reserved bigint NOT NULL DEFAULT 0;

-- Per ledger row: the reserved and charged credits, the weights the turn
-- is charged with (snapshot; later weight edits do not rewrite history) and
-- the turn's credit cap from its policy snapshot (NULL = none). Rows
-- written without a snapshot (before this migration, or by an older binary
-- during a rollback) are charged from the current weights when their link
-- has a credit cap, else cost 0.
ALTER TABLE share_usage ADD COLUMN reserved_credits bigint NOT NULL DEFAULT 0;
ALTER TABLE share_usage ADD COLUMN credits bigint;
ALTER TABLE share_usage ADD COLUMN credit_weights jsonb;
ALTER TABLE share_usage ADD COLUMN max_credits bigint;

-- The owner's credit weight table (NULL = the built-in default seed) and a
-- counter bumped on every change (recorded in each ledger row's snapshot).
ALTER TABLE share_settings ADD COLUMN credit_weights jsonb;
ALTER TABLE share_settings ADD COLUMN credit_weights_version integer NOT NULL DEFAULT 0;
