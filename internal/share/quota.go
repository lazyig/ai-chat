package share

import (
	"fmt"
	"math"
	"slices"
	"time"

	"ai-chat/internal/provider"
)

// Quota scopes and metrics (Quota JSON keys, error details).
const (
	ScopeSession = "session"
	ScopeLink    = "link"
	// ScopeTurn: the turn's own input cap (continuation gate only; never
	// in an HTTP error).
	ScopeTurn = "turn"

	MetricTurns         = "turns"
	MetricInputTokens   = "input_tokens"
	MetricOutputTokens  = "output_tokens"
	MetricWebSearches   = "web_searches"
	MetricWebFetches    = "web_fetches"
	MetricCodeExecTurns = "code_exec_turns"
	MetricConversations = "conversations"
	MetricSessions      = "sessions"
	MetricAttachBytes   = "attach_bytes"
	MetricCredits       = "credits"
)

// Reservation constants (design 3.2).
const (
	// ImageTokenBound is the input reserved per image (largest provider
	// image cost after the client's 2000px downscale, with room).
	ImageTokenBound = 3300
	// ToolDefinitionBound is the input reserved per declared tool.
	ToolDefinitionBound = 3000
	// MinOutput is the smallest output reservation worth a turn; with
	// thinking shown it is MinOutputThinking.
	MinOutput         = 256
	MinOutputThinking = 1024
	// MinInputLeft: below this much remaining input the quota counts as
	// exhausted (Quota.exhausted).
	MinInputLeft = 1000
)

// QuotaError: a quota does not allow the operation (403 quota_exhausted, or
// SSE error kind quota_exhausted).
type QuotaError struct{ Scope, Metric string }

func (e *QuotaError) Error() string { return fmt.Sprintf("quota exhausted: %s %s", e.Scope, e.Metric) }

// RateError: a policy rate limit is hit (429 rate_limited).
type RateError struct {
	Scope      string
	RetryAfter int // seconds
}

func (e *RateError) Error() string { return "rate limited: " + e.Scope }

// BusyError: the session or link concurrency is in use (429 busy).
type BusyError struct{ Scope string }

func (e *BusyError) Error() string { return "too many responses at once for this " + e.Scope }

// PolicyError: the request asks for something the policy does not allow
// (forbidden_by_policy).
type PolicyError struct{ Field string }

func (e *PolicyError) Error() string { return "not allowed by the share policy: " + e.Field }

// ContextBudgetError: the input exceeds the turn's input bound, or the
// smallest reservation of the turn exceeds the turn's credit cap (413
// context_budget_exceeded; MaxCredits set in the second case).
type ContextBudgetError struct {
	MaxInputTokens int64
	MaxCredits     *Credits
}

func (e *ContextBudgetError) Error() string {
	if e.MaxCredits != nil {
		return fmt.Sprintf("the conversation is too long for one turn's credit cap (%s credits); continue in a new chat", *e.MaxCredits)
	}
	return fmt.Sprintf("the conversation is too long for one turn (max %d input tokens); continue in a new chat", e.MaxInputTokens)
}

// CountRequiredError: the turn has a credit limit and a positive input
// weight but the provider cannot count input exactly: the byte bound omits
// the provider's message framing, so the credit cap could be exceeded
// (design 2.6). 400 forbidden_by_policy {field: "model"}.
type CountRequiredError struct{}

func (e *CountRequiredError) Error() string {
	return "이 모델은 입력을 정확히 셀 수 없어 크레딧 한도가 있는 링크에서 쓸 수 없습니다"
}

// NeedsCodeError: office files attached but code execution cannot be
// declared for this turn (quota).
type NeedsCodeError struct{}

func (e *NeedsCodeError) Error() string {
	return "이 파일은 코드 실행이 필요하지만 남은 코드 실행 한도가 없습니다"
}

// Counters are the usage counters of a session or a link.
type Counters struct {
	TurnsUsed, TurnsReserved       int64
	InUsed, InReserved             int64
	OutUsed, OutReserved           int64
	SearchesUsed, SearchesReserved int64
	FetchesUsed, FetchesReserved   int64
	CodeUsed, CodeReserved         int64
	CreditsUsed, CreditsReserved   int64 // micro-credits
	Conversations                  int64 // session: conversations created
	Sessions                       int64 // link: sessions created
	AttachBytes                    int64 // link: stored attachment bytes
}

