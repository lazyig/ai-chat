package api

import (
	"context"
	"sync/atomic"
	"time"

	"ai-chat/internal/db"
)

// In-process stream registry: the streams running in this process
// (Server.active, by conversation), so they can be awaited, cancelled and
// shut down.

type activeStream struct {
	msgID string // the assistant message it streams
	// linkID / sessionID: a guest stream's link and session ("" = owner),
	// so revoking cancels it in this process at once.
	linkID, sessionID string
	cancel            context.CancelCauseFunc
	// abortFiles hard-cancels the stream's generated-file saver: lease
	// lost, conversation deleted, superseded, shutdown.
	abortFiles context.CancelCauseFunc
	// finalizing: the provider stream is over and generated files are
	// awaited; clientGone: the client stopped or disconnected (generation
	// goes on after a disconnect; only a stop ends it).
	finalizing, clientGone atomic.Bool
	done                   chan struct{}
}

// supersedable: the stream only stores generated files and its client is
// gone, so a new turn may start next to it (and then cancel those files).
func (a *activeStream) supersedable() bool { return a.finalizing.Load() && a.clientGone.Load() }

// WaitStreams blocks until all generation handlers have returned (including
// their final DB write) and background jobs started by them (auto titles)
// have finished, or ctx is done; then it cancels the jobs still running.
func (s *Server) WaitStreams(ctx context.Context) error {
	defer s.bgCancel()
	done := make(chan struct{})
	go func() { s.streams.Wait(); s.bg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitLocal waits briefly for a stream of this process on the same
// conversation to finish (e.g. the user hit stop and regenerated at once).
// It never grants anything: StartTurn's DB check decides.
// A stream that only stores generated files after its client left is not
// waited for: see supersedable.
func (s *Server) waitLocal(ctx context.Context, convID string) {
	s.mu.Lock()
	a := s.active[convID]
	s.mu.Unlock()
	if a == nil || a.supersedable() {
		return
	}
	t := time.NewTimer(s.opts.LocalWait)
	defer t.Stop()
	select {
	case <-a.done:
	case <-t.C:
	case <-ctx.Done():
	}
}

// register records a running stream so it can be cancelled (conversation
// deletion, link revocation) and awaited. The returned func unregisters it.
func (s *Server) register(convID, msgID string, g *db.GuestTurn, cancel, abortFiles context.CancelCauseFunc) (*activeStream, func()) {
	a := &activeStream{msgID: msgID, cancel: cancel, abortFiles: abortFiles, done: make(chan struct{})}
	if g != nil {
		a.linkID, a.sessionID = g.LinkID, g.SessionID
	}
	s.mu.Lock()
	s.active[convID] = a
	if s.shuttingDown {
		abortFiles(errShutdown)
	}
	s.mu.Unlock()
	return a, func() {
		s.mu.Lock()
		if s.active[convID] == a {
			delete(s.active, convID)
		}
		s.mu.Unlock()
		close(a.done)
	}
}

func (s *Server) cancelStream(convID string, cause error) {
	s.mu.Lock()
	a := s.active[convID]
	s.mu.Unlock()
	if a != nil {
		a.cancel(cause)
		a.abortFiles(cause) // also after the client left (the turn context is then already done)
	}
}

// stopWait bounds how long a stop request waits for the stream to appear
// in this process (its turn request may still be starting).
const stopWait = time.Second

// stopStream stops the generation of conversation convID in this process
// (the user's stop: the answer is stored as interrupted), if its stream
// matches (the requester's own: owner or guest session) and, when msgID is
// given, streams that message. It waits up to stopWait for a stream that is
// still starting, then up to LocalWait for the stopped stream's final
// write, so a read right after the stop sees the final state. It reports
// whether a stream was stopped.
func (s *Server) stopStream(ctx context.Context, convID, msgID string, mine func(a *activeStream) bool) bool {
	find := func() *activeStream {
		s.mu.Lock()
		defer s.mu.Unlock()
		if a := s.active[convID]; a != nil && mine(a) && (msgID == "" || a.msgID == msgID) {
			return a
		}
		return nil
	}
	a := find()
	if a == nil {
		t := time.NewTimer(stopWait)
		defer t.Stop()
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for a == nil {
			select {
			case <-tick.C:
				a = find()
			case <-t.C:
				return false
			case <-ctx.Done():
				return false
			}
		}
	}
	a.clientGone.Store(true)
	a.cancel(errClientStop)
	t := time.NewTimer(s.opts.LocalWait)
	defer t.Stop()
	select {
	case <-a.done:
	case <-t.C:
	case <-ctx.Done():
	}
	return true
}

// StopStreams cancels the generation of all streams of this process (the
// shutdown deadline passed: they end as interrupted and write their final
// state). Generation no longer depends on the request, so closing the
// connections alone would not end it.
func (s *Server) StopStreams() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.active {
		a.cancel(errShutdown)
	}
}

// BeginShutdown hard-cancels the generated-file savers of all streams (and
// of streams starting later): they remove their unpublished objects and the
// streams finish within the shutdown budget. Called shortly before the
// shutdown deadline (main), so files that finish in time are kept.
func (s *Server) BeginShutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shuttingDown = true
	for _, a := range s.active {
		a.abortFiles(errShutdown)
	}
}

// guestStreamMatch selects active guest streams to cancel.
type guestStreamMatch func(a *activeStream) bool

// cancelGuestStreams cancels this process's matching guest streams (their
// provider and their generated-file saver) at once: revocation,
// deletion, session end, kill switch (design 1.10).
func (s *Server) cancelGuestStreams(match guestStreamMatch, cause error) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.active {
		if a.sessionID != "" && match(a) {
			a.cancel(cause)
			a.abortFiles(cause)
			n++
		}
	}
	return n
}
