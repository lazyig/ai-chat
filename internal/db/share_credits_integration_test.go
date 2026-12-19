//go:build integration

package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Credit accounting (docs/share-links-design.md 2.6) against PostgreSQL.

// creditTable weights the mock models at 10 µcr per input and output token
// (10 credits per 1M), 0.01 credit per search, 0.05 per code turn.
func creditTable(in, out share.Credits) share.WeightTable {
	return share.WeightTable{
		Models: []share.ModelWeight{{Pattern: "mock:*", Label: "mock", InputPerMTok: in, OutputPerMTok: out}},
		Tools:  share.ToolWeights{WebSearch: 10_000, WebFetch: 0, CodeExecTurn: 50_000},
	}
}

func setWeights(t *testing.T, s *Store, tbl share.WeightTable) CreditWeights {
	t.Helper()
	cw, err := s.SetCreditWeights(context.Background(), &tbl, "owner:test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return cw
}

// toolPlan reserves a 100-byte turn with the given tools wanted.
func toolPlan(want share.Tools) func(GuestPlanInput) (share.Reservation, error) {
	return func(in GuestPlanInput) (share.Reservation, error) {
		return share.Plan(share.PlanInput{Policy: in.Policy, Session: in.Session, Link: in.Link, Bound: share.InputBound{TextBytes: 100},
			Want: want, HasCounter: true, Weights: in.Weights})
	}
}

func creditTurn(ctx context.Context, s *Store, scope Scope, convID string, want share.Tools) (Turn, error) {
	return s.StartTurn(ctx, StartTurnParams{Scope: scope, Guest: &GuestTurnParams{Plan: toolPlan(want)}, ConversationID: convID,
		Kind: TurnSend, UserContent: "x", StaleAfter: time.Minute,
		Resolve: func(Conversation) (string, string, error) { return "mock", "mock-fast", nil }})
}

func usageCredits(t *testing.T, s *Store, linkID, usageID string) UsageRow {
	t.Helper()
	us, err := s.ListUsage(context.Background(), linkID, 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range us {
		if u.ID == usageID {
			return u
		}
	}
	t.Fatalf("no ledger row %s", usageID)
	return UsageRow{}
}

func cr(c share.Credits) *share.Credits { return &c }

func TestShareCreditWeightsStore(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	cw, err := s.GetCreditWeights(ctx)
	if err != nil || !cw.IsDefault || len(cw.Table.Models) != len(share.DefaultWeights().Models) {
		t.Fatalf("default: %+v %v", cw, err)
	}
	v0 := cw.Version
	cw = setWeights(t, s, creditTable(share.CreditUnit, 2*share.CreditUnit))
	if cw.IsDefault || cw.Version != v0+1 || cw.Table.Models[0].OutputPerMTok != 2*share.CreditUnit {
		t.Fatalf("saved: %+v", cw)
	}
	cw, err = s.SetCreditWeights(ctx, nil, "owner:x")
	if err != nil || !cw.IsDefault || cw.Version != v0+2 {
		t.Fatalf("reset: %+v %v", cw, err)
	}
	ev, err := s.ListAudit(ctx, "", 0, 5)
	if err != nil || ev[0].Action != "credit_weights.reset" || ev[1].Action != "credit_weights.update" {
		t.Fatalf("audit: %+v %v", ev, err)
	}
}

// TestShareCreditCapRace: concurrent turns from two pools (pods) against a
// link credit cap: the reserved credits never exceed it.
func TestShareCreditCapRace(t *testing.T) {
	_, s := shareSetup(t)
	s2 := secondStore(t)
	ctx := context.Background()
	setWeights(t, s, creditTable(10*share.CreditUnit, 10*share.CreditUnit))
	p := testPolicy()
	p.Limits.Link.Credits = cr(200_000) // 0.2 credit; a full turn reserves ~0.042
	p.Limits.Link.Sessions = 100
	l, _ := newLink(t, s, p, nil)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		ok      int
		total   share.Credits
		refused int
	)
	for i := 0; i < 24; i++ {
		_, sc := newSession(t, s, l.ID)
		conv := newConv(t, s, sc)
		st := s
		if i%2 == 1 {
			st = s2
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr, err := creditTurn(ctx, st, sc, conv.ID, share.Tools{})
			mu.Lock()
			defer mu.Unlock()
			var qe *share.QuotaError
			switch {
			case err == nil:
				ok++
				total += tr.Guest.Reservation.Credits
			case errors.As(err, &qe) && qe.Metric == share.MetricCredits:
				refused++
			default:
				t.Errorf("turn: %v", err)
			}
		}()
	}
	wg.Wait()
	c := linkCounters(t, s, l.ID)
	if total > 200_000 || c.CreditsReserved != int64(total) || ok < 4 || refused == 0 {
		t.Fatalf("ok %d refused %d total %d counters %+v", ok, refused, total, c)
	}
	if err := s.RecalcShareCounters(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if c2 := linkCounters(t, s, l.ID); c2.CreditsReserved != c.CreditsReserved {
		t.Fatalf("recalc %d vs %d", c2.CreditsReserved, c.CreditsReserved)
	}
}

func TestShareCreditSettlement(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	setWeights(t, s, creditTable(10*share.CreditUnit, 20*share.CreditUnit))
	p := testPolicy()
	p.Limits.Link.Credits = cr(10 * share.CreditUnit)
	l, _ := newLink(t, s, p, nil)
	g, sc := newSession(t, s, l.ID)
	conv := newConv(t, s, sc)
	w := creditTable(10*share.CreditUnit, 20*share.CreditUnit).For("mock", "mock-fast", 0)

	// Complete: the actual usage × weights (search included).
	tr, err := creditTurn(ctx, s, sc, conv.ID, share.Tools{WebSearch: true})
	if err != nil {
		t.Fatal(err)
	}
	rsv := tr.Guest.Reservation
	if rsv.Credits != w.Cost(rsv.In, rsv.Out, rsv.Searches, 0, 0) || rsv.Searches == 0 {
		t.Fatalf("reservation %+v", rsv)
	}
	if c := linkCounters(t, s, l.ID); c.CreditsReserved != int64(rsv.Credits) {
		t.Fatalf("reserved %d", c.CreditsReserved)
	}
	st := share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 50, OutputTokens: 20, WebSearches: 1, Final: true},
		Outcome: share.OutcomeComplete}, rsv)
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	want := w.Cost(50, 20, 1, 0, 0) // 500 + 400 + 10,000
	if want != 10_900 {
		t.Fatalf("cost %d", want)
	}
	c := linkCounters(t, s, l.ID)
	if c.CreditsUsed != int64(want) || c.CreditsReserved != 0 {
		t.Fatalf("complete: %+v", c)
	}
	if u := usageCredits(t, s, l.ID, tr.Guest.UsageID); u.Credits == nil || *u.Credits != int64(want) || u.ReservedCredits != int64(rsv.Credits) {
		t.Fatalf("ledger %+v", u)
	}
	used := c.CreditsUsed

	// Incomplete (stopped, no final usage): the whole current reservation.
	tr, _ = creditTurn(ctx, s, sc, conv.ID, share.Tools{WebSearch: true})
	if err := adjustIn(ctx, s, tr.Guest.UsageID, 300, tr.Guest.Reservation.Steps*tr.Guest.Reservation.StepBound); err != nil {
		t.Fatal(err)
	}
	cur := usageCredits(t, s, l.ID, tr.Guest.UsageID)
	st = share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 10}, Outcome: share.OutcomeInterrupted}, tr.Guest.Reservation)
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusInterrupted, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	u := usageCredits(t, s, l.ID, tr.Guest.UsageID)
	if u.Credits == nil || *u.Credits != cur.ReservedCredits || *u.Credits != int64(w.Cost(cur.ReservedIn, cur.ReservedOut, cur.ReservedS, 0, 0)) {
		t.Fatalf("incomplete: charged %v reserved %d", u.Credits, cur.ReservedCredits)
	}
	c = linkCounters(t, s, l.ID)
	if c.CreditsUsed != used+cur.ReservedCredits || c.CreditsReserved != 0 {
		t.Fatalf("incomplete counters %+v", c)
	}
	used = c.CreditsUsed

	// Refunds: pre-dispatch and provider-rejected turns cost no credits.
	for _, res := range []share.TurnResult{{Dispatched: false}, {Dispatched: true, Rejected: true}} {
		tr, _ = creditTurn(ctx, s, sc, conv.ID, share.Tools{WebSearch: true})
		st = share.Settle(res, tr.Guest.Reservation)
		st.UsageID = tr.Guest.UsageID
		if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Status: StatusError, Error: "x", Settlement: &st}); err != nil {
			t.Fatal(err)
		}
		if u := usageCredits(t, s, l.ID, tr.Guest.UsageID); u.Credits == nil || *u.Credits != 0 {
			t.Fatalf("refund %+v: %v", res, u.Credits)
		}
	}
	if c := linkCounters(t, s, l.ID); c.CreditsUsed != used || c.CreditsReserved != 0 {
		t.Fatalf("refund counters %+v", c)
	}

	// Janitor: a crashed turn is charged its whole reserved credits.
	tr, _ = creditTurn(ctx, s, sc, newConv(t, s, sc).ID, share.Tools{})
	if _, err := pool.Exec(ctx, "UPDATE messages SET status = 'interrupted', updated_at = now() - interval '3 minutes' WHERE id = $1", tr.Assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE share_usage SET created_at = now() - interval '3 minutes' WHERE id = $1", tr.Guest.UsageID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.SettleOrphans(ctx, 2*time.Minute, 50); err != nil || n != 1 {
		t.Fatalf("orphans %d %v", n, err)
	}
	c = linkCounters(t, s, l.ID)
	if c.CreditsUsed != used+int64(tr.Guest.Reservation.Credits) || c.CreditsReserved != 0 {
		t.Fatalf("janitor %+v rsv %d", c, tr.Guest.Reservation.Credits)
	}

	// Recalc rebuilds the same credits for the link and the session.
	sess := sessCounters(t, s, g.ID, l.ID)
	if _, err := pool.Exec(ctx, "UPDATE share_links SET credits_used = 1, credits_reserved = 99 WHERE id = $1", l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE guest_sessions SET credits_used = 1, credits_reserved = 99 WHERE id = $1", g.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecalcShareCounters(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if got := linkCounters(t, s, l.ID); got.CreditsUsed != c.CreditsUsed || got.CreditsReserved != 0 {
		t.Fatalf("recalc link %+v vs %+v", got, c)
	}
	if got := sessCounters(t, s, g.ID, l.ID); got.CreditsUsed != sess.CreditsUsed || got.CreditsReserved != 0 {
		t.Fatalf("recalc session %+v vs %+v", got, sess)
	}
}