// Remaining is limit - used - reserved (MaxInt64 without a limit; never
// below 0).
func Remaining(limit *int64, used, reserved int64) int64 {
	if limit == nil {
		return math.MaxInt64
	}
	return max(0, *limit-used-reserved)
}

func lim(v int64) *int64 { return &v }

// InputBound is what the first input reservation E0 is computed from.
type InputBound struct {
	// TextBytes: UTF-8 bytes of the kept messages (content, parts,
	// provider_raw), the new message, the fixed system prompt and the text
	// attachments (a token is at least one byte).
	TextBytes int64
	Images    int  // image attachments
	PDF       bool // a PDF is attached (no bound: the turn cap applies)
	Tools     int  // tools declared (definition overhead)
}

// E0 is the first input reservation: min(bound, turn cap). exact reports a
// true upper bound (no PDF, bound within the cap): without an exact count
// (no counter, or counting failed) only an exact E0 may be dispatched.
func (b InputBound) E0(turnMax int64) (e0 int64, sum int64, exact bool) {
	sum = b.TextBytes + int64(b.Images)*ImageTokenBound + int64(b.Tools)*ToolDefinitionBound
	if b.PDF {
		return turnMax, sum, false
	}
	return min(sum, turnMax), sum, sum <= turnMax
}

// PlanInput is everything a turn reservation is decided from (under the
// session and link row locks).
type PlanInput struct {
	Policy  Policy
	Session Counters
	Link    Counters
	Bound   InputBound
	// ModelOutputLimit is the model's output token cap (0 = unknown).
	ModelOutputLimit int64
	// Want are the tools this turn would declare (policy ∧ caps ∧
	// enforceable ∧ conversation settings).
	Want         Tools
	ShowThinking bool
	// HasCounter: the provider can count input exactly before dispatch.
	HasCounter bool
	// HasOffice: the new message carries office files (need code execution).
	HasOffice bool
	// Weights are the turn's credit weights (design 2.6), at standard rates.
	Weights TurnWeights
	// Fast: the turn is sent in fast mode (settings ∧ caps ∧ policy); its
	// token weights are scaled (TurnWeights.WithFast).
	Fast bool
}

// Reservation is what a turn reserves (design 3.2) and how the turn must be
// bounded.
type Reservation struct {
	In, Out                  int64
	Searches, Fetches, Code  int64
	Tools                    Tools // declared tools after the quota
	QuotaCut                 []string
	OutputCapped             bool // Out < turn.max_output_tokens
	InputExact               bool // In is a true upper bound
	MaxInputTokens           int64
	MaxContinuations         int64
	ModelOutputLimitReported int64
	// Steps is the server tool calls the turn may make (searches + fetches
	// + CodeCallsPerTurn with code execution); StepBound the context one
	// sampling step may reach (turn.max_input_tokens); FirstInput the first
	// step's bound (E0). In = FirstInput + Steps*StepBound, and the whole
	// turn (all continuations) stays within StepBound*(1+Steps).
	Steps, StepBound, FirstInput int64
	// FetchContentTokens is web fetch's max_content_tokens (0 = no fetch).
	FetchContentTokens int64
	// InputLimited: tools were reduced because the remaining input could
	// not cover their step bound.
	InputLimited bool
	// Credits is the reserved credits: Weights.Cost(In, Out, Searches,
	// Fetches, Code). CreditsLimited: tools were reduced (or the output
	// cut) because the remaining credits could not cover them.
	Credits        Credits
	CreditsLimited bool
	Weights        TurnWeights
	// Fast: the turn was planned (and must be sent) in fast mode; Weights
	// are the fast weights.
	Fast bool
	// CreditCapped: a session, link or turn credit limit applies to the
	// turn. With a positive input weight such a turn is only dispatched
	// after an exact input count (no byte-bound fallback, design 2.6).
	CreditCapped bool
	// MinOut is the smallest output worth the turn (MinOutput, or
	// MinOutputThinking with thinking shown): the true-up may cut the output
	// down to it to pay for a larger exact input.
	MinOut int64
}

