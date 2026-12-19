package db

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"ai-chat/internal/share"
)

// Guest metering (docs/share-links-design.md 3): every provider call of a
// guest turn happens inside a reservation taken under the session and link
// row locks; the turn is settled in the transaction of its final write (or
// alone, or by the janitor after a crash). The ledger (share_usage) row's
// parent is the link: it outlives the message.

// GuestTurnParams makes StartTurn reserve a guest turn (design 3.2).
type GuestTurnParams struct {
	// Plan re-checks the locked link policy against the turn (model,
	// regenerate/edit, message length, attachments) and computes the
	// reservation (share.Plan). It runs inside the transaction and must
	// not do I/O.
	Plan func(GuestPlanInput) (share.Reservation, error)
}

// GuestPlanInput is the locked state a guest reservation is decided from.
type GuestPlanInput struct {
	Policy        share.Policy
	PolicyVersion int
	Session, Link share.Counters
	// Conversation as updated by the turn (provider, model, settings).
	Conversation Conversation
	Provider     string
	Model        string
	Kind         TurnKind
	// History is what the provider receives (kept messages and the new
	// user message, with their raw frames and attachments).
	History []HistoryMessage
	// NewAttachments are the attachments of the new user message.
	NewAttachments []AttachmentMeta
	// Weights are the turn's credit weights (the current table, design 2.6).
	Weights share.TurnWeights
}

// GuestTurn is a started guest turn's reservation.
type GuestTurn struct {
	UsageID       string
	SessionID     string
	LinkID        string
	Policy        share.Policy
	PolicyVersion int
	Reservation   share.Reservation
}

// lockedGuest is the state read under the L5 and L6 locks.
type lockedGuest struct {
	session        share.Counters
	sessionRevoked bool
	sessionExpired bool
	link           share.Counters
	state          string
	expiresAt      *time.Time
	linkExpired    bool
	policy         share.Policy
	policyVersion  int
	enabled        bool
	weights        share.WeightTable
	weightsVersion int
}

// lockGuest takes L5 (session) then L6 (link) FOR NO KEY UPDATE and reads the kill
// switch (no lock).
func lockGuest(ctx context.Context, tx pgx.Tx, sessionID, linkID string) (lockedGuest, error) {
	var g lockedGuest
	dst := append([]any{&g.sessionRevoked, &g.sessionExpired}, counterDst(&g.session)...)
	dst = append(dst, &g.session.Conversations)
	err := tx.QueryRow(ctx, `SELECT revoked_at IS NOT NULL, expires_at <= now(), `+counterCols+`, conversations_created
		FROM guest_sessions WHERE id = $1 AND link_id = $2 FOR NO KEY UPDATE`, sessionID, linkID).Scan(dst...)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, ErrGuestSessionRequired
	}
	if err != nil {
		return g, err
	}
	var raw []byte
	dst = append([]any{&g.state, &g.expiresAt, &g.linkExpired, &raw, &g.policyVersion}, counterDst(&g.link)...)
	dst = append(dst, &g.link.Sessions, &g.link.AttachBytes)
	err = tx.QueryRow(ctx, `SELECT state, expires_at, expires_at IS NOT NULL AND expires_at <= now(), policy, policy_version, `+counterCols+`,
		sessions_created, attach_bytes FROM share_links WHERE id = $1 FOR NO KEY UPDATE`, linkID).Scan(dst...)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, ErrGuestSessionRequired
	}
	if err != nil {
		return g, err
	}
	if g.policy, err = share.ParseStored(raw); err != nil {
		return g, err
	}
	var wraw []byte
	if err = tx.QueryRow(ctx, "SELECT enabled, credit_weights, credit_weights_version FROM share_settings WHERE id = 1").Scan(&g.enabled, &wraw, &g.weightsVersion); err != nil {
		return g, err
	}
	g.weights, err = share.ParseStoredWeights(wraw)
	return g, err
}

// usable reports why new guest work is refused (nil = allowed).
func (g lockedGuest) usable() error {
	switch {
	case !g.enabled:
		return ErrShareDisabled
	case g.state != LinkActive:
		return ErrLinkRevoked
	case g.linkExpired:
		return &LinkExpiredError{ExpiredAt: *g.expiresAt}
	case g.sessionRevoked:
		return ErrSessionRevoked
	case g.sessionExpired:
		return ErrGuestSessionRequired
	}
	return nil
}