func TestShareCreditTrueUpAndContinuation(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	setWeights(t, s, creditTable(10*share.CreditUnit, 10*share.CreditUnit))
	w := creditTable(10*share.CreditUnit, 10*share.CreditUnit).For("mock", "mock-fast", 0)
	p := testPolicy()
	p.Limits.Session = share.SessionLimits{}
	p.Limits.Link.Credits = cr(600_000)    // 0.6 credit
	p.Limits.Turn.MaxCredits = cr(500_000) // 0.5 credit per turn
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	tr, err := creditTurn(ctx, s, sc, newConv(t, s, sc).ID, share.Tools{})
	if err != nil {
		t.Fatal(err)
	}
	rsv := tr.Guest.Reservation
	id := tr.Guest.UsageID
	check := func(in int64) {
		t.Helper()
		u := usageCredits(t, s, l.ID, id)
		want := int64(w.Cost(in, rsv.Out, 0, 0, 0))
		if u.ReservedIn != in || u.ReservedCredits != want {
			t.Fatalf("in %d: row %d/%d want %d", in, u.ReservedIn, u.ReservedCredits, want)
		}
		if c := linkCounters(t, s, l.ID); c.CreditsReserved != want {
			t.Fatalf("link reserved %d want %d", c.CreditsReserved, want)
		}
	}
	// True-up down and up.
	if err := adjustIn(ctx, s, id, 50, 0); err != nil {
		t.Fatal(err)
	}
	check(50)
	if err := adjustIn(ctx, s, id, 20_000, 0); err != nil {
		t.Fatal(err)
	}
	check(20_000)
	// Continuation grows the credits.
	if err := s.ReserveContinuation(ctx, id, 30_000, 0); err != nil {
		t.Fatal(err)
	}
	check(30_000)
	// Over the turn's credit cap: refused (scope turn), nothing changes.
	var qe *share.QuotaError
	if err := s.ReserveContinuation(ctx, id, 49_000, 0); !errors.As(err, &qe) || qe.Scope != share.ScopeTurn || qe.Metric != share.MetricCredits {
		t.Fatalf("turn cap: %v", err)
	}
	check(30_000)
	// A true-up over the turn's credit cap is context_budget_exceeded.
	var ce *share.ContextBudgetError
	if err := adjustIn(ctx, s, id, 49_000, 0); !errors.As(err, &ce) || ce.MaxCredits == nil {
		t.Fatalf("true-up over the turn cap: %v", err)
	}
	// Over the link's remaining credits: refused (scope link).
	tr2, err := creditTurn(ctx, s, sc, newConv(t, s, sc).ID, share.Tools{})
	if err != nil {
		t.Fatal(err)
	}
	left := 600_000 - linkCounters(t, s, l.ID).CreditsReserved
	if err := s.ReserveContinuation(ctx, tr2.Guest.UsageID, tr2.Guest.Reservation.In+left/10+100, 0); !errors.As(err, &qe) || qe.Scope != share.ScopeLink || qe.Metric != share.MetricCredits {
		t.Fatalf("link credits: %v", err)
	}
}

