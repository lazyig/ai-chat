-- Additive: the machine-readable kind of a failed answer (the SSE error
-- event's "kind": context_too_long, auth, overloaded, thinking_only, ...),
-- so the client can show a localized headline and fitting actions after a
-- reload too. NULL for rows written before this migration or by an older
-- binary during a rollout; the client then falls back to the error text.
SET LOCAL lock_timeout = '5s';

ALTER TABLE messages ADD COLUMN error_kind text;
