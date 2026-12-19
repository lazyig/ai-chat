package share

import (
	"errors"
	"testing"

	"ai-chat/internal/provider"
)

func TestSettleTable(t *testing.T) {
	rsv := Reservation{In: 5000, Out: 4096, Searches: 3, Fetches: 2, Code: 1}
	cases := []struct {
		name string
		res  TurnResult
		want Settlement
	}{
		{"pre-dispatch failure: full refund", TurnResult{Dispatched: false, Outcome: OutcomeError},
			Settlement{Outcome: OutcomeError, Dispatched: false}},
		{"pre-dispatch default outcome", TurnResult{}, Settlement{Outcome: OutcomePreDispatch}},
		{"provider rejected (no usage): one turn, no tokens", TurnResult{Dispatched: true, Rejected: true, Outcome: OutcomeError},
			Settlement{Outcome: OutcomeRejected, Dispatched: true, CountsTurn: true}},
		{"final usage: actual values, code 1 when declared",
			TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 1200, ToolInputTokens: 7, OutputTokens: 300, WebSearches: 1, Final: true, InputFinal: true}, Outcome: OutcomeComplete},
			Settlement{Outcome: OutcomeComplete, Dispatched: true, UsageFinal: true, CountsTurn: true, Input: 1207, Output: 300, Searches: 1, Code: 1}},
		{"not final (stopped): observed input only (the ledger applies the reservation)",
			TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 1200, OutputTokens: 50, InputFinal: true}, Outcome: OutcomeInterrupted},
			Settlement{Outcome: OutcomeInterrupted, Dispatched: true, CountsTurn: true, Incomplete: true, Input: 1200}},
		{"not final, reported input above the reservation",
			TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 9000}, Outcome: OutcomeError},
			Settlement{Outcome: OutcomeError, Dispatched: true, CountsTurn: true, Incomplete: true, Input: 9000}},
		{"normal end without usage: everything reserved",
			TurnResult{Dispatched: true, Outcome: OutcomeComplete},
			Settlement{Outcome: OutcomeComplete, Dispatched: true, CountsTurn: true, Incomplete: true}},
		{"rejected but usage arrived: charged as not final",
			TurnResult{Dispatched: true, HaveUsage: true, Rejected: true, Usage: provider.Usage{InputTokens: 10}, Outcome: OutcomeError},
			Settlement{Outcome: OutcomeError, Dispatched: true, CountsTurn: true, Incomplete: true, Input: 10}},
		{"lease lost / revoked mid-stream", TurnResult{Dispatched: true, HaveUsage: true, Usage: provider.Usage{InputTokens: 100, OutputTokens: 10}, Outcome: OutcomeRevoked},
			Settlement{Outcome: OutcomeRevoked, Dispatched: true, CountsTurn: true, Incomplete: true, Input: 100}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Settle(c.res, rsv); got != c.want {
				t.Fatalf("got %+v\nwant %+v", got, c.want)
			}
		})
	}
	if got := FullCharge(OutcomeRecovered); !got.Incomplete || got.Input != 0 || !got.CountsTurn || !got.Dispatched {
		t.Fatalf("%+v", got)
	}
}

func planInput() PlanInput {
	p := DefaultPolicy("anthropic", "claude-a")
	return PlanInput{Policy: p, Bound: InputBound{TextBytes: 1000}, ModelOutputLimit: 64000,
		Want: Tools{WebSearch: true, WebFetch: true, CodeExecution: true}, HasCounter: true}
}

