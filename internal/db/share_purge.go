package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// --- lifecycle (design 6) ----------------------------------------------------

// ClaimExpiredLinks moves links past purge_after to deleting (L6 alone, id
// order, skipping rows another instance holds) and audits each claim.
func (s *Store) ClaimExpiredLinks(ctx context.Context) ([]string, error) {
	var ids []string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH c AS (SELECT id FROM share_links WHERE state <> 'deleting' AND purge_after < now()
				ORDER BY id FOR NO KEY UPDATE SKIP LOCKED)
			UPDATE share_links l SET state = 'deleting', deleting_at = now(), updated_at = now() FROM c WHERE l.id = c.id RETURNING l.id::text`)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		for _, id := range ids {
			if err := audit(ctx, tx, "system", "link.purge_claim", &id, nil); err != nil {
				return err
			}
		}
		return nil
	})
	return ids, err
}

// DeletingLinks lists links in state deleting (oldest claim first).
func (s *Store) DeletingLinks(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, "SELECT id::text FROM share_links WHERE state = 'deleting' ORDER BY deleting_at, id LIMIT $1", limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// purgeBatch is the number of conversations deleted per transaction.
const purgeBatch = 50

// liveGuestStreams reports a live (fresh) reserved stream of the link
// (sessionID "" = any session).
func liveGuestStreams(ctx context.Context, q querier, linkID, sessionID string, stale time.Duration) (bool, error) {
	var live bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM share_usage u JOIN messages m ON m.id = u.message_id
		WHERE u.link_id = $1 AND ($2 = '' OR u.session_id::text = $2) AND u.status = 'reserved' AND m.status = 'streaming'
		  AND m.updated_at > clock_timestamp() - make_interval(secs => $3))`, linkID, sessionID, stale.Seconds()).Scan(&live)
	return live, err
}

// deleteConversationsBatch deletes up to purgeBatch conversations matching
// cond (L2 in id order, cascading to L3/L4 and queueing blobs).
func deleteConversationsBatch(ctx context.Context, tx pgx.Tx, cond string, arg any) (int64, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM conversations WHERE id IN (
		SELECT id FROM conversations WHERE `+cond+` ORDER BY id LIMIT $2 FOR UPDATE)`, arg, purgeBatch)
	return tag.RowsAffected(), err
}

// PurgeLink deletes a deleting link with all its data (design 6.3): one
// instance at a time (advisory lock), not while a stream of the link is
// live, conversations in batches (the state is re-checked each time), then
// the drafts, sessions and the link itself (its ledger cascades). S3
// objects go through the deletion queue, which releases the storage
// counters once they are gone. done reports a completed purge.
func (s *Store) PurgeLink(ctx context.Context, linkID string, stale time.Duration) (done bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('share-purge:' || $1, 0))", linkID).Scan(&got); err != nil {
		return false, err
	}
	if !got {
		return false, nil
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, "SELECT pg_advisory_unlock(hashtextextended('share-purge:' || $1, 0))", linkID); err != nil {
			_ = conn.Conn().Close(uctx)
		}
	}()
	if live, err := liveGuestStreams(ctx, conn, linkID, "", stale); err != nil || live {
		return false, err
	}
	stillDeleting := func(tx pgx.Tx) (bool, error) {
		var state string
		err := tx.QueryRow(ctx, "SELECT state FROM share_links WHERE id = $1", linkID).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return state == LinkDeleting, err
	}
	for {
		var n int64
		abort := false
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			ok, err := stillDeleting(tx)
			if err != nil || !ok {
				abort = !ok
				return err
			}
			n, err = deleteConversationsBatch(ctx, tx, "link_id = $1", linkID)
			return err
		})
		if err != nil || abort {
			return false, err
		}
		if n < purgeBatch {
			break
		}
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		ok, err := stillDeleting(tx)
		if err != nil || !ok {
			return err
		}
		// L2 (anything created meanwhile) -> L4 drafts -> L5 sessions -> L6
		// link (L7 ledger cascades). Each level locked in id order.
		if _, err := tx.Exec(ctx, `DELETE FROM conversations WHERE id IN (SELECT id FROM conversations WHERE link_id = $1 ORDER BY id FOR UPDATE)`, linkID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM attachments WHERE id IN (SELECT id FROM attachments WHERE link_id = $1 ORDER BY id FOR UPDATE)`, linkID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM guest_sessions WHERE id IN (SELECT id FROM guest_sessions WHERE link_id = $1 ORDER BY id FOR UPDATE)`, linkID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM share_links WHERE id = $1 AND state = 'deleting'", linkID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			done = true
			return audit(ctx, tx, "system", "link.purged", &linkID, nil)
		}
		return nil
	})
	return done, err
}

// PurgeExpiredSessions deletes sessions (with their conversations and
// drafts) that expired or were revoked more than retention ago, in the
// link purge order per session. Returns the sessions deleted.
func (s *Store) PurgeExpiredSessions(ctx context.Context, retention, stale time.Duration, limit int) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id::text, s.link_id::text FROM guest_sessions s JOIN share_links l ON l.id = s.link_id
		WHERE l.state <> 'deleting' AND (s.expires_at < now() - make_interval(secs => $1) OR s.revoked_at < now() - make_interval(secs => $1))
		ORDER BY s.id LIMIT $2`, retention.Seconds(), limit)
	if err != nil {
		return 0, err
	}
	type pair struct{ sid, lid string }
	ps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		err := r.Scan(&p.sid, &p.lid)
		return p, err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range ps {
		if live, err := liveGuestStreams(ctx, s.pool, p.lid, p.sid, stale); err != nil || live {
			if err != nil {
				return n, err
			}
			continue
		}
		for {
			var k int64
			err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
				var err error
				k, err = deleteConversationsBatch(ctx, tx, "guest_session_id = $1", p.sid)
				return err
			})
			if err != nil {
				return n, err
			}
			if k < purgeBatch {
				break
			}
		}
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM conversations WHERE id IN (SELECT id FROM conversations WHERE guest_session_id = $1 ORDER BY id FOR UPDATE)`, p.sid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM attachments WHERE id IN (SELECT id FROM attachments WHERE guest_session_id = $1 ORDER BY id FOR UPDATE)`, p.sid); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "DELETE FROM guest_sessions WHERE id = $1", p.sid)
			return err
		})
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