// CodeCallsPerTurn bounds the code execution calls of one guest turn (the
// code tool has no per-request use limit; the adapter cuts beyond it).
const CodeCallsPerTurn = 3

// TurnInputCap is the most input a guest turn may reserve across all its
// requests (continuations included).
func (r Reservation) TurnInputCap() int64 { return r.StepBound * (1 + r.Steps) }

// Plan checks the quotas and computes a turn's reservation. Turns are
// checked first, then input, output and tools. Errors: *QuotaError,
// *ContextBudgetError, *NeedsCodeError.
func Plan(in PlanInput) (Reservation, error) {
	p := in.Policy
	ls, ll := p.Limits.Session, p.Limits.Link
	turn := p.Limits.Turn
	if in.Fast {
		in.Weights = in.Weights.WithFast()
	}
	r := Reservation{MaxInputTokens: turn.MaxInputTokens, MaxContinuations: turn.MaxContinuations, Weights: in.Weights, Fast: in.Fast}
	w := in.Weights
	minOut := int64(MinOutput)
	if in.ShowThinking {
		minOut = MinOutputThinking
	}
	r.MinOut = minOut
	// Credits (design 2.6): the tightest of the session's, the link's and
	// the turn's credit budget (MaxInt64 = no credit limit).
	cb := creditBudgetOf(p, in.Session, in.Link)
	r.CreditCapped = !cb.unlimited()
	if r.CreditCapped && w.InputPerMTok > 0 && !in.HasCounter {
		return r, &CountRequiredError{}
	}

	if Remaining(ls.Turns, in.Session.TurnsUsed, in.Session.TurnsReserved) < 1 {
		return r, &QuotaError{ScopeSession, MetricTurns}
	}
	if Remaining(lim(ll.Turns), in.Link.TurnsUsed, in.Link.TurnsReserved) < 1 {
		return r, &QuotaError{ScopeLink, MetricTurns}
	}

	// Tools first (their definitions count toward the input bound).
	want := in.Want
	if !want.WebSearch {
		want.WebFetch = false
	}
	if want.WebSearch {
		r.Searches = min(turn.MaxWebSearches, Remaining(ls.WebSearches, in.Session.SearchesUsed, in.Session.SearchesReserved),
			Remaining(lim(ll.WebSearches), in.Link.SearchesUsed, in.Link.SearchesReserved))
		r.Tools.WebSearch = r.Searches > 0
		if !r.Tools.WebSearch {
			r.Searches = 0
			r.QuotaCut = append(r.QuotaCut, ToolWebSearch)
		}
	}
	if want.WebFetch {
		if r.Tools.WebSearch {
			r.Fetches = min(turn.MaxWebFetches, Remaining(ls.WebFetches, in.Session.FetchesUsed, in.Session.FetchesReserved),
				Remaining(lim(ll.WebFetches), in.Link.FetchesUsed, in.Link.FetchesReserved))
		}
		r.Tools.WebFetch = r.Fetches > 0
		if !r.Tools.WebFetch {
			r.Fetches = 0
			r.QuotaCut = append(r.QuotaCut, ToolWebFetch)
		}
	}
	if want.CodeExecution {
		if Remaining(ls.CodeExecTurns, in.Session.CodeUsed, in.Session.CodeReserved) >= 1 &&
			Remaining(lim(ll.CodeExecTurns), in.Link.CodeUsed, in.Link.CodeReserved) >= 1 {
			r.Code, r.Tools.CodeExecution = 1, true
		} else {
			r.QuotaCut = append(r.QuotaCut, ToolCodeExecution)
		}
	}
	if in.HasOffice && !r.Tools.CodeExecution {
		return r, &NeedsCodeError{}
	}

	// Input (design 3.2, 3.3): the first step's bound E0, plus one full step
	// (turn.max_input_tokens) for every server tool call the turn may make:
	// a tool loop re-reads its growing context inside one request, so each
	// call can cost up to a step's context. The adapter cuts the request
	// once a step's context would exceed the bound or the calls run out.
	// When the remaining input cannot cover it, tools are reduced (fetch,
	// then search, then code execution) rather than overspent.
	remIn := min(Remaining(ls.InputTokens, in.Session.InUsed, in.Session.InReserved),
		Remaining(lim(ll.InputTokens), in.Link.InUsed, in.Link.InReserved))
	stepBound := turn.MaxInputTokens
	var e0, sum int64
	var exact bool
	for {
		b := in.Bound
		b.Tools = 0
		for _, on := range []bool{r.Tools.WebSearch, r.Tools.WebFetch, r.Tools.CodeExecution} {
			if on {
				b.Tools++
			}
		}
		e0, sum, exact = b.E0(turn.MaxInputTokens)
		r.Steps = r.Searches + r.Fetches
		if r.Tools.CodeExecution {
			r.Steps += CodeCallsPerTurn
		}
		inputFits := e0+r.Steps*stepBound <= remIn
		creditFits := cb.unlimited() || w.Cost(e0+r.Steps*stepBound, minOut, r.Searches, r.Fetches, r.Code) <= cb.budget
		if inputFits && creditFits || r.Steps == 0 {
			break
		}
		cut := ""
		switch {
		case r.Fetches > 0:
			r.Fetches--
			if r.Fetches == 0 {
				r.Tools.WebFetch, cut = false, ToolWebFetch
			}
		case r.Searches > 0:
			r.Searches--
			if r.Searches == 0 {
				r.Tools.WebSearch, cut = false, ToolWebSearch
			}
		default:
			if in.HasOffice {
				if !inputFits {
					return r, &QuotaError{ScopeLink, MetricInputTokens}
				}
				return r, cb.err(turn.MaxInputTokens)
			}
			r.Tools.CodeExecution, r.Code, cut = false, 0, ToolCodeExecution
		}
		if inputFits {
			r.CreditsLimited = true
		} else {
			r.InputLimited = true
		}
		if cut != "" && !slices.Contains(r.QuotaCut, cut) {
			r.QuotaCut = append(r.QuotaCut, cut)
		}
	}
	if !in.HasCounter && (!exact || sum > turn.MaxInputTokens) {
		return r, &ContextBudgetError{MaxInputTokens: turn.MaxInputTokens}
	}
	r.StepBound, r.FirstInput, r.InputExact = stepBound, e0, exact
	r.In = e0 + r.Steps*stepBound
	if Remaining(ls.InputTokens, in.Session.InUsed, in.Session.InReserved) < r.In {
		return r, &QuotaError{ScopeSession, MetricInputTokens}
	}
	if Remaining(lim(ll.InputTokens), in.Link.InUsed, in.Link.InReserved) < r.In {
		return r, &QuotaError{ScopeLink, MetricInputTokens}
	}
	if r.Tools.WebFetch {
		r.FetchContentTokens = max(1000, min(25_000, stepBound/4))
	}

	// Output.
	remS := Remaining(ls.OutputTokens, in.Session.OutUsed, in.Session.OutReserved)
	remL := Remaining(lim(ll.OutputTokens), in.Link.OutUsed, in.Link.OutReserved)
	out := min(turn.MaxOutputTokens, remS, remL)
	if in.ModelOutputLimit > 0 {
		out = min(out, in.ModelOutputLimit)
	}
	if out < minOut {
		scope := ScopeLink
		if remS < minOut {
			scope = ScopeSession
		}
		return r, &QuotaError{scope, MetricOutputTokens}
	}
	capped := remS < turn.MaxOutputTokens || remL < turn.MaxOutputTokens
	if !cb.unlimited() {
		// The output is cut to what the remaining credits pay for.
		mo := w.MaxOutput(cb.budget, r.In, r.Searches, r.Fetches, r.Code)
		if mo < minOut {
			return r, cb.err(turn.MaxInputTokens)
		}
		if mo < out {
			out = mo
			r.CreditsLimited = true
		}
		capped = capped || mo < turn.MaxOutputTokens
	}
	r.Out = out
	r.OutputCapped = out < turn.MaxOutputTokens && capped
	r.Credits = w.Cost(r.In, r.Out, r.Searches, r.Fetches, r.Code)
	return r, nil
}

