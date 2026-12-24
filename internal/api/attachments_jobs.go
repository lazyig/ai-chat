package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// deleteTimeout bounds one deletion call (a var for tests).
var deleteTimeout = time.Minute

const (
	generatedGCAfter = 10 * time.Minute
	deletionBatch    = 20
	deletionClaim    = 5 * time.Minute
	reconcileMinAge  = 24 * time.Hour
)

// StartAttachmentJobs runs the attachment GC, the blob deletion worker and
// the weekly reconcile until ctx ends. They are independent of the stream
// lease sweep so they never delay crash recovery.
func (s *Server) StartAttachmentJobs(ctx context.Context) {
	s.jobsMu.Lock()
	s.jobsCtx = ctx
	s.jobsMu.Unlock()
	if s.AttachmentsEnabled() {
		s.jobsOnce.Do(func() { s.startJobs(ctx) })
	}
}

func (s *Server) startJobs(ctx context.Context) {
	kick := make(chan struct{}, 1)
	go s.every(ctx, s.opts.Attach.GCInterval, 0, func(ctx context.Context) {
		if n := s.collectGarbage(ctx); n > 0 {
			select {
			case kick <- struct{}{}:
			default:
			}
		}
	})
	go s.deletionWorker(ctx, kick)
	go s.every(ctx, s.opts.Attach.ReconcileEvery, 10*time.Minute, s.reconcile)
}

// every runs fn after first (0 = at once) and then every period.
func (s *Server) every(ctx context.Context, period, first time.Duration, fn func(context.Context)) {
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		fn(ctx)
		t.Reset(period)
	}
}

func (s *Server) collectGarbage(ctx context.Context) int {
	total := 0
	for {
		gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := s.store.CollectGarbage(gctx, db.GCParams{
			UnboundAfter: s.opts.Attach.UnboundTTL, UploadAfter: s.opts.Attach.UnreferencedTTL,
			GeneratedAfter: generatedGCAfter, Limit: 100,
		})
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("attachment gc", "err", err)
			}
			return total
		}
		total += n
		if n < 100 {
			if total > 0 {
				slog.Info("attachment gc", "deleted", total)
			}
			return total
		}
	}
}

func (s *Server) deletionWorker(ctx context.Context, kick <-chan struct{}) {
	t := time.NewTicker(s.opts.Attach.DeleteInterval)
	defer t.Stop()
	for {
		for s.deleteBatch(ctx) == deletionBatch {
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

// deleteBatch claims and runs one batch of deletion jobs; it returns how
// many it claimed.
func (s *Server) deleteBatch(ctx context.Context) int {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	jobs, err := s.store.ClaimBlobDeletions(cctx, deletionBatch, deletionClaim)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("claim blob deletions", "err", err)
		}
		return 0
	}
	for _, j := range jobs {
		jctx, jcancel := context.WithTimeout(ctx, deleteTimeout)
		var err error
		if j.Target == db.TargetS3 {
			// A conditional job (a generated file whose publish outcome was
			// unknown): a row owns the object after all, so it stays and
			// its bytes stay counted.
			if _, lerr := s.store.AttachmentByObjectKey(jctx, j.Ref); lerr == nil {
				j.SizeBytes = 0
			} else if errors.Is(lerr, db.ErrNotFound) {
				err = s.deleteBlob(jctx, j)
			} else {
				err = lerr
			}
		} else {
			err = s.deleteBlob(jctx, j)
		}
		jcancel()
		// Bookkeeping gets its own deadline: a deletion that timed out must
		// still record its backoff (or failure).
		bctx, bcancel := context.WithTimeout(ctx, 10*time.Second)
		if err == nil {
			err = s.store.CompleteBlobDeletion(bctx, j)
		} else {
			cause := provider.StripURLQuery(err.Error())
			slog.Warn("blob deletion failed", "target", j.Target, "attempt", j.Attempts, "err", cause)
			err = s.store.RetryBlobDeletion(bctx, j, cause)
		}
		bcancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("update blob deletion", "id", j.ID, "err", err)
		}
	}
	return len(jobs)
}

// deleteBlob deletes one object or provider file. A missing object/file,
// a disabled provider or a different API key (account) count as done:
// nothing more can be deleted with the current configuration.
func (s *Server) deleteBlob(ctx context.Context, j db.BlobDeletion) error {
	switch j.Target {
	case db.TargetS3:
		return s.objects().Remove(ctx, j.Ref)
	case db.TargetAnthropic, db.TargetGemini, db.TargetOpenAI:
		pid := j.Target
		if j.Target == db.TargetGemini {
			pid = "google-aistudio"
		}
		p, ok := s.providers.Get(pid)
		fd, can := p.(provider.FileDeleter)
		if !ok || !can {
			return nil
		}
		acct := ""
		if j.Account != nil {
			acct = *j.Account
		}
		skipped, err := fd.DeleteFile(ctx, j.Ref, acct)
		if skipped {
			slog.Debug("provider file belongs to another key; dropped", "target", j.Target)
		}
		return err
	}
	return fmt.Errorf("unknown deletion target %q", j.Target)
}

// reconcile deletes objects older than a day that no attachment row or
// queued deletion knows (left by a crash between PUT and INSERT), then
// recomputes the storage counter (skipped while an upload holds the shared
// storage lock: its reservation is not recorded in a row yet).
func (s *Server) reconcile(ctx context.Context) {
	cutoff := time.Now().Add(-reconcileMinAge)
	var orphans int
	for _, prefix := range []string{"att/", "gen/"} {
		var batch []string
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			known, err := s.store.KnownObjectKeys(ctx, batch)
			if err != nil {
				return err
			}
			for _, k := range batch {
				if !known[k] {
					if err := s.objects().Remove(ctx, k); err != nil {
						return err
					}
					orphans++
				}
			}
			batch = batch[:0]
			return nil
		}
		err := s.objects().List(ctx, prefix, func(o blob.ObjectInfo) error {
			if o.LastModified.After(cutoff) {
				return nil
			}
			batch = append(batch, o.Key)
			if len(batch) >= 500 {
				return flush()
			}
			return nil
		})
		if err == nil {
			err = flush()
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("attachment reconcile", "prefix", prefix, "err", provider.StripURLQuery(err.Error()))
			}
			return
		}
	}
	if orphans > 0 {
		slog.Info("attachment reconcile: deleted orphaned objects", "count", orphans)
	}
	n, err := s.store.RecalcStorage(ctx)
	switch {
	case errors.Is(err, db.ErrStorageBusy):
		slog.Debug("attachment storage recount skipped: an upload is running")
	case err != nil:
		slog.Warn("recompute attachment storage", "err", err)
	default:
		slog.Debug("attachment storage recomputed", "bytes", n)
	}
}