// maxAttemptsPerMinute bounds a session's turn attempts per minute when
// the policy sets no rate.
const maxAttemptsPerMinute = 30

// reserveGuestTurn reserves the turn (design 3.2): L5 -> L6 locks, state,
// rate and concurrency checks, the plan, counter updates and the ledger
// row (L7). Any error rolls the whole turn back.
func reserveGuestTurn(ctx context.Context, tx pgx.Tx, p StartTurnParams, conv Conversation, t Turn, stale time.Duration) (*GuestTurn, error) {
	sid, lid := p.Scope.sessionID, p.Scope.linkID
	g, err := lockGuest(ctx, tx, sid, lid)
	if err != nil {
		return nil, err
	}
	if err := g.usable(); err != nil {
		return nil, err
	}
	pol := g.policy

	// Rates: ledger rows that count (reserved, or settled as a turn). The
	// session's per-minute window also counts refunded attempts (pre-dispatch
	// failures still cost an upstream token count).
	var sMin, sHour, lMin, sMinRetry, sHourRetry, lMinRetry int64
	err = tx.QueryRow(ctx, `WITH u AS (SELECT session_id, created_at, (status = 'reserved' OR counts_turn) AS counts
			FROM share_usage WHERE link_id = $2 AND created_at > now() - interval '1 hour')
		SELECT
			count(*) FILTER (WHERE session_id = $1 AND created_at > now() - interval '1 minute'),
			count(*) FILTER (WHERE session_id = $1 AND counts),
			count(*) FILTER (WHERE counts AND created_at > now() - interval '1 minute'),
			coalesce(ceil(extract(epoch FROM min(created_at) FILTER (WHERE session_id = $1 AND created_at > now() - interval '1 minute') + interval '1 minute' - now())), 1)::bigint,
			coalesce(ceil(extract(epoch FROM min(created_at) FILTER (WHERE session_id = $1 AND counts) + interval '1 hour' - now())), 1)::bigint,
			coalesce(ceil(extract(epoch FROM min(created_at) FILTER (WHERE counts AND created_at > now() - interval '1 minute') + interval '1 minute' - now())), 1)::bigint
		FROM u`, sid, lid).Scan(&sMin, &sHour, &lMin, &sMinRetry, &sHourRetry, &lMinRetry)
	if err != nil {
		return nil, err
	}
	r := pol.Limits.Rate
	switch {
	case r.SessionTurnsPerMinute != nil && sMin >= *r.SessionTurnsPerMinute:
		return nil, &share.RateError{Scope: share.ScopeSession, RetryAfter: int(max(sMinRetry, 1))}
	case r.SessionTurnsPerHour != nil && sHour >= *r.SessionTurnsPerHour:
		return nil, &share.RateError{Scope: share.ScopeSession, RetryAfter: int(max(sHourRetry, 1))}
	case r.LinkTurnsPerMinute != nil && lMin >= *r.LinkTurnsPerMinute:
		return nil, &share.RateError{Scope: share.ScopeLink, RetryAfter: int(max(lMinRetry, 1))}
	case sMin >= maxAttemptsPerMinute:
		// Without a policy rate, attempts (refunded ones included) are still
		// bounded.
		return nil, &share.RateError{Scope: share.ScopeSession, RetryAfter: int(max(sMinRetry, 1))}
	}

	// Concurrency: live reservations (their message streams with a fresh
	// lease).
	var sLive, lLive int64
	err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE u.session_id = $1), count(*)
		FROM share_usage u JOIN messages m ON m.id = u.message_id
		WHERE u.link_id = $2 AND u.status = 'reserved' AND m.status = 'streaming'
		  AND m.updated_at > clock_timestamp() - make_interval(secs => $3)`, sid, lid, stale.Seconds()).Scan(&sLive, &lLive)
	if err != nil {
		return nil, err
	}
	if sLive >= pol.Limits.Concurrency.SessionStreams {
		return nil, &share.BusyError{Scope: share.ScopeSession}
	}
	if lLive >= pol.Limits.Concurrency.LinkStreams {
		return nil, &share.BusyError{Scope: share.ScopeLink}
	}

	var newAtts []AttachmentMeta
	if t.User != nil {
		newAtts = t.User.Attachments
	}
	hist := t.History
	tw := g.weights.For(t.Assistant.Provider, t.Assistant.Model, g.weightsVersion)
	rsv, err := p.Guest.Plan(GuestPlanInput{Policy: pol, PolicyVersion: g.policyVersion, Session: g.session, Link: g.link,
		Conversation: conv, Provider: t.Assistant.Provider, Model: t.Assistant.Model, Kind: p.Kind, History: hist, NewAttachments: newAtts,
		Weights: tw})
	if err != nil {
		return nil, err
	}
	// The credits always follow the reservation and the snapshot weights
	// (whatever the plan callback returned). A fast mode turn snapshots the
	// fast weights, so the true-up, continuations and settlement (which
	// all read the snapshot) charge it at the fast rates too.
	if rsv.Fast {
		tw = tw.WithFast()
	}
	rsv.Weights = tw
	rsv.Credits = tw.Cost(rsv.In, rsv.Out, rsv.Searches, rsv.Fetches, rsv.Code)
	twJSON, err := json.Marshal(tw)
	if err != nil {
		return nil, err
	}

	args := []any{rsv.In, rsv.Out, rsv.Searches, rsv.Fetches, rsv.Code, int64(rsv.Credits)}
	const add = `turns_reserved = turns_reserved + 1, in_reserved = in_reserved + $2, out_reserved = out_reserved + $3,
		searches_reserved = searches_reserved + $4, fetches_reserved = fetches_reserved + $5, code_reserved = code_reserved + $6,
		credits_reserved = credits_reserved + $7`
	if _, err := tx.Exec(ctx, "UPDATE guest_sessions SET "+add+" WHERE id = $1", append([]any{sid}, args...)...); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "UPDATE share_links SET "+add+", last_used_at = now() WHERE id = $1", append([]any{lid}, args...)...); err != nil {
		return nil, err
	}
	var usageID string
	err = tx.QueryRow(ctx, `INSERT INTO share_usage (link_id, session_id, conversation_id, message_id, provider, model, policy_version, status,
			reserved_in, reserved_out, reserved_searches, reserved_fetches, reserved_code, reserved_credits, credit_weights, max_credits)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'reserved', $8, $9, $10, $11, $12, $13, $14, $15) RETURNING id::text`,
		lid, sid, conv.ID, t.Assistant.ID, t.Assistant.Provider, t.Assistant.Model, g.policyVersion,
		rsv.In, rsv.Out, rsv.Searches, rsv.Fetches, rsv.Code, int64(rsv.Credits), string(twJSON), creditArg(pol.Limits.Turn.MaxCredits)).Scan(&usageID)
	if err != nil {
		return nil, err
	}
	return &GuestTurn{UsageID: usageID, SessionID: sid, LinkID: lid, Policy: pol, PolicyVersion: g.policyVersion, Reservation: rsv}, nil
}

// usageOwner reads the (immutable) session and link of a ledger row
// without locking it (so L5/L6 can be locked first).
func usageOwner(ctx context.Context, q querier, usageID string) (sid, lid string, err error) {
	err = q.QueryRow(ctx, "SELECT session_id::text, link_id::text FROM share_usage WHERE id = $1", usageID).Scan(&sid, &lid)
	return sid, lid, notFound(err)
}

// inputChange is a change of a reservation's input (true-up or
// continuation).
type inputChange struct {
	continuation bool
	// newIn returns the new reserved input from the current one.
	newIn func(cur int64, p share.Policy) (int64, error)
	// overTurnCredits is the error when the credits would exceed the turn's
	// credit cap (the cap of the turn's policy snapshot, stored on its
	// ledger row).
	overTurnCredits func(p share.Policy, limit share.Credits) error
	// minOut > 0 lets the reserved output shrink (not below minOut) when the
	// credits cannot pay for the new input otherwise (true-up, before
	// dispatch: the request's max_tokens is lowered to match).
	minOut int64
}

// changeInput changes a reservation's input under L5 -> L6 -> L7; the
// reserved credits follow (the row's weight snapshot). The link must still
// be usable. It returns the reserved output (lower than before only when
// ch.minOut allowed the cut).
func (s *Store) changeInput(ctx context.Context, usageID string, ch inputChange) (int64, error) {
	var outNow int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		sid, lid, err := usageOwner(ctx, tx, usageID)
		if err != nil {
			return err
		}
		g, err := lockGuest(ctx, tx, sid, lid)
		if err != nil {
			return err
		}
		if err := g.usableForRunningTurn(); err != nil {
			return err
		}
		var cur, rout, rs, rf, rc, curCredits int64
		var status string
		var wraw []byte
		var mc *share.Credits // the turn's own credit cap (its policy snapshot)
		if err := tx.QueryRow(ctx, `SELECT reserved_in, reserved_out, reserved_searches, reserved_fetches, reserved_code, reserved_credits,
				credit_weights, max_credits, status FROM share_usage WHERE id = $1 FOR UPDATE`, usageID).
			Scan(&cur, &rout, &rs, &rf, &rc, &curCredits, &wraw, &mc, &status); err != nil {
			return notFound(err)
		}
		if status != "reserved" {
			return ErrNotReserved
		}
		tw, err := share.ParseTurnWeights(wraw)
		if err != nil {
			return err
		}
		n, err := ch.newIn(cur, g.policy)
		if err != nil {
			return err
		}
		delta := n - cur
		if err := share.CheckDelta(g.policy, g.session, g.link, delta); err != nil {
			return err
		}
		check := func(credits int64) error {
			if credits <= curCredits {
				return nil
			}
			if mc != nil && credits > int64(*mc) {
				return ch.overTurnCredits(g.policy, *mc)
			}
			return share.CheckCreditDelta(g.policy, g.session, g.link, share.Credits(credits-curCredits))
		}
		newOut := rout
		credits := int64(tw.Cost(n, rout, rs, rf, rc))
		if err := check(credits); err != nil {
			if ch.minOut <= 0 {
				return err
			}
			// Pay for the larger input with output (within the minimum).
			budget := share.CreditsRemaining(g.policy, g.session, g.link)
			if budget < share.Credits(math.MaxInt64-curCredits) {
				budget += share.Credits(curCredits)
			}
			if mc != nil {
				budget = min(budget, *mc)
			}
			mo := tw.MaxOutput(budget, n, rs, rf, rc)
			if mo < ch.minOut || mo >= rout {
				return err
			}
			newOut = mo
			credits = int64(tw.Cost(n, newOut, rs, rf, rc))
			if err := check(credits); err != nil {
				return err
			}
		}
		dc, dout := credits-curCredits, newOut-rout
		const upd = `SET in_reserved = greatest(0, in_reserved + $2), credits_reserved = greatest(0, credits_reserved + $3),
			out_reserved = greatest(0, out_reserved + $4) WHERE id = $1`
		if _, err := tx.Exec(ctx, "UPDATE guest_sessions "+upd, sid, delta, dc, dout); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE share_links "+upd, lid, delta, dc, dout); err != nil {
			return err
		}
		inc := 0
		if ch.continuation {
			inc = 1
		}
		_, err = tx.Exec(ctx, "UPDATE share_usage SET reserved_in = $2, reserved_out = $3, reserved_credits = $4, continuations = continuations + $5 WHERE id = $1",
			usageID, n, newOut, credits, inc)
		outNow = newOut
		return err
	})
	return outNow, err
}

// usableForRunningTurn: a running turn may go on (expiry does not stop a
// started turn, design 1.10).
func (g lockedGuest) usableForRunningTurn() error {
	switch {
	case !g.enabled:
		return ErrShareDisabled
	case g.state != LinkActive:
		return ErrLinkRevoked
	case g.sessionRevoked:
		return ErrSessionRevoked
	}
	return nil
}

// AdjustInputReservation sets a reservation's input to the exact first
// input n plus extra (the step bounds of the turn's tool calls) before
// dispatch (true-up, design 3.3): *share.ContextBudgetError when n is above
// the turn's input cap (or the credits above the turn's credit cap),
// *share.QuotaError when the increase does not fit. When only the credits
// do not fit, the reserved output is cut (not below minOut, design 2.6);
// the returned output is what the request may produce.
func (s *Store) AdjustInputReservation(ctx context.Context, usageID string, n, extra, minOut int64) (int64, error) {
	return s.changeInput(ctx, usageID, inputChange{
		newIn: func(_ int64, p share.Policy) (int64, error) {
			if n > p.Limits.Turn.MaxInputTokens {
				return 0, &share.ContextBudgetError{MaxInputTokens: p.Limits.Turn.MaxInputTokens}
			}
			return n + extra, nil
		},
		overTurnCredits: func(p share.Policy, limit share.Credits) error {
			return &share.ContextBudgetError{MaxInputTokens: p.Limits.Turn.MaxInputTokens, MaxCredits: &limit}
		},
		minOut: minOut,
	})
}

// ReserveContinuation makes the reservation cover need input tokens before
// a paused tool run is continued (the continuation gate, design 3.3): it
// grows when need is above it (within the quota), never shrinks, and need
// above turnCap (the turn's input cap over all its requests) is refused
// (*share.QuotaError{scope turn}). The continuation is counted.
func (s *Store) ReserveContinuation(ctx context.Context, usageID string, need, turnCap int64) error {
	_, err := s.changeInput(ctx, usageID, inputChange{
		continuation: true,
		newIn: func(cur int64, _ share.Policy) (int64, error) {
			if turnCap > 0 && need > turnCap {
				return 0, &share.QuotaError{Scope: share.ScopeTurn, Metric: share.MetricInputTokens}
			}
			return max(cur, need), nil
		},
		overTurnCredits: func(share.Policy, share.Credits) error {
			return &share.QuotaError{Scope: share.ScopeTurn, Metric: share.MetricCredits}
		},
	})
	return err
}

// settleTx settles a ledger row (design 3.5) under L5 -> L6 -> L7; full
// charges the whole reservation (janitor). A settled row is left alone
// (idempotent); a purged link has nothing to settle.
func settleTx(ctx context.Context, tx pgx.Tx, st share.Settlement) error {
	return settleRow(ctx, tx, st)
}

// settleRow applies st; an Incomplete settlement charges the row's current
// reservation (read under the row lock).
func settleRow(ctx context.Context, tx pgx.Tx, st share.Settlement) error {
	sid, lid, err := usageOwner(ctx, tx, st.UsageID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "SELECT 1 FROM guest_sessions WHERE id = $1 FOR NO KEY UPDATE", sid); err != nil {
		return err
	}
	var linkPolicy []byte
	if err := tx.QueryRow(ctx, "SELECT policy FROM share_links WHERE id = $1 FOR NO KEY UPDATE", lid).Scan(&linkPolicy); err != nil {
		return notFound(err)
	}
	var rin, rout, rs, rf, rc, rcr, in, out, ws, wf, ce int64
	var counts bool
	var wraw []byte
	var prov, model string
	err = tx.QueryRow(ctx, `UPDATE share_usage SET status = 'settled', settled_at = now(), outcome = $2, dispatched = $3, usage_final = $4,
			input_tokens    = CASE WHEN $11 THEN greatest($5, reserved_in) ELSE $5 END,
			output_tokens   = CASE WHEN $11 THEN reserved_out ELSE $6 END,
			web_searches    = CASE WHEN $11 THEN reserved_searches ELSE $7 END,
			web_fetches     = CASE WHEN $11 THEN reserved_fetches ELSE $8 END,
			code_exec_turns = CASE WHEN $11 THEN reserved_code ELSE $9 END,
			counts_turn = $10
		WHERE id = $1 AND status = 'reserved'
		RETURNING reserved_in, reserved_out, reserved_searches, reserved_fetches, reserved_code, reserved_credits, credit_weights,
			input_tokens, output_tokens, web_searches, web_fetches, code_exec_turns, counts_turn, provider, model`,
		st.UsageID, st.Outcome, st.Dispatched, st.UsageFinal, st.Input, st.Output, st.Searches, st.Fetches, st.Code, st.CountsTurn, st.Incomplete && st.Dispatched).
		Scan(&rin, &rout, &rs, &rf, &rc, &rcr, &wraw, &in, &out, &ws, &wf, &ce, &counts, &prov, &model)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // already settled
	}
	if err != nil {
		return err
	}
	// The credits charged: the charged usage at the row's weight snapshot
	// (the same incomplete-usage and refund rules as the tokens).
	tw, err := share.ParseTurnWeights(wraw)
	if err != nil {
		return err
	}
	snapshot := any(nil) // keep the row's snapshot
	if wraw == nil {
		// No snapshot: a row from before credits, or reserved by an older,
		// credit-unaware binary (rollback / mixed versions). With a credit
		// cap on the link it is charged conservatively from the current
		// weights (and that snapshot is recorded), never as free.
		if cw, ok, err := noSnapshotWeights(ctx, tx, linkPolicy, prov, model); err != nil {
			return err
		} else if ok {
			tw = cw
			b, err := json.Marshal(cw)
			if err != nil {
				return err
			}
			snapshot = string(b)
		}
	}
	credits := int64(tw.Cost(in, out, ws, wf, ce))
	if _, err := tx.Exec(ctx, "UPDATE share_usage SET credits = $2, credit_weights = coalesce($3::jsonb, credit_weights) WHERE id = $1",
		st.UsageID, credits, snapshot); err != nil {
		return err
	}
	if in > rin || out > rout || ws > rs || wf > rf || credits > rcr {
		slog.WarnContext(ctx, "share: reservation exceeded", "usage", st.UsageID, "link", lid,
			"input", in, "reserved_in", rin, "output", out, "reserved_out", rout, "searches", ws, "reserved_searches", rs, "fetches", wf, "reserved_fetches", rf,
			"credits", credits, "reserved_credits", rcr)
	}
	turn := int64(0)
	if counts {
		turn = 1
	}
	args := []any{turn, rin, in, rout, out, rs, ws, rf, wf, rc, ce, rcr, credits}
	const upd = `turns_reserved = greatest(0, turns_reserved - 1), turns_used = turns_used + $2,
		in_reserved = greatest(0, in_reserved - $3), in_used = in_used + $4,
		out_reserved = greatest(0, out_reserved - $5), out_used = out_used + $6,
		searches_reserved = greatest(0, searches_reserved - $7), searches_used = searches_used + $8,
		fetches_reserved = greatest(0, fetches_reserved - $9), fetches_used = fetches_used + $10,
		code_reserved = greatest(0, code_reserved - $11), code_used = code_used + $12,
		credits_reserved = greatest(0, credits_reserved - $13), credits_used = credits_used + $14`
	if _, err := tx.Exec(ctx, "UPDATE guest_sessions SET "+upd+" WHERE id = $1", append([]any{sid}, args...)...); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE share_links SET "+upd+" WHERE id = $1", append([]any{lid}, args...)...)
	return err
}

// noSnapshotWeights are the weights for a ledger row without a snapshot:
// the current table's weights for its model when the link's policy has a
// credit cap (ok = false: no cap, the row costs nothing).
func noSnapshotWeights(ctx context.Context, tx pgx.Tx, linkPolicy []byte, prov, model string) (share.TurnWeights, bool, error) {
	pol, err := share.ParseStored(linkPolicy)
	if err != nil {
		return share.TurnWeights{}, false, err
	}
	l := pol.Limits
	if l.Link.Credits == nil && l.Session.Credits == nil && l.Turn.MaxCredits == nil {
		return share.TurnWeights{}, false, nil
	}
	cw, err := readCreditWeights(ctx, tx)
	if err != nil {
		return share.TurnWeights{}, false, err
	}
	return cw.Table.For(prov, model, cw.Version), true, nil
}

// creditArg is an optional credits value as a query argument.
func creditArg(c *share.Credits) any {
	if c == nil {
		return nil
	}
	return int64(*c)
}

// SettleUsage settles a ledger row on its own (the message was already
// ended by someone else: ErrNotStreaming). Idempotent.
func (s *Store) SettleUsage(ctx context.Context, st share.Settlement) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return settleTx(ctx, tx, st) })
}

// SettleOrphans charges the whole reservation of ledger rows whose turn
// died without settling (crash): reserved for longer than minAge while the
// message is gone or ended at least minAge ago. Candidates are read
// without locks; each is settled in its own transaction (L5 -> L6 -> L7),
// which re-checks status = 'reserved'.
func (s *Store) SettleOrphans(ctx context.Context, minAge time.Duration, limit int) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT u.id::text FROM share_usage u LEFT JOIN messages m ON m.id = u.message_id
		WHERE u.status = 'reserved' AND u.created_at < now() - make_interval(secs => $1)
		  AND (m.id IS NULL OR (m.status <> 'streaming' AND m.updated_at < now() - make_interval(secs => $1)))
		ORDER BY u.id LIMIT $2`, minAge.Seconds(), limit)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			return settleRow(ctx, tx, share.Settlement{UsageID: id, Outcome: share.OutcomeRecovered, Dispatched: true, CountsTurn: true, Incomplete: true})
		})
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// GuestStreamAllowed is the revocation watcher's check (design 1.10): the
// kill switch is on, the link is active and the session not revoked. A
// missing session is false.
func (s *Store) GuestStreamAllowed(ctx context.Context, sessionID string) (bool, error) {
	var ok *bool
	err := s.pool.QueryRow(ctx, `SELECT (SELECT enabled FROM share_settings WHERE id = 1) AND l.state = 'active' AND s.revoked_at IS NULL
		FROM guest_sessions s JOIN share_links l ON l.id = s.link_id WHERE s.id = $1`, sessionID).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return ok != nil && *ok, nil
}