// creditBudget is the tightest credit budget of a turn and its scope.
type creditBudget struct {
	budget Credits
	scope  string // session | link | turn ("" = no limit)
	cap    *Credits
}

func (b creditBudget) unlimited() bool { return b.scope == "" }

// err is the refusal when even the smallest turn does not fit: quota
// exhausted for the session or link budget; for the turn's own cap the
// turn is too large (413 context_budget_exceeded with max_credits).
func (b creditBudget) err(maxInput int64) error {
	if b.scope == ScopeTurn {
		return &ContextBudgetError{MaxInputTokens: maxInput, MaxCredits: b.cap}
	}
	return &QuotaError{b.scope, MetricCredits}
}

func creditBudgetOf(p Policy, session, link Counters) creditBudget {
	b := creditBudget{budget: math.MaxInt64}
	if l := p.Limits.Session.Credits; l != nil {
		if rem := Credits(Remaining(creditLim(l), session.CreditsUsed, session.CreditsReserved)); rem < b.budget || b.scope == "" {
			b.budget, b.scope = rem, ScopeSession
		}
	}
	if l := p.Limits.Link.Credits; l != nil {
		if rem := Credits(Remaining(creditLim(l), link.CreditsUsed, link.CreditsReserved)); rem < b.budget || b.scope == "" {
			b.budget, b.scope = rem, ScopeLink
		}
	}
	if l := p.Limits.Turn.MaxCredits; l != nil && (*l < b.budget || b.scope == "") {
		b.budget, b.scope, b.cap = *l, ScopeTurn, l
	}
	return b
}