func TestShareCreditToolReservationAndDrop(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	setWeights(t, s, creditTable(share.CreditUnit, share.CreditUnit)) // 1 µcr per token
	p := testPolicy()
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	all := share.Tools{WebSearch: true, WebFetch: true, CodeExecution: true}
	tr, err := creditTurn(ctx, s, sc, newConv(t, s, sc).ID, all)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.Guest.Reservation
	w := creditTable(share.CreditUnit, share.CreditUnit).For("mock", "mock-fast", 0)
	if !r.Tools.WebSearch || !r.Tools.WebFetch || !r.Tools.CodeExecution || r.Credits != w.Cost(r.In, r.Out, r.Searches, r.Fetches, 1) ||
		r.Credits < share.Credits(r.Searches)*10_000+50_000 {
		t.Fatalf("tool credits %+v", r)
	}
	// A link with less credits left than the tools cost: tools dropped.
	// (cheaper than the tools with the smallest output)
	p.Limits.Link.Credits = cr(w.Cost(r.In, share.MinOutput, r.Searches, r.Fetches, 1) - 1)
	l2, _ := newLink(t, s, p, nil)
	_, sc2 := newSession(t, s, l2.ID)
	tr, err = creditTurn(ctx, s, sc2, newConv(t, s, sc2).ID, all)
	if err != nil {
		t.Fatal(err)
	}
	r2 := tr.Guest.Reservation
	if !r2.CreditsLimited || r2.Fetches >= r.Fetches || r2.Credits > *p.Limits.Link.Credits || r2.Steps >= r.Steps {
		t.Fatalf("tools not dropped: %+v", r2)
	}
}

