package api

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// snapshot is an immutable progress state handed to the persister. rev
// grows with every change, so a same-length replacement or a
// thinking-only stream is still saved.
type snapshot struct {
	rev     uint64
	content string
	parts   []byte // serialized display parts (nil = text only)
}

func (sn snapshot) size() int { return len(sn.content) + len(sn.parts) }

// persister saves progress and renews the stream lease from its own
// goroutine. The generate loop hands it the latest snapshot through a
// one-slot channel (a newer snapshot replaces an unsent one), so database
// latency never blocks deltas, pings or the client.
type persister struct {
	s      *Server
	id     string
	latest chan snapshot // cap 1, overwrite
	lost   chan struct{} // closed when the row is no longer ours (lease lost)
	// lastRenew is when the last successful renewal started (UnixNano); the
	// row's updated_at is at least that recent.
	lastRenew atomic.Int64
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
}

func (s *Server) startPersister(parent context.Context, id string) *persister {
	p := &persister{s: s, id: id, latest: make(chan snapshot, 1), lost: make(chan struct{}), done: make(chan struct{})}
	p.lastRenew.Store(time.Now().UnixNano()) // StartTurn just wrote the row
	p.ctx, p.cancel = context.WithCancel(parent)
	go p.run()
	return p
}

// offer hands over the current snapshot without blocking.
func (p *persister) offer(sn snapshot) {
	select {
	case p.latest <- sn:
		return
	default:
	}
	select { // replace the snapshot the persister has not picked up yet
	case <-p.latest:
	default:
	}
	select {
	case p.latest <- sn:
	default:
	}
}

// renewedAt is the start of the last successful renewal.
func (p *persister) renewedAt() time.Time { return time.Unix(0, p.lastRenew.Load()) }

// stop cancels any in-flight write and waits for the goroutine to exit.
func (p *persister) stop() {
	p.cancel()
	<-p.done
}

func (p *persister) run() {
	defer close(p.done)
	o := p.s.opts
	tick := time.NewTicker(min(o.SaveInterval, o.LeaseRenew))
	defer tick.Stop()
	var (
		pending   snapshot
		savedRev  uint64
		savedSize int
		lastSave  = time.Now()
	)
	for {
		select {
		case <-p.ctx.Done():
			return
		case pending = <-p.latest:
		case <-tick.C:
		}
		var (
			ok      bool
			err     error
			started = time.Now()
		)
		dirty := pending.rev != savedRev
		switch {
		case dirty && (time.Since(lastSave) >= o.SaveInterval || abs(pending.size()-savedSize) >= o.SaveChars):
			octx, cancel := context.WithTimeout(p.ctx, o.DBTimeout)
			ok, err = p.s.store.SaveMessageProgress(octx, p.id, pending.content, pending.parts)
			cancel()
			if err == nil && ok {
				lastSave, savedRev, savedSize = time.Now(), pending.rev, pending.size()
			}
		case time.Since(p.renewedAt()) >= o.LeaseRenew:
			octx, cancel := context.WithTimeout(p.ctx, o.DBTimeout)
			ok, err = p.s.store.HeartbeatMessage(octx, p.id)
			cancel()
		default:
			continue
		}
		if err != nil {
			if p.ctx.Err() == nil {
				slog.WarnContext(p.ctx, "persist stream progress", "id", p.id, "err", err)
			}
			continue
		}
		if !ok {
			close(p.lost)
			return
		}
		p.lastRenew.Store(started.UnixNano())
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
