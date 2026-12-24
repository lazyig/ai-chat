package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Guest parts of a stream (docs/share-links-design.md 1.10, 3.3–3.5).

// watchGuest is the revocation watcher of one guest stream: independent of
// progress saving, it checks the link, session and kill switch every
// WatchInterval (each check bounded by WatchTimeout) and stops the stream
// — the provider and the generated-file saver — when they no longer allow
// it, or when no check succeeded for WatchFailClosed (fail closed). It
// runs until ctx ends (the handler returns).
func (s *Server) watchGuest(ctx context.Context, sessionID string, stop func(cause error)) {
	o := s.opts.Share
	t := time.NewTicker(o.WatchInterval)
	defer t.Stop()
	lastOK := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		qctx, cancel := context.WithTimeout(ctx, o.WatchTimeout)
		ok, err := s.store.GuestStreamAllowed(qctx, sessionID)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && ok:
			lastOK = time.Now()
		case err == nil:
			slog.InfoContext(ctx, "guest stream stopped: link, session or sharing turned off", "session", sessionID)
			stop(errLinkRevoked)
			return
		case time.Since(lastOK) >= o.WatchFailClosed:
			slog.WarnContext(ctx, "guest stream stopped: link state unknown", "session", sessionID, "err", err)
			stop(errLinkCheckFailed)
			return
		default:
			slog.WarnContext(ctx, "guest link check failed", "session", sessionID, "err", err)
		}
	}
}

// guestStopKind maps a stream's cancel cause to the SSE error kind of a
// stopped guest stream ("" if it was not stopped for the link).
func guestStopKind(cause error) string {
	switch {
	case errors.Is(cause, errLinkRevoked):
		return KindLinkRevoked
	case errors.Is(cause, errLinkCheckFailed):
		return KindLinkCheckFailed
	}
	return ""
}

// guestNotices tells the guest how the turn is bounded (design 7.6):
// quota_capped when the output was reduced by the remaining budget,
// tools_limited when requested tools are off (policy, provider, quota) or
// have fewer uses.
func guestNotices(g *db.GuestTurn, providerID string, ownerCaps provider.Capabilities, stored ConversationSettings) []provider.Notice {
	var out []provider.Notice
	rsv, p := g.Reservation, g.Policy
	if rsv.OutputCapped {
		out = append(out, provider.Notice{Kind: NoticeQuotaCapped, Detail: map[string]any{"max_output_tokens": rsv.Out}})
	}
	requested := share.Tools{
		WebSearch:     stored.WebSearch && ownerCaps.WebSearch,
		WebFetch:      stored.WebSearch && stored.WebFetch && ownerCaps.WebFetch,
		CodeExecution: stored.CodeExecution && ownerCaps.CodeExecution,
	}
	disabled := rsv.Tools.Disabled(requested)
	fewer := rsv.Tools.WebSearch && rsv.Searches < p.Limits.Turn.MaxWebSearches ||
		rsv.Tools.WebFetch && rsv.Fetches < p.Limits.Turn.MaxWebFetches
	if len(disabled) == 0 && !fewer {
		return out
	}
	reason := "policy"
	switch {
	case len(rsv.QuotaCut) > 0 || fewer:
		reason = "quota"
	default:
		for _, t := range disabled {
			allowed := t == share.ToolWebSearch && p.Features.WebSearch || t == share.ToolWebFetch && p.Features.WebFetch ||
				t == share.ToolCodeExecution && p.Features.CodeExecution
			if allowed && !share.GuestEnforceable(providerID, t) {
				reason = "provider"
			}
		}
	}
	return append(out, provider.Notice{Kind: NoticeToolsLimited, Detail: map[string]any{
		"disabled": disabled, "web_search_max_uses": rsv.Searches, "web_fetch_max_uses": rsv.Fetches, "reason": reason}})
}

// guestRequest bounds a guest request (design 3.3): the link's fixed system
// prompt, the reserved tools with their uses (direct only), the output
// budget, the continuation gate.
func (s *Server) guestRequest(g *db.GuestTurn, req *provider.Request) {
	rsv := g.Reservation
	req.System = g.Policy.SystemPrompt
	req.Tools = provider.Tools{
		WebSearch: rsv.Tools.WebSearch, WebFetch: rsv.Tools.WebFetch, CodeExecution: rsv.Tools.CodeExecution,
		WebSearchMaxUses: int(rsv.Searches), WebFetchMaxUses: int(rsv.Fetches), ForceDirect: true,
		WebFetchMaxContentTokens: int(rsv.FetchContentTokens),
	}
	req.MaxTokens = int(rsv.Out)
	req.OutputBudget = int(rsv.Out)
	req.MaxContinuations = int(rsv.MaxContinuations)
	if rsv.Steps > 0 {
		// In-request bounds: no sampling step past the step bound, no more
		// tool calls than reserved.
		req.StepInputBound = int(rsv.StepBound)
		req.ToolStepLimit = int(rsv.Steps)
	}
	usageID := g.UsageID
	turnCap := rsv.TurnInputCap()
	req.Gate = func(ctx context.Context, c provider.Continuation) error {
		// The reservation must cover what the finished requests were billed,
		// the next request's first step and a step bound per remaining tool
		// call; the whole turn stays within its cap.
		need := int64(c.InputSoFar) + int64(c.InputBound) + int64(c.StepsLeft)*rsv.StepBound
		dctx, cancel := context.WithTimeout(ctx, 2*s.opts.DBTimeout)
		defer cancel()
		return s.store.ReserveContinuation(dctx, usageID, need, turnCap)
	}
}