// TestShareCreditWeightEditsKeepHistory: the ledger keeps each turn's
// weights; editing the table changes neither settled rows nor reserved
// ones (they settle with their snapshot).
func TestShareCreditWeightEditsKeepHistory(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	v1 := setWeights(t, s, creditTable(10*share.CreditUnit, 10*share.CreditUnit))
	p := testPolicy()
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	conv := newConv(t, s, sc)
	settle := func(tr Turn) {
		t.Helper()
		st := share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 50, OutputTokens: 1000, Final: true},
			Outcome: share.OutcomeComplete}, tr.Guest.Reservation)
		st.UsageID = tr.Guest.UsageID
		if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete, Settlement: &st}); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := creditTurn(ctx, s, sc, conv.ID, share.Tools{})
	settle(a)
	b, _ := creditTurn(ctx, s, sc, conv.ID, share.Tools{}) // reserved before the edit
	v2 := setWeights(t, s, creditTable(100*share.CreditUnit, 100*share.CreditUnit))
	settle(b)
	c, _ := creditTurn(ctx, s, sc, conv.ID, share.Tools{})
	settle(c)
	ua, ub, uc := usageCredits(t, s, l.ID, a.Guest.UsageID), usageCredits(t, s, l.ID, b.Guest.UsageID), usageCredits(t, s, l.ID, c.Guest.UsageID)
	if *ua.Credits != 10_500 || *ub.Credits != 10_500 || *uc.Credits != 105_000 {
		t.Fatalf("credits %d %d %d", *ua.Credits, *ub.Credits, *uc.Credits)
	}
	wa, _ := share.ParseTurnWeights(ua.Weights)
	wc, _ := share.ParseTurnWeights(uc.Weights)
	if wa.Version != v1.Version || wc.Version != v2.Version || wa.Pattern != "mock:*" || wa.InputPerMTok != 10*share.CreditUnit {
		t.Fatalf("snapshots %+v %+v", wa, wc)
	}
	// Recalc sums the stored per-row credits (not today's weights).
	if err := s.RecalcShareCounters(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if got := linkCounters(t, s, l.ID); got.CreditsUsed != 126_000 {
		t.Fatalf("recalc %d", got.CreditsUsed)
	}
}