// CreditsRemaining is the smaller of the session's and the link's remaining
// credits (MaxInt64 without a credit limit).
func CreditsRemaining(p Policy, session, link Counters) Credits {
	return Credits(min(Remaining(creditLim(p.Limits.Session.Credits), session.CreditsUsed, session.CreditsReserved),
		Remaining(creditLim(p.Limits.Link.Credits), link.CreditsUsed, link.CreditsReserved)))
}

// CheckCreditDelta checks that delta more credits fit the session and the
// link (true-up, continuation): *QuotaError{metric credits} otherwise.
func CheckCreditDelta(p Policy, session, link Counters, delta Credits) error {
	if delta <= 0 {
		return nil
	}
	if Remaining(creditLim(p.Limits.Session.Credits), session.CreditsUsed, session.CreditsReserved) < int64(delta) {
		return &QuotaError{ScopeSession, MetricCredits}
	}
	if Remaining(creditLim(p.Limits.Link.Credits), link.CreditsUsed, link.CreditsReserved) < int64(delta) {
		return &QuotaError{ScopeLink, MetricCredits}
	}
	return nil
}

// CheckDelta checks that delta more input fits the session and link
// (true-up, continuation): *QuotaError otherwise.
func CheckDelta(p Policy, session, link Counters, delta int64) error {
	if delta <= 0 {
		return nil
	}
	if Remaining(p.Limits.Session.InputTokens, session.InUsed, session.InReserved) < delta {
		return &QuotaError{ScopeSession, MetricInputTokens}
	}
	if Remaining(lim(p.Limits.Link.InputTokens), link.InUsed, link.InReserved) < delta {
		return &QuotaError{ScopeLink, MetricInputTokens}
	}
	return nil
}

// TurnResult is how a guest turn ended, as far as accounting is concerned.
type TurnResult struct {
	// Dispatched: the provider was called (p.Stream). A failure before it
	// (history, missing attachment, count failure, true-up over quota)
	// is refunded in full.
	Dispatched bool
	// HaveUsage: at least one usage event arrived.
	HaveUsage bool
	Usage     provider.Usage
	// Rejected: the provider refused the request (auth, 429, 529, 400,
	// context too long) — billed by nobody when no usage arrived.
	Rejected bool
	Outcome  string
}