func TestPlanBasics(t *testing.T) {
	r, err := Plan(planInput())
	if err != nil {
		t.Fatal(err)
	}
	// First step: 1000 bytes + 3 tool definitions; then one step bound
	// (turn.max_input_tokens) per allowed tool call: 3 searches + 2 fetches
	// + CodeCallsPerTurn.
	steps := int64(3 + 2 + CodeCallsPerTurn)
	if r.FirstInput != 1000+3*ToolDefinitionBound || r.Steps != steps || r.StepBound != 50_000 || r.In != r.FirstInput+steps*50_000 ||
		r.Out != 4096 || r.Searches != 3 || r.Fetches != 2 || r.Code != 1 || !r.InputExact || r.OutputCapped || r.InputLimited ||
		r.FetchContentTokens != 12_500 || r.TurnInputCap() != 50_000*(1+steps) {
		t.Fatalf("%+v", r)
	}
}

func TestPlanQuotas(t *testing.T) {
	// Turns: session then link.
	in := planInput()
	in.Session.TurnsUsed, in.Session.TurnsReserved = 39, 1
	if _, err := Plan(in); !isQuota(err, ScopeSession, MetricTurns) {
		t.Fatalf("%v", err)
	}
	in = planInput()
	in.Link.TurnsUsed = 200
	if _, err := Plan(in); !isQuota(err, ScopeLink, MetricTurns) {
		t.Fatalf("%v", err)
	}
	// Output: capped by the remaining budget (notice), refused below 256.
	in = planInput()
	in.Link.OutUsed = 300_000 - 1000
	r, err := Plan(in)
	if err != nil || r.Out != 1000 || !r.OutputCapped {
		t.Fatalf("%+v %v", r, err)
	}
	in.Link.OutReserved = 800
	if _, err := Plan(in); !isQuota(err, ScopeLink, MetricOutputTokens) {
		t.Fatalf("%v", err)
	}
	// With thinking shown, 1024 is the minimum.
	in = planInput()
	in.ShowThinking = true
	in.Session.OutUsed = 60_000 - 1000
	if _, err := Plan(in); !isQuota(err, ScopeSession, MetricOutputTokens) {
		t.Fatalf("%v", err)
	}
	// Input.
	in = planInput()
	in.Session.InUsed = 1_000_000 - 100
	if _, err := Plan(in); !isQuota(err, ScopeSession, MetricInputTokens) {
		t.Fatalf("%v", err)
	}
}

func TestPlanTools(t *testing.T) {
	// Searches left 4 in the link, turn max 3; session left 1.
	in := planInput()
	in.Link.SearchesUsed = 46
	in.Session.SearchesUsed = 14
	r, err := Plan(in)
	if err != nil || r.Searches != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	// No searches left: search and fetch are not declared.
	in.Session.SearchesUsed = 15
	r, err = Plan(in)
	if err != nil || r.Tools.WebSearch || r.Tools.WebFetch || r.Searches != 0 || r.Fetches != 0 || len(r.QuotaCut) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.FirstInput != 1000+ToolDefinitionBound || r.Steps != CodeCallsPerTurn { // only code execution is declared
		t.Fatalf("%+v", r)
	}
	// No code execution turns left; with an office file that is an error.
	in = planInput()
	in.Link.CodeUsed = 30
	r, err = Plan(in)
	if err != nil || r.Tools.CodeExecution || r.Code != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	in.HasOffice = true
	if _, err := Plan(in); !errors.As(err, new(*NeedsCodeError)) {
		t.Fatalf("%v", err)
	}
}

func TestPlanInputBounds(t *testing.T) {
	// A PDF has no bound: the turn cap, not exact.
	in := planInput()
	in.Bound.PDF = true
	r, err := Plan(in)
	if err != nil || r.FirstInput != 50_000 || r.InputExact {
		t.Fatalf("%+v %v", r, err)
	}
	// Without a counter only an exact bound within the cap may go.
	in.HasCounter = false
	if _, err := Plan(in); !errors.As(err, new(*ContextBudgetError)) {
		t.Fatalf("%v", err)
	}
	in = planInput()
	in.HasCounter = false
	in.Bound.TextBytes = 200_000
	if _, err := Plan(in); !errors.As(err, new(*ContextBudgetError)) {
		t.Fatalf("%v", err)
	}
	// Images count a constant each.
	in = planInput()
	in.Want = Tools{}
	in.Bound = InputBound{TextBytes: 10, Images: 2}
	if r, _ := Plan(in); r.In != 10+2*ImageTokenBound || r.Steps != 0 {
		t.Fatalf("%d", r.In)
	}
}