// adjustIn is a true-up without an output cut (minOut 0).
func adjustIn(ctx context.Context, s *Store, usageID string, n, extra int64) error {
	_, err := s.AdjustInputReservation(ctx, usageID, n, extra, 0)
	return err
}

// TestShareCreditTrueUpCutsOutput: when the exact input is larger than
// the first bound and the credits are fully reserved, the true-up pays
// for it with output (not below the minimum) instead of failing.
func TestShareCreditTrueUpCutsOutput(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	setWeights(t, s, creditTable(10*share.CreditUnit, 10*share.CreditUnit))
	p := testPolicy()
	p.Limits.Link.Credits = cr(20_000) // 0.02: the plan cuts the output to fill it
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	tr, err := creditTurn(ctx, s, sc, newConv(t, s, sc).ID, share.Tools{})
	if err != nil {
		t.Fatal(err)
	}
	r := tr.Guest.Reservation
	if r.Credits < 19_990 || r.MinOut != share.MinOutput {
		t.Fatalf("plan %+v", r)
	}
	// Without the cut the larger input does not fit.
	var qe *share.QuotaError
	if err := adjustIn(ctx, s, tr.Guest.UsageID, 300, 0); !errors.As(err, &qe) || qe.Metric != share.MetricCredits {
		t.Fatalf("no cut: %v", err)
	}
	out, err := s.AdjustInputReservation(ctx, tr.Guest.UsageID, 300, 0, r.MinOut)
	if err != nil || out >= r.Out || out < r.MinOut {
		t.Fatalf("cut: %d %v (was %d)", out, err, r.Out)
	}
	u := usageCredits(t, s, l.ID, tr.Guest.UsageID)
	c := linkCounters(t, s, l.ID)
	if u.ReservedOut != out || u.ReservedIn != 300 || u.ReservedCredits > 20_000 || c.OutReserved != out || c.CreditsReserved != u.ReservedCredits {
		t.Fatalf("row %+v counters %+v", u, c)
	}
	// Too large even with the minimum output: refused.
	if _, err := s.AdjustInputReservation(ctx, tr.Guest.UsageID, 1900, 0, r.MinOut); !errors.As(err, &qe) || qe.Metric != share.MetricCredits {
		t.Fatalf("over even at the minimum: %v", err)
	}
}