// Settlement is the charge of a turn (written to the ledger row and the
// counters in the same transaction as the final message, design 3.5).
type Settlement struct {
	UsageID    string
	Outcome    string
	Dispatched bool
	UsageFinal bool
	CountsTurn bool
	// Incomplete: the usage is not final; the charge is taken from the
	// ledger row's CURRENT reservation under its lock (input =
	// max(Input, reserved input), output, searches, fetches = reserved), not
	// from a snapshot: true-up and continuations change the reservation
	// after the turn started.
	Incomplete bool
	Input      int64
	Output     int64
	Searches   int64
	Fetches    int64
	Code       int64
}

// Settle computes the charge (design 3.4 table).
func Settle(res TurnResult, rsv Reservation) Settlement {
	s := Settlement{Outcome: res.Outcome, Dispatched: res.Dispatched, UsageFinal: res.Usage.Final}
	switch {
	case !res.Dispatched:
		s.UsageFinal = false
		if s.Outcome == "" {
			s.Outcome = OutcomePreDispatch
		}
	case !res.HaveUsage && res.Rejected:
		s.CountsTurn, s.UsageFinal = true, false
		if s.Outcome == "" || s.Outcome == OutcomeError {
			s.Outcome = OutcomeRejected
		}
	case res.Usage.Final:
		s.CountsTurn = true
		s.Input = int64(res.Usage.InputTokens + res.Usage.ToolInputTokens)
		s.Output = int64(res.Usage.OutputTokens)
		s.Searches = int64(res.Usage.WebSearches)
		s.Fetches = int64(res.Usage.WebFetches)
		s.Code = rsv.Code
	default:
		// Not final: only the observed input travels; the storage layer
		// charges max(observed, reserved input) and the reserved output and
		// tools from the ledger row's CURRENT reservation under its lock (a
		// snapshot is stale after true-up and continuations).
		s.CountsTurn, s.Incomplete = true, true
		s.Input = int64(res.Usage.InputTokens + res.Usage.ToolInputTokens)
	}
	return s
}

// FullCharge is the janitor's settlement of a crashed turn: the whole
// current reservation (charged by the storage layer).
func FullCharge(outcome string) Settlement {
	return Settlement{Outcome: outcome, Dispatched: true, CountsTurn: true, Incomplete: true}
}

// Ledger outcomes.
const (
	OutcomeComplete    = "complete"
	OutcomeMaxTokens   = "max_tokens"
	OutcomeInterrupted = "interrupted"
	OutcomeError       = "error"
	OutcomeRejected    = "rejected"
	OutcomePreDispatch = "pre_dispatch"
	OutcomeRevoked     = "revoked"
	OutcomeLeaseLost   = "lease_lost"
	OutcomeRecovered   = "recovered"
)

// M is one quota metric: used = settled + reserved; limit nil = none.
type M struct {
	Used  int64  `json:"used"`
	Limit *int64 `json:"limit"`
}

// CM is the credits metric (decimal credits in JSON): used = settled +
// reserved; limit nil = none.
type CM struct {
	Used  Credits  `json:"used"`
	Limit *Credits `json:"limit"`
}

// SessionQuota is the session part of Quota.
type SessionQuota struct {
	Turns         M  `json:"turns"`
	InputTokens   M  `json:"input_tokens"`
	OutputTokens  M  `json:"output_tokens"`
	WebSearches   M  `json:"web_searches"`
	WebFetches    M  `json:"web_fetches"`
	CodeExecTurns M  `json:"code_exec_turns"`
	Conversations M  `json:"conversations"`
	Credits       CM `json:"credits"`
}

// LinkQuota is the link part of Quota.
type LinkQuota struct {
	Turns         M  `json:"turns"`
	InputTokens   M  `json:"input_tokens"`
	OutputTokens  M  `json:"output_tokens"`
	WebSearches   M  `json:"web_searches"`
	WebFetches    M  `json:"web_fetches"`
	CodeExecTurns M  `json:"code_exec_turns"`
	Sessions      M  `json:"sessions"`
	AttachBytes   M  `json:"attach_bytes"`
	Credits       CM `json:"credits"`
}

// Exhausted names the first quota that stops the next turn.
type Exhausted struct {
	Scope  string `json:"scope"`
	Metric string `json:"metric"`
}