func TestCheckDelta(t *testing.T) {
	p := DefaultPolicy("anthropic", "claude-a")
	if err := CheckDelta(p, Counters{InUsed: 999_000}, Counters{}, 2000); !isQuota(err, ScopeSession, MetricInputTokens) {
		t.Fatalf("%v", err)
	}
	if err := CheckDelta(p, Counters{}, Counters{InReserved: 4_999_000}, 2000); !isQuota(err, ScopeLink, MetricInputTokens) {
		t.Fatalf("%v", err)
	}
	if err := CheckDelta(p, Counters{InUsed: 1_000_000}, Counters{}, -10); err != nil {
		t.Fatalf("a decrease is always allowed: %v", err)
	}
}

func TestQuotaOfExhausted(t *testing.T) {
	p := DefaultPolicy("anthropic", "claude-a")
	q := QuotaOf(p, Counters{TurnsUsed: 3, TurnsReserved: 1, Sessions: 2, AttachBytes: 10}, &Counters{TurnsUsed: 2, Conversations: 1}, nil)
	if q.Exhausted != nil || q.Link.Turns.Used != 4 || q.Session.Turns.Used != 2 || q.Session.Conversations.Used != 1 || q.Link.Sessions.Used != 2 {
		t.Fatalf("%+v", q)
	}
	q = QuotaOf(p, Counters{OutUsed: 300_000 - 100}, &Counters{}, nil)
	if q.Exhausted == nil || q.Exhausted.Scope != ScopeLink || q.Exhausted.Metric != MetricOutputTokens {
		t.Fatalf("%+v", q.Exhausted)
	}
	q = QuotaOf(p, Counters{}, &Counters{TurnsUsed: 40}, nil)
	if q.Exhausted == nil || q.Exhausted.Scope != ScopeSession || q.Exhausted.Metric != MetricTurns {
		t.Fatalf("%+v", q.Exhausted)
	}
	// The owner view has no session part.
	if q := QuotaOf(p, Counters{}, nil, nil); q.Session != nil {
		t.Fatal("owner quota has a session part")
	}
}

func isQuota(err error, scope, metric string) bool {
	var qe *QuotaError
	return errors.As(err, &qe) && qe.Scope == scope && qe.Metric == metric
}

// TestPlanToolsDegradeWithInputBudget: when the remaining input cannot
// cover a step bound per tool call, tools are reduced (fetch, then search,
// then code execution) instead of overspent; the reservation never
// exceeds what is left.
func TestPlanToolsDegradeWithInputBudget(t *testing.T) {
	in := planInput()
	in.Policy.Limits.Session = SessionLimits{}
	for _, c := range []struct {
		left             int64
		s, f, code, stps int64
	}{
		{10_000 + 8*50_000, 3, 2, 1, 8},
		{10_000 + 7*50_000, 3, 1, 1, 7},
		{10_000 + 5*50_000, 2, 0, 1, 5},
		{10_000 + 3*50_000, 0, 0, 1, 3},
		{10_000 + 2*50_000, 0, 0, 0, 0},
	} {
		in.Link.InUsed = in.Policy.Limits.Link.InputTokens - c.left
		r, err := Plan(in)
		if err != nil {
			t.Fatalf("left %d: %v", c.left, err)
		}
		if r.Searches != c.s || r.Fetches != c.f || r.Code != c.code || r.Steps != c.stps || r.In > c.left {
			t.Errorf("left %d: %+v", c.left, r)
		}
		if c.stps < 8 && (!r.InputLimited || len(r.QuotaCut) == 0 && c.stps < 5) {
			t.Errorf("left %d: not marked limited: %+v", c.left, r)
		}
	}
}