// TestShareCreditTurnCapIsSnapshot: true-up and continuation enforce the
// turn credit cap of the policy the turn was reserved under, not the
// link's current policy.
func TestShareCreditTurnCapIsSnapshot(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	setWeights(t, s, creditTable(10*share.CreditUnit, 10*share.CreditUnit))
	p := testPolicy()
	p.Limits.Turn.MaxCredits = cr(500_000)
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	tr, err := creditTurn(ctx, s, sc, newConv(t, s, sc).ID, share.Tools{})
	if err != nil {
		t.Fatal(err)
	}
	id := tr.Guest.UsageID
	// The owner removes the turn cap meanwhile: the running turn keeps it.
	p2 := p
	p2.Limits.Turn.MaxCredits = nil
	if _, err := s.UpdateLink(ctx, l.ID, LinkPatch{Policy: p2.MustJSON()}, time.Hour, "owner:x"); err != nil {
		t.Fatal(err)
	}
	var qe *share.QuotaError
	if err := s.ReserveContinuation(ctx, id, 49_000, 0); !errors.As(err, &qe) || qe.Scope != share.ScopeTurn || qe.Metric != share.MetricCredits {
		t.Fatalf("snapshot cap not enforced: %v", err)
	}
	var ce *share.ContextBudgetError
	if err := adjustIn(ctx, s, id, 49_000, 0); !errors.As(err, &ce) || ce.MaxCredits == nil || *ce.MaxCredits != 500_000 {
		t.Fatalf("true-up: %v", err)
	}
	// A turn reserved under the new policy has no cap.
	tr2, err := creditTurn(ctx, s, sc, newConv(t, s, sc).ID, share.Tools{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveContinuation(ctx, tr2.Guest.UsageID, 49_000, 0); err != nil {
		t.Fatalf("new turn: %v", err)
	}
	// Lowering the cap does not reject the first turn's in-cap growth.
	p3 := p
	p3.Limits.Turn.MaxCredits = cr(1)
	if _, err := s.UpdateLink(ctx, l.ID, LinkPatch{Policy: p3.MustJSON()}, time.Hour, "owner:x"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveContinuation(ctx, id, 30_000, 0); err != nil {
		t.Fatalf("in-cap growth after lowering: %v", err)
	}
}

// TestShareCreditNoSnapshotRows: rows without a weight snapshot (reserved
// by a credit-unaware binary during a rollback) are charged from the
// current weights when the link has a credit cap, and cost 0 otherwise.
func TestShareCreditNoSnapshotRows(t *testing.T) {
	pool, s := shareSetup(t)
	ctx := context.Background()
	setWeights(t, s, creditTable(10*share.CreditUnit, 10*share.CreditUnit))
	for _, capped := range []bool{true, false} {
		p := testPolicy()
		if capped {
			p.Limits.Link.Credits = cr(10 * share.CreditUnit)
		}
		l, _ := newLink(t, s, p, nil)
		_, sc := newSession(t, s, l.ID)
		tr, err := creditTurn(ctx, s, sc, newConv(t, s, sc).ID, share.Tools{})
		if err != nil {
			t.Fatal(err)
		}
		// What an 0008 binary writes: no credits, no snapshot.
		rc := int64(tr.Guest.Reservation.Credits)
		for _, q := range []string{
			"UPDATE share_usage SET credit_weights = NULL, reserved_credits = 0, max_credits = NULL WHERE id = $1",
		} {
			if _, err := pool.Exec(ctx, q, tr.Guest.UsageID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := pool.Exec(ctx, "UPDATE share_links SET credits_reserved = credits_reserved - $2 WHERE id = $1", l.ID, rc); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "UPDATE guest_sessions SET credits_reserved = credits_reserved - $2 WHERE link_id = $1", l.ID, rc); err != nil {
			t.Fatal(err)
		}
		st := share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 50, OutputTokens: 100, Final: true},
			Outcome: share.OutcomeComplete}, tr.Guest.Reservation)
		st.UsageID = tr.Guest.UsageID
		if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete, Settlement: &st}); err != nil {
			t.Fatal(err)
		}
		u := usageCredits(t, s, l.ID, tr.Guest.UsageID)
		c := linkCounters(t, s, l.ID)
		want := int64(0)
		if capped {
			want = 1500 // (50 + 100) tokens × 10 µcr
		}
		if u.Credits == nil || *u.Credits != want || c.CreditsUsed != want || c.CreditsReserved != 0 {
			t.Fatalf("capped=%v: charged %v counters %+v", capped, u.Credits, c)
		}
		if w, _ := share.ParseTurnWeights(u.Weights); capped && (u.Weights == nil || w.Pattern != "mock:*") {
			t.Fatalf("no snapshot recorded: %s", u.Weights)
		}
	}
}

