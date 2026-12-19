package db

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// --- storage (design 3.7) ----------------------------------------------------

// StorageFullError: a storage quota is full (507 storage_full; Scope link,
// guests or global).
type StorageFullError struct{ Scope string }

func (e *StorageFullError) Error() string { return "attachment storage is full (" + e.Scope + ")" }

// Is makes a StorageFullError match ErrQuotaExceeded.
func (e *StorageFullError) Is(target error) bool { return target == ErrQuotaExceeded }

// Storage quota scopes.
const (
	StorageLink   = "link"
	StorageGuests = "guests"
	StorageGlobal = "global"
)

// ReserveShareStorage reserves n bytes for a guest object of link linkID:
// the link's quota (its policy's attach_bytes; the link must be active and
// not expired), then the guests' total (guestQuota). Single statements in
// lock order L6 -> L8a; the first is released again if the second fails.
// The caller then reserves the global quota (ReserveStorage, L8b).
func (s *Store) ReserveShareStorage(ctx context.Context, linkID string, n, guestQuota int64) error {
	tag, err := s.pool.Exec(ctx, `UPDATE share_links SET attach_bytes = attach_bytes + $2
		WHERE id = $1 AND state = 'active' AND (expires_at IS NULL OR expires_at > now())
		  AND attach_bytes + $2 <= (policy->'limits'->'link'->>'attach_bytes')::bigint`, linkID, n)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return &StorageFullError{Scope: StorageLink}
	}
	tag, err = s.pool.Exec(ctx, "UPDATE share_storage_usage SET bytes = bytes + $1 WHERE id = 1 AND bytes + $1 <= $2", n, guestQuota)
	if err == nil && tag.RowsAffected() == 0 {
		err = &StorageFullError{Scope: StorageGuests}
	}
	if err != nil {
		if _, rerr := s.pool.Exec(ctx, "UPDATE share_links SET attach_bytes = greatest(0, attach_bytes - $2) WHERE id = $1", linkID, n); rerr != nil {
			slog.WarnContext(ctx, "release link storage reservation", "link", linkID, "err", rerr)
		}
		return err
	}
	return nil
}

// ReleaseShareStorage undoes ReserveShareStorage for an object that was
// not kept (L6 then L8a).
func (s *Store) ReleaseShareStorage(ctx context.Context, linkID string, n int64) error {
	if _, err := s.pool.Exec(ctx, "UPDATE share_links SET attach_bytes = greatest(0, attach_bytes - $2) WHERE id = $1", linkID, n); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, "UPDATE share_storage_usage SET bytes = greatest(0, bytes - $1) WHERE id = 1", n)
	return err
}

// ShareStorageUsed returns the guests' storage total.
func (s *Store) ShareStorageUsed(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, "SELECT bytes FROM share_storage_usage WHERE id = 1").Scan(&n)
	return n, err
}

// RecalcShareCounters rebuilds a link's and its sessions' counters from the
// ledger (settled rows = used, reserved rows = reserved), the link's
// storage from its attachments and queued deletions, and the guests'
// storage total. Lock order: L1 exclusive (ErrStorageBusy while an upload
// runs) -> L5 (the link's sessions, id order) -> L6 -> L7 (read) -> L8a.
func (s *Store) RecalcShareCounters(ctx context.Context, linkID string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var got bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", storageLockKey).Scan(&got); err != nil {
			return err
		}
		if !got {
			return ErrStorageBusy
		}
		if _, err := tx.Exec(ctx, "SELECT id FROM guest_sessions WHERE link_id = $1 ORDER BY id FOR NO KEY UPDATE", linkID); err != nil {
			return err
		}
		var one int
		if err := tx.QueryRow(ctx, "SELECT 1 FROM share_links WHERE id = $1 FOR NO KEY UPDATE", linkID).Scan(&one); err != nil {
			return notFound(err)
		}
		const agg = `count(*) FILTER (WHERE status = 'settled' AND counts_turn) AS turns_used,
			count(*) FILTER (WHERE status = 'reserved') AS turns_reserved,
			coalesce(sum(input_tokens) FILTER (WHERE status = 'settled'), 0) AS in_used,
			coalesce(sum(reserved_in) FILTER (WHERE status = 'reserved'), 0) AS in_reserved,
			coalesce(sum(output_tokens) FILTER (WHERE status = 'settled'), 0) AS out_used,
			coalesce(sum(reserved_out) FILTER (WHERE status = 'reserved'), 0) AS out_reserved,
			coalesce(sum(web_searches) FILTER (WHERE status = 'settled'), 0) AS searches_used,
			coalesce(sum(reserved_searches) FILTER (WHERE status = 'reserved'), 0) AS searches_reserved,
			coalesce(sum(web_fetches) FILTER (WHERE status = 'settled'), 0) AS fetches_used,
			coalesce(sum(reserved_fetches) FILTER (WHERE status = 'reserved'), 0) AS fetches_reserved,
			coalesce(sum(code_exec_turns) FILTER (WHERE status = 'settled'), 0) AS code_used,
			coalesce(sum(reserved_code) FILTER (WHERE status = 'reserved'), 0) AS code_reserved,
			coalesce(sum(credits) FILTER (WHERE status = 'settled'), 0) AS credits_used,
			coalesce(sum(reserved_credits) FILTER (WHERE status = 'reserved'), 0) AS credits_reserved`
		const set = `turns_used = a.turns_used, turns_reserved = a.turns_reserved, in_used = a.in_used, in_reserved = a.in_reserved,
			out_used = a.out_used, out_reserved = a.out_reserved, searches_used = a.searches_used, searches_reserved = a.searches_reserved,
			fetches_used = a.fetches_used, fetches_reserved = a.fetches_reserved, code_used = a.code_used, code_reserved = a.code_reserved,
			credits_used = a.credits_used, credits_reserved = a.credits_reserved`
		if _, err := tx.Exec(ctx, `UPDATE guest_sessions g SET `+set+` FROM (
				SELECT g2.id, `+agg+` FROM guest_sessions g2 LEFT JOIN share_usage u ON u.session_id = g2.id AND u.link_id = $1
				WHERE g2.link_id = $1 GROUP BY g2.id) a
			WHERE g.id = a.id`, linkID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE share_links l SET `+set+`,
				attach_bytes = (SELECT coalesce(sum(size_bytes), 0) FROM attachments WHERE link_id = $1) +
				               (SELECT coalesce(sum(size_bytes), 0) FROM blob_deletions WHERE target = 's3' AND share_link_id = $1)
			FROM (SELECT `+agg+` FROM share_usage WHERE link_id = $1) a WHERE l.id = $1`, linkID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE share_storage_usage SET bytes =
			(SELECT coalesce(sum(size_bytes), 0) FROM attachments WHERE guest_session_id IS NOT NULL) +
			(SELECT coalesce(sum(size_bytes), 0) FROM blob_deletions WHERE target = 's3' AND guest)
			WHERE id = 1`)
		return err
	})
}

// RecalcAllShareCounters runs RecalcShareCounters for every link that is
// not being deleted (weekly job). Busy links are skipped.
func (s *Store) RecalcAllShareCounters(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, "SELECT id::text FROM share_links WHERE state <> 'deleting' ORDER BY id")
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.RecalcShareCounters(ctx, id); err != nil && !errors.Is(err, ErrStorageBusy) && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}
