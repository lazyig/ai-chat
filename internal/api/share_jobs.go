package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"ai-chat/internal/db"
)

// Share janitor (docs/share-links-design.md 3.5, 6.3). Every instance runs
// it; the database makes that safe (idempotent settlement, SKIP LOCKED
// claims, an advisory lock per purge).

// StartShareJobs runs the share janitor until ctx ends: orphaned
// reservations are charged every JanitorInterval, expired links claimed and
// deleting links purged every PurgeInterval, counters recomputed every
// RecalcEvery. It runs whether or not SHARE_LINKS is on (retention still
// applies to existing guest data).
func (s *Server) StartShareJobs(ctx context.Context) {
	o := s.opts.Share
	go s.every(ctx, o.JanitorInterval, o.JanitorInterval, s.settleOrphans)
	go s.every(ctx, o.PurgeInterval, time.Minute, s.purgeShares)
	go s.every(ctx, o.RecalcEvery, 15*time.Minute, func(ctx context.Context) {
		if err := s.store.RecalcAllShareCounters(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("recompute share counters", "err", err)
		}
	})
}

// settleOrphans charges the whole reservation of turns that died without
// settling (crash): reserved longer than OrphanAge, their message gone or
// ended that long ago.
func (s *Server) settleOrphans(ctx context.Context) {
	total := 0
	for {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := s.store.SettleOrphans(sctx, s.opts.Share.OrphanAge, 50)
		cancel()
		total += n
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("settle orphaned guest reservations", "err", err)
			}
			break
		}
		if n < 50 {
			break
		}
	}
	if total > 0 {
		slog.Info("charged orphaned guest reservations", "count", total)
	}
}

// purgeShares claims links past purge_after, purges deleting links and
// deletes expired sessions past the retention.
func (s *Server) purgeShares(ctx context.Context) {
	o := s.opts.Share
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	claimed, err := s.store.ClaimExpiredLinks(cctx)
	cancel()
	if err != nil && ctx.Err() == nil {
		slog.Warn("claim expired share links", "err", err)
	}
	for _, id := range claimed {
		s.cancelGuestStreams(func(a *activeStream) bool { return a.linkID == id }, errLinkRevoked)
	}
	lctx, lcancel := context.WithTimeout(ctx, 30*time.Second)
	ids, err := s.store.DeletingLinks(lctx, 50)
	lcancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("list deleting share links", "err", err)
		}
		return
	}
	for _, id := range ids {
		pctx, pcancel := context.WithTimeout(ctx, 5*time.Minute)
		done, err := s.store.PurgeLink(pctx, id, s.opts.StaleAfter)
		pcancel()
		switch {
		case err != nil && !errors.Is(err, db.ErrNotFound):
			if ctx.Err() == nil {
				slog.Warn("purge share link", "link", id, "err", err)
			}
		case done:
			slog.Info("share link purged", "link", id)
		}
	}
	sctx, scancel := context.WithTimeout(ctx, 5*time.Minute)
	n, err := s.store.PurgeExpiredSessions(sctx, o.Retention, s.opts.StaleAfter, 50)
	scancel()
	if err != nil && ctx.Err() == nil {
		slog.Warn("purge expired guest sessions", "err", err)
	} else if n > 0 {
		slog.Info("purged expired guest sessions", "count", n)
	}
}