// TestShareCreditFastTurn: a turn planned in fast mode snapshots the fast
// (2x token) weights; the reservation, the true-up and the settlement are
// all priced with them.
func TestShareCreditFastTurn(t *testing.T) {
	_, s := shareSetup(t)
	ctx := context.Background()
	tbl := creditTable(10*share.CreditUnit, 20*share.CreditUnit)
	setWeights(t, s, tbl)
	p := testPolicy()
	p.Limits.Link.Credits = cr(10 * share.CreditUnit)
	l, _ := newLink(t, s, p, nil)
	_, sc := newSession(t, s, l.ID)
	conv := newConv(t, s, sc)
	std := tbl.For("mock", "mock-fast", 0)
	fast := std.WithFast()

	plan := func(in GuestPlanInput) (share.Reservation, error) {
		if in.Weights.Fast {
			t.Errorf("plan input weights already fast: %+v", in.Weights)
		}
		return share.Plan(share.PlanInput{Policy: in.Policy, Session: in.Session, Link: in.Link, Bound: share.InputBound{TextBytes: 100},
			Want: share.Tools{WebSearch: true}, HasCounter: true, Weights: in.Weights, Fast: true})
	}
	tr, err := s.StartTurn(ctx, StartTurnParams{Scope: sc, Guest: &GuestTurnParams{Plan: plan}, ConversationID: conv.ID,
		Kind: TurnSend, UserContent: "x", StaleAfter: time.Minute,
		Resolve: func(Conversation) (string, string, error) { return "mock", "mock-fast", nil }})
	if err != nil {
		t.Fatal(err)
	}
	rsv := tr.Guest.Reservation
	if !rsv.Fast || rsv.Weights.InputPerMTok != 20*share.CreditUnit || rsv.Weights.OutputPerMTok != 40*share.CreditUnit ||
		rsv.Weights.WebSearch != std.WebSearch || rsv.Credits != fast.Cost(rsv.In, rsv.Out, rsv.Searches, 0, 0) {
		t.Fatalf("reservation %+v", rsv)
	}
	u := usageCredits(t, s, l.ID, tr.Guest.UsageID)
	if snap, err := share.ParseTurnWeights(u.Weights); err != nil || snap.Version == 0 || snap.InputPerMTok != fast.InputPerMTok || !snap.Fast {
		t.Fatalf("snapshot %s %v", u.Weights, err)
	}
	// The true-up re-prices the reservation with the fast snapshot.
	if err := adjustIn(ctx, s, tr.Guest.UsageID, 300, rsv.Steps*rsv.StepBound); err != nil {
		t.Fatal(err)
	}
	u = usageCredits(t, s, l.ID, tr.Guest.UsageID)
	if u.ReservedCredits != int64(fast.Cost(u.ReservedIn, u.ReservedOut, u.ReservedS, 0, 0)) {
		t.Fatalf("true-up %+v", u)
	}
	st := share.Settle(share.TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 50, OutputTokens: 20, WebSearches: 1, Final: true},
		Outcome: share.OutcomeComplete}, rsv)
	st.UsageID = tr.Guest.UsageID
	if _, _, err := s.FinishMessage(ctx, tr.Assistant.ID, MessageFinal{Content: "a", Status: StatusComplete, Settlement: &st}); err != nil {
		t.Fatal(err)
	}
	want := fast.Cost(50, 20, 1, 0, 0) // 2x(500 + 400) + 10,000
	if want != 11_800 || want != 2*std.Cost(50, 20, 0, 0, 0)+std.Cost(0, 0, 1, 0, 0) {
		t.Fatalf("cost %d", want)
	}
	if u := usageCredits(t, s, l.ID, tr.Guest.UsageID); u.Credits == nil || *u.Credits != int64(want) {
		t.Fatalf("settled %+v", u)
	}
	if c := linkCounters(t, s, l.ID); c.CreditsUsed != int64(want) || c.CreditsReserved != 0 {
		t.Fatalf("counters %+v", c)
	}
}