// Quota is the quota view (design 7.1); Session is nil for the owner view.
type Quota struct {
	Session   *SessionQuota `json:"session,omitempty"`
	Link      LinkQuota     `json:"link"`
	ExpiresAt *time.Time    `json:"expires_at"`
	Exhausted *Exhausted    `json:"exhausted"`
}

// m is the credits metric in micro-credits (for the exhaustion checks).
func (c CM) m() M { return M{int64(c.Used), creditLim(c.Limit)} }

// QuotaOf builds the quota view; session is nil for the owner view.
func QuotaOf(p Policy, link Counters, session *Counters, expiresAt *time.Time) Quota {
	ll := p.Limits.Link
	q := Quota{ExpiresAt: expiresAt, Link: LinkQuota{
		Turns:         M{link.TurnsUsed + link.TurnsReserved, lim(ll.Turns)},
		InputTokens:   M{link.InUsed + link.InReserved, lim(ll.InputTokens)},
		OutputTokens:  M{link.OutUsed + link.OutReserved, lim(ll.OutputTokens)},
		WebSearches:   M{link.SearchesUsed + link.SearchesReserved, lim(ll.WebSearches)},
		WebFetches:    M{link.FetchesUsed + link.FetchesReserved, lim(ll.WebFetches)},
		CodeExecTurns: M{link.CodeUsed + link.CodeReserved, lim(ll.CodeExecTurns)},
		Sessions:      M{link.Sessions, lim(ll.Sessions)},
		AttachBytes:   M{link.AttachBytes, lim(ll.AttachBytes)},
		Credits:       CM{Credits(link.CreditsUsed + link.CreditsReserved), ll.Credits},
	}}
	if q.ExpiresAt != nil {
		t := q.ExpiresAt.UTC()
		q.ExpiresAt = &t
	}
	type check struct {
		scope, metric string
		m             M
		min           int64
	}
	var checks []check
	if session != nil {
		ls := p.Limits.Session
		s := *session
		q.Session = &SessionQuota{
			Turns:         M{s.TurnsUsed + s.TurnsReserved, ls.Turns},
			InputTokens:   M{s.InUsed + s.InReserved, ls.InputTokens},
			OutputTokens:  M{s.OutUsed + s.OutReserved, ls.OutputTokens},
			WebSearches:   M{s.SearchesUsed + s.SearchesReserved, ls.WebSearches},
			WebFetches:    M{s.FetchesUsed + s.FetchesReserved, ls.WebFetches},
			CodeExecTurns: M{s.CodeUsed + s.CodeReserved, ls.CodeExecTurns},
			Conversations: M{s.Conversations, ls.Conversations},
			Credits:       CM{Credits(s.CreditsUsed + s.CreditsReserved), ls.Credits},
		}
		checks = append(checks,
			check{ScopeSession, MetricTurns, q.Session.Turns, 1},
			check{ScopeLink, MetricTurns, q.Link.Turns, 1},
			check{ScopeSession, MetricOutputTokens, q.Session.OutputTokens, MinOutput},
			check{ScopeLink, MetricOutputTokens, q.Link.OutputTokens, MinOutput},
			check{ScopeSession, MetricInputTokens, q.Session.InputTokens, MinInputLeft},
			check{ScopeLink, MetricInputTokens, q.Link.InputTokens, MinInputLeft},
			check{ScopeSession, MetricCredits, q.Session.Credits.m(), 1},
			check{ScopeLink, MetricCredits, q.Link.Credits.m(), 1})
	} else {
		checks = append(checks,
			check{ScopeLink, MetricTurns, q.Link.Turns, 1},
			check{ScopeLink, MetricOutputTokens, q.Link.OutputTokens, MinOutput},
			check{ScopeLink, MetricInputTokens, q.Link.InputTokens, MinInputLeft},
			check{ScopeLink, MetricCredits, q.Link.Credits.m(), 1})
	}
	for _, c := range checks {
		if c.m.Limit != nil && *c.m.Limit-c.m.Used < c.min {
			q.Exhausted = &Exhausted{Scope: c.scope, Metric: c.metric}
			break
		}
	}
	return q
}