// trueUp counts the request's input exactly and sets the reservation to it
// before dispatch (design 3.3). It returns the SSE error kind and message
// of a pre-dispatch failure ("" = go ahead).
func (s *Server) trueUp(ctx context.Context, p provider.Provider, g *db.GuestTurn, req *provider.Request) (kind, msg string) {
	counter, ok := p.(provider.InputCounter)
	if !ok {
		if share.GuestNeedsExactInput(p.ID()) {
			return KindInputCountFailed, "입력 크기를 확인하지 못했습니다. 다시 시도하세요"
		}
		return "", "" // the byte bound is the reservation
	}
	cctx, cancel := context.WithTimeout(ctx, s.opts.Share.CountTimeout)
	n, err := counter.CountInput(cctx, *req)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return provider.KindProvider, "stopped"
		}
		// A credit-limited turn with a positive input weight needs the exact
		// count: the byte bound omits the provider's message framing.
		if !share.GuestNeedsExactInput(p.ID()) && g.Reservation.InputExact && !(g.Reservation.CreditCapped && g.Reservation.Weights.InputPerMTok > 0) {
			slog.WarnContext(ctx, "guest input count failed; using the byte bound", "usage", g.UsageID, "err", err)
			return "", ""
		}
		slog.WarnContext(ctx, "guest input count failed", "usage", g.UsageID, "err", err)
		return KindInputCountFailed, "입력 크기를 확인하지 못했습니다. 다시 시도하세요"
	}
	dctx, dcancel := context.WithTimeout(ctx, 2*s.opts.DBTimeout)
	out, err := s.store.AdjustInputReservation(dctx, g.UsageID, int64(n), g.Reservation.Steps*g.Reservation.StepBound, g.Reservation.MinOut)
	dcancel()
	if err == nil && out > 0 && out < g.Reservation.Out {
		// The credits paid for a larger exact input with output (design 2.6).
		g.Reservation.Out = out
		req.MaxTokens, req.OutputBudget = int(out), int(out)
	}
	var qe *share.QuotaError
	var ce *share.ContextBudgetError
	switch {
	case err == nil:
		return "", ""
	case errors.As(err, &ce):
		return KindContextBudgetExceeded, ce.Error()
	case errors.As(err, &qe):
		return KindQuotaExhausted, "사용 한도에 도달했습니다 (" + qe.Scope + " " + qe.Metric + ")"
	case errors.Is(err, db.ErrLinkRevoked), errors.Is(err, db.ErrShareDisabled), errors.Is(err, db.ErrSessionRevoked):
		return KindLinkRevoked, "이 링크는 더 이상 사용할 수 없습니다"
	case ctx.Err() != nil:
		return provider.KindProvider, "stopped" // the client left before dispatch: refunded
	}
	slog.WarnContext(ctx, "guest input reservation", "usage", g.UsageID, "err", err)
	return KindInternal, "could not reserve the input; try again"
}

// rejectedByProvider reports a request the provider refused before any
// usage (billed by nobody): auth, rate limit, overload, context too long,
// a 4xx request error.
func rejectedByProvider(kind string, status int) bool {
	switch kind {
	case provider.KindAuth, provider.KindRateLimit, provider.KindOverloaded, provider.KindContextTooLong:
		return true
	}
	return status == 400 || status == 404 || status == 413 || status == 422
}

// guestOutcome is the ledger outcome of a finished turn.
func guestOutcome(status, errKind, errMsg string) string {
	switch {
	case errKind == KindLinkRevoked || errKind == KindLinkCheckFailed:
		return share.OutcomeRevoked
	case errKind == KindLeaseLost:
		return share.OutcomeLeaseLost
	case status == db.StatusComplete && errMsg == NoticeMaxTokens:
		return share.OutcomeMaxTokens
	case status == db.StatusComplete:
		return share.OutcomeComplete
	case status == db.StatusInterrupted:
		return share.OutcomeInterrupted
	}
	return share.OutcomeError
}

// settleAlone settles a guest turn on its own when its message was ended
// by someone else (ErrNotStreaming), within the final-write budget.
func (s *Server) settleAlone(rctx context.Context, st share.Settlement) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rctx), s.opts.FinalWriteTimeout)
	defer cancel()
	backoff := 100 * time.Millisecond
	for {
		actx, acancel := context.WithTimeout(ctx, s.opts.DBTimeout)
		err := s.store.SettleUsage(actx, st)
		acancel()
		if err == nil {
			return
		}
		slog.WarnContext(rctx, "settle guest usage", "usage", st.UsageID, "err", err)
		select {
		case <-ctx.Done():
			return // the janitor charges the reservation
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, time.Second)
	}
}

// quotaAfter reads the guest quota for the done/error event (nil if it
// cannot be read in time).
func (s *Server) quotaAfter(rctx context.Context, g *db.GuestTurn) *share.Quota {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rctx), 2*s.opts.DBTimeout)
	defer cancel()
	q, err := s.store.GuestQuota(ctx, g.SessionID, g.LinkID)
	if err != nil {
		slog.WarnContext(rctx, "read guest quota", "err", err)
		return nil
	}
	return &q
}
