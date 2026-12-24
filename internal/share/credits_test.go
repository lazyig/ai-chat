package share

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestParseCreditsAndJSON(t *testing.T) {
	ok := map[string]Credits{"0": 0, "0.05": 50_000, "1": CreditUnit, "12.5": 12_500_000, "0.000001": 1, "1e-2": 10_000, "2.10": 2_100_000, "-1.5": -1_500_000}
	for s, want := range ok {
		got, err := ParseCredits(s)
		if err != nil || got != want {
			t.Errorf("%q: %d %v (want %d)", s, got, err, want)
		}
	}
	for _, s := range []string{"", "abc", "0.0000001", "1/2", `"1"`, "1e30"} {
		if _, err := ParseCredits(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
	for _, c := range []Credits{0, 1, 50_000, CreditUnit, 12_345_678, -1_500_000} {
		b, _ := json.Marshal(c)
		var back Credits
		if err := json.Unmarshal(b, &back); err != nil || back != c {
			t.Errorf("round trip %d: %s %d %v", c, b, back, err)
		}
	}
	if b, _ := json.Marshal(Credits(50_000)); string(b) != "0.05" {
		t.Fatalf("0.05 marshals as %s", b)
	}
	var c Credits
	if err := json.Unmarshal([]byte(`"0.05"`), &c); err == nil {
		t.Fatal("a string accepted")
	}
}

func TestGlob(t *testing.T) {
	cases := []struct {
		p, s string
		want bool
	}{
		{"anthropic:claude-opus-*", "anthropic:claude-opus-5-5", true},
		{"anthropic:claude-opus-*", "anthropic:claude-sonnet-5", false},
		{"Anthropic:Claude-*", "anthropic:claude-x", true},
		{"google-*:gemini-*flash*", "google-aistudio:gemini-3.8-flash", true},
		{"google-*:gemini-*flash*", "google-agent-platform:gemini-3.5-flash-lite", true},
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{"*", "", true},
		{"a*b*c", "axxbyyc", true},
		{"a*b*c", "axxbyy", false},
		{"openai-compat-*:*", "openai-compat-local:qwen/qwen3", true},
	}
	for _, c := range cases {
		if got := Glob(c.p, c.s); got != c.want {
			t.Errorf("Glob(%q, %q) = %v", c.p, c.s, got)
		}
	}
}

func TestWeightMatchingOrderAndFallback(t *testing.T) {
	d := DefaultWeights()
	cases := []struct {
		provider, model string
		in, out         Credits
		unknown         bool
	}{
		{"anthropic", "claude-fable-5-2", 8 * CreditUnit, 40 * CreditUnit, false},
		{"anthropic", "claude-fable-5-2-20261109", 8 * CreditUnit, 40 * CreditUnit, false},
		{"anthropic", "claude-fable-5-1", 10 * CreditUnit, 50 * CreditUnit, false},
		{"anthropic", "claude-fable-5-20", 10 * CreditUnit, 50 * CreditUnit, false},
		{"anthropic", "claude-fable-5-3", 10 * CreditUnit, 50 * CreditUnit, false},
		{"anthropic", "claude-opus-5-5", 4 * CreditUnit, 20 * CreditUnit, false}, // before the generic opus-5 entry
		{"anthropic", "claude-opus-5-6", 4 * CreditUnit, 20 * CreditUnit, false},
		{"anthropic", "claude-opus-5-1", 5 * CreditUnit, 25 * CreditUnit, false},
		{"anthropic", "claude-opus-4-7", 5 * CreditUnit, 25 * CreditUnit, false},
		{"anthropic", "claude-sonnet-5-5", 2 * CreditUnit, 10 * CreditUnit, false},
		{"anthropic", "claude-sonnet-5-6", 2 * CreditUnit, 10 * CreditUnit, false},
		{"anthropic", "claude-sonnet-4-6", 3 * CreditUnit, 15 * CreditUnit, false},
		{"anthropic", "claude-haiku-5-5", 100_000, 500_000, false},
		{"anthropic", "claude-haiku-4-5", 1 * CreditUnit, 5 * CreditUnit, false},
		{"google-aistudio", "gemini-3.5-flash-lite", 500_000, 2 * CreditUnit, false}, // flash-lite before flash
		{"google-aistudio", "gemini-3.8-flash", 1 * CreditUnit, 5 * CreditUnit, false},
		{"google-agent-platform", "gemini-3.1-pro-preview", 4 * CreditUnit, 20 * CreditUnit, false},
		{"openai-compat-local", "llama", 0, 0, false},
		{"openai", "gpt-6.3-astra", 16 * CreditUnit, 60 * CreditUnit, false},
		{"openai", "gpt-6.2-astra", 16 * CreditUnit, 60 * CreditUnit, false},
		{"openai", "gpt-6-astra", 20 * CreditUnit, 75 * CreditUnit, false},
		{"openai", "gpt-6.2-sol", 4 * CreditUnit, 15 * CreditUnit, false},
		{"openai", "gpt-6.1-terra", 2 * CreditUnit, cr(7, 500_000), false},
		{"openai", "gpt-6-luna", 200_000, 750_000, false},
		{"openai", "gpt-5.2", cr(1, 750_000), 14 * CreditUnit, false},
		// No entry: the largest weights (GPT-6 Astra long context).
		{"google-aistudio", "gemini-4-argon", 20 * CreditUnit, 75 * CreditUnit, true},
		{"mock", "mock-fast", 20 * CreditUnit, 75 * CreditUnit, true},
		{"anthropic", "claude-opus-3", 20 * CreditUnit, 75 * CreditUnit, true},
		{"openai", "unknown", 20 * CreditUnit, 75 * CreditUnit, true},
	}
	for _, c := range cases {
		w := d.For(c.provider, c.model, 7)
		if w.InputPerMTok != c.in || w.OutputPerMTok != c.out || w.Unknown != c.unknown || w.Version != 7 {
			t.Errorf("%s/%s: %+v", c.provider, c.model, w)
		}
		if w.WebSearch != 10_000 || w.WebFetch != 0 || w.CodeExecTurn != 50_000 {
			t.Errorf("tool weights %+v", w)
		}
	}
	// Order matters: a generic entry first shadows a specific one.
	tbl := WeightTable{Models: []ModelWeight{
		{Pattern: "anthropic:*", InputPerMTok: CreditUnit, OutputPerMTok: CreditUnit},
		{Pattern: "anthropic:claude-haiku-*", InputPerMTok: 1, OutputPerMTok: 1},
	}}
	if i := tbl.Match("anthropic", "claude-haiku-5"); i != 0 {
		t.Fatalf("first match wins: %d", i)
	}
	slices.Reverse(tbl.Models)
	if i := tbl.Match("anthropic", "claude-haiku-5"); i != 0 || tbl.For("anthropic", "claude-haiku-5", 0).InputPerMTok != 1 {
		t.Fatalf("reordered: %d", i)
	}
	if u := tbl.Unmatched([]ModelRef{{"anthropic", "x"}, {"google-aistudio", "y"}}); len(u) != 1 || u[0].Provider != "google-aistudio" {
		t.Fatalf("unmatched %v", u)
	}
}

func TestCostAndMaxOutput(t *testing.T) {
	w := TurnWeights{InputPerMTok: 100_000, OutputPerMTok: 500_000, WebSearch: 10_000, CodeExecTurn: 50_000} // haiku-5
	// 1M input tokens at 0.1 credit/MTok = 0.1 credit.
	if c := w.Cost(1_000_000, 0, 0, 0, 0); c != 100_000 {
		t.Fatalf("input cost %d", c)
	}
	// Rounds up to a whole micro-credit.
	if c := w.Cost(1, 0, 0, 0, 0); c != 1 {
		t.Fatalf("rounding %d", c)
	}
	if c := w.Cost(0, 0, 3, 0, 1); c != 80_000 {
		t.Fatalf("tools %d", c)
	}
	for _, budget := range []Credits{0, 1, 999, 50_000, 123_456, CreditUnit} {
		for _, in := range []int64{0, 10, 5000, 400_000} {
			mo := w.MaxOutput(budget, in, 1, 0, 0)
			if mo < 0 {
				if w.Cost(in, 0, 1, 0, 0) <= budget {
					t.Errorf("budget %d in %d: -1 but the rest fits", budget, in)
				}
				continue
			}
			if w.Cost(in, mo, 1, 0, 0) > budget || w.Cost(in, mo+1, 1, 0, 0) <= budget {
				t.Errorf("budget %d in %d: max output %d not tight", budget, in, mo)
			}
		}
	}
	free := TurnWeights{}
	if free.MaxOutput(0, 1e9, 0, 0, 0) != math.MaxInt64 || free.Cost(1e9, 1e9, 9, 9, 9) != 0 {
		t.Fatal("zero weights must be free")
	}
	big := TurnWeights{InputPerMTok: 10_000 * CreditUnit, OutputPerMTok: 10_000 * CreditUnit}
	if c := big.Cost(math.MaxInt64, math.MaxInt64, 0, 0, 0); c != math.MaxInt64 {
		t.Fatalf("no saturation: %d", c)
	}
}

func TestNormalizeWeights(t *testing.T) {
	good := DefaultWeights().MustJSON()
	tbl, err := NormalizeWeights(good)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tbl.Models, DefaultWeights().Models) || tbl.Tools != DefaultWeights().Tools {
		t.Fatal("the default seed does not round-trip")
	}
	bad := []struct {
		name, body, path string
	}{
		{"no models", `{"models":[],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models"},
		{"no tools", `{"models":[{"pattern":"a:b","input_per_mtok":1,"output_per_mtok":1}]}`, "tools"},
		{"no colon", `{"models":[{"pattern":"claude","input_per_mtok":1,"output_per_mtok":1}],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models[0].pattern"},
		{"bad char", `{"models":[{"pattern":"a:b c","input_per_mtok":1,"output_per_mtok":1}],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models[0].pattern"},
		{"duplicate", `{"models":[{"pattern":"a:b","input_per_mtok":1,"output_per_mtok":1},{"pattern":"A:B","input_per_mtok":1,"output_per_mtok":1}],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models[1].pattern"},
		{"negative", `{"models":[{"pattern":"a:b","input_per_mtok":-1,"output_per_mtok":1}],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models[0].input_per_mtok"},
		{"too precise", `{"models":[{"pattern":"a:b","input_per_mtok":1,"output_per_mtok":0.0000001}],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models[0].output_per_mtok"},
		{"string number", `{"models":[{"pattern":"a:b","input_per_mtok":"1","output_per_mtok":1}],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models[0].input_per_mtok"},
		{"missing weight", `{"models":[{"pattern":"a:b","input_per_mtok":1}],"tools":{"web_search":0,"web_fetch":0,"code_exec_turn":0}}`, "models[0].output_per_mtok"},
		{"tool too big", `{"models":[{"pattern":"a:b","input_per_mtok":1,"output_per_mtok":1}],"tools":{"web_search":5000,"web_fetch":0,"code_exec_turn":0}}`, "tools.web_search"},
		{"unknown field", `{"models":[],"extra":1}`, ""},
	}
	for _, c := range bad {
		_, err := NormalizeWeights(json.RawMessage(c.body))
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if c.path == "" {
			continue
		}
		if !slices.ContainsFunc(ve.Errors, func(e FieldError) bool { return e.Path == c.path }) {
			t.Errorf("%s: no error at %s: %+v", c.name, c.path, ve.Errors)
		}
	}
	// Stored NULL = the defaults.
	if d, err := ParseStoredWeights(nil); err != nil || len(d.Models) != len(DefaultWeights().Models) {
		t.Fatal("NULL is not the default seed")
	}
}

func TestNormalizePolicyCredits(t *testing.T) {
	m := policyMap(t, DefaultPolicy("anthropic", "claude-a"))
	set(m, "limits.link.credits", 0.05, false)
	set(m, "limits.session.credits", json.Number("0.0125"), false)
	set(m, "limits.turn.max_credits", 1, false)
	p, w, err := normalizeMap(t, m, ForLink)
	if err != nil {
		t.Fatal(err)
	}
	if *p.Limits.Link.Credits != 50_000 || *p.Limits.Session.Credits != 12_500 || *p.Limits.Turn.MaxCredits != CreditUnit || len(w) != 0 {
		t.Fatalf("%+v %v", p.Limits, w)
	}
	// Stored and read back exactly.
	q, err := ParseStored(p.MustJSON())
	if err != nil || *q.Limits.Link.Credits != 50_000 {
		t.Fatalf("stored: %v", err)
	}
	if !strings.Contains(string(p.MustJSON()), `"credits":0.05`) {
		t.Fatalf("json: %s", p.MustJSON())
	}
	// Missing and null mean no credit limit; old policies stay valid.
	for _, del := range []bool{true, false} {
		m := policyMap(t, DefaultPolicy("anthropic", "claude-a"))
		set(m, "limits.link.credits", nil, del)
		set(m, "limits.turn.max_credits", nil, del)
		p, _, err := normalizeMap(t, m, ForLink)
		if err != nil || p.Limits.Link.Credits != nil || p.Limits.Turn.MaxCredits != nil {
			t.Fatalf("del=%v: %v", del, err)
		}
	}
	bad := []struct {
		path string
		v    any
	}{
		{"limits.link.credits", 0},
		{"limits.link.credits", -1},
		{"limits.link.credits", 2e6},
		{"limits.link.credits", "0.5"},
		{"limits.link.credits", json.Number("0.0000001")},
		{"limits.session.credits", 0},
		{"limits.turn.max_credits", 20000},
		{"limits.turn.max_credits", true},
	}
	for _, c := range bad {
		m := policyMap(t, DefaultPolicy("anthropic", "claude-a"))
		set(m, c.path, c.v, false)
		_, _, err := normalizeMap(t, m, ForLink)
		var ve *ValidationError
		if !errors.As(err, &ve) || !slices.ContainsFunc(ve.Errors, func(e FieldError) bool { return e.Path == c.path }) {
			t.Errorf("%s=%v: %v", c.path, c.v, err)
		}
	}
	// An integer limit must still be an integer.
	m = policyMap(t, DefaultPolicy("anthropic", "claude-a"))
	set(m, "limits.link.turns", "5", false)
	if _, _, err := normalizeMap(t, m, ForLink); err == nil {
		t.Fatal("a string integer accepted")
	}
}

func TestNormalizePolicyCreditWarnings(t *testing.T) {
	env := testEnv()
	tbl := WeightTable{Models: []ModelWeight{{Pattern: "anthropic:claude-a", InputPerMTok: CreditUnit, OutputPerMTok: 5 * CreditUnit}}}
	env.Weights = &tbl
	p := DefaultPolicy("anthropic", "claude-a")
	p.Models.Allowed = append(p.Models.Allowed, ModelRef{"anthropic", "claude-b"})
	// No credit limit: unknown weights do not matter.
	if _, w, err := Normalize(p.MustJSON(), env, ForLink); err != nil || len(w) != 0 {
		t.Fatalf("%v %v", w, err)
	}
	l, s := 2*CreditUnit, 3*CreditUnit
	p.Limits.Link.Credits, p.Limits.Session.Credits = &l, &s
	_, w, err := Normalize(p.MustJSON(), env, ForLink)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(w, ";")
	if !strings.Contains(all, "model anthropic/claude-b matches no credit weight") || !strings.Contains(all, "(1 / 5 credits") ||
		!strings.Contains(all, "limits.session.credits (3) is above the link limit (2)") {
		t.Fatalf("%v", w)
	}
	tbl.Models = []ModelWeight{{Pattern: "anthropic:*"}}
	if _, w, _ := Normalize(p.MustJSON(), env, ForLink); !strings.Contains(strings.Join(w, ";"), "credit weight 0") {
		t.Fatalf("%v", w)
	}
}

// creditPlan is a 100-byte turn on a haiku-5-weighted model.
func creditPlan(p Policy, sess, link Counters, want Tools) (Reservation, error) {
	return Plan(PlanInput{Policy: p, Session: sess, Link: link, Bound: InputBound{TextBytes: 100}, Want: want, HasCounter: true,
		Weights: DefaultWeights().For("anthropic", "claude-haiku-5-5", 1)})
}

func TestPlanCredits(t *testing.T) {
	base := DefaultPolicy("anthropic", "claude-haiku-5-5")
	base.Limits.Session = SessionLimits{}
	// No credit limit: credits are still computed for the reservation.
	r, err := creditPlan(base, Counters{}, Counters{}, Tools{})
	if err != nil || r.Credits != r.Weights.Cost(r.In, r.Out, 0, 0, 0) || r.Credits == 0 || r.CreditsLimited {
		t.Fatalf("%+v %v", r, err)
	}

	// A small link budget cuts the output to what it pays for.
	p := base
	c := Credits(1500) // 0.0015 credit: 100 input (10µ) + output at 0.5µ/token
	p.Limits.Link.Credits = &c
	r, err = creditPlan(p, Counters{}, Counters{}, Tools{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Out >= p.Limits.Turn.MaxOutputTokens || !r.OutputCapped || !r.CreditsLimited || r.Credits > c || r.Weights.Cost(r.In, r.Out+1, 0, 0, 0) <= c {
		t.Fatalf("output cut: %+v", r)
	}
	// Used credits count: what is left must pay for the minimum output.
	if _, err := creditPlan(p, Counters{}, Counters{CreditsUsed: 1450}, Tools{}); !isQuota(err, ScopeLink, MetricCredits) {
		t.Fatalf("exhausted: %v", err)
	}
	// The session budget binds first when smaller.
	s := Credits(100)
	p.Limits.Session.Credits = &s
	if _, err := creditPlan(p, Counters{}, Counters{}, Tools{}); !isQuota(err, ScopeSession, MetricCredits) {
		t.Fatalf("session: %v", err)
	}

	// Tools are dropped (fetch, search, code) when credits cannot cover
	// their reservation; reason quota.
	p = base
	c = 100_000 // 0.1 credit
	p.Limits.Link.Credits = &c
	r, err = creditPlan(p, Counters{}, Counters{}, Tools{WebSearch: true, WebFetch: true, CodeExecution: true})
	if err != nil {
		t.Fatal(err)
	}
	if !r.CreditsLimited || len(r.QuotaCut) == 0 || r.Credits > c {
		t.Fatalf("tools not reduced: %+v", r)
	}
	full, _ := creditPlan(base, Counters{}, Counters{}, Tools{WebSearch: true, WebFetch: true, CodeExecution: true})
	if r.Steps >= full.Steps {
		t.Fatalf("steps %d vs %d", r.Steps, full.Steps)
	}

	// The turn cap: the reservation stays within it; too small for any
	// turn is context_budget_exceeded (with max_credits).
	p = base
	tc := Credits(3000)
	p.Limits.Turn.MaxCredits = &tc
	r, err = creditPlan(p, Counters{}, Counters{}, Tools{WebSearch: true})
	if err != nil || r.Credits > tc || r.Tools.WebSearch {
		t.Fatalf("turn cap: %+v %v", r, err)
	}
	tc = 50
	var ce *ContextBudgetError
	if _, err := creditPlan(p, Counters{}, Counters{}, Tools{}); !errors.As(err, &ce) || ce.MaxCredits == nil || *ce.MaxCredits != 50 {
		t.Fatalf("tiny turn cap: %v", err)
	}

	// Free (local) models are never limited by credits.
	p = base
	c = 1
	p.Limits.Link.Credits = &c
	r, err = Plan(PlanInput{Policy: p, Link: Counters{CreditsUsed: 1}, Bound: InputBound{TextBytes: 100}, HasCounter: true,
		Weights: DefaultWeights().For("openai-compat-x", "llama", 1)})
	if err != nil || r.Credits != 0 {
		t.Fatalf("free model: %+v %v", r, err)
	}
}

func TestCheckCreditDeltaAndQuotaView(t *testing.T) {
	p := DefaultPolicy("anthropic", "claude-a")
	l, s := Credits(1000), Credits(500)
	p.Limits.Link.Credits, p.Limits.Session.Credits = &l, &s
	if err := CheckCreditDelta(p, Counters{CreditsUsed: 400}, Counters{}, 100); err != nil {
		t.Fatal(err)
	}
	if err := CheckCreditDelta(p, Counters{CreditsUsed: 400}, Counters{}, 101); !isQuota(err, ScopeSession, MetricCredits) {
		t.Fatal(err)
	}
	if err := CheckCreditDelta(p, Counters{}, Counters{CreditsReserved: 950}, 51); !isQuota(err, ScopeLink, MetricCredits) {
		t.Fatal(err)
	}
	if err := CheckCreditDelta(p, Counters{CreditsUsed: 1e9}, Counters{}, -5); err != nil {
		t.Fatal("a decrease must always fit")
	}
	q := QuotaOf(p, Counters{CreditsUsed: 300, CreditsReserved: 200}, &Counters{CreditsUsed: 100}, nil)
	if q.Link.Credits.Used != 500 || *q.Link.Credits.Limit != 1000 || q.Session.Credits.Used != 100 || q.Exhausted != nil {
		t.Fatalf("%+v", q)
	}
	b, _ := json.Marshal(q)
	if !strings.Contains(string(b), `"credits":{"used":0.0005,"limit":0.001}`) {
		t.Fatalf("%s", b)
	}
	q = QuotaOf(p, Counters{CreditsUsed: 1000}, &Counters{}, nil)
	if q.Exhausted == nil || q.Exhausted.Metric != MetricCredits || q.Exhausted.Scope != ScopeLink {
		t.Fatalf("%+v", q.Exhausted)
	}
	q = QuotaOf(DefaultPolicy("anthropic", "claude-a"), Counters{CreditsUsed: 7}, nil, nil)
	if q.Link.Credits.Limit != nil || q.Link.Credits.Used != 7 || q.Exhausted != nil {
		t.Fatalf("no limit: %+v", q.Link.Credits)
	}
}

// TestPlanCreditCountRequired: a credit-limited turn with a positive
// input weight needs an exact input count (the byte bound omits framing).
func TestPlanCreditCountRequired(t *testing.T) {
	p := DefaultPolicy("anthropic", "claude-haiku-5-5")
	c := CreditUnit
	p.Limits.Link.Credits = &c
	in := PlanInput{Policy: p, Bound: InputBound{TextBytes: 100}, Weights: DefaultWeights().For("anthropic", "claude-haiku-5-5", 1)}
	var cre *CountRequiredError
	if _, err := Plan(in); !errors.As(err, &cre) {
		t.Fatalf("no counter: %v", err)
	}
	in.HasCounter = true
	r, err := Plan(in)
	if err != nil || !r.CreditCapped {
		t.Fatalf("with a counter: %+v %v", r, err)
	}
	// Free input weight, or no credit limit: the byte bound is enough.
	in.HasCounter = false
	in.Weights = DefaultWeights().For("openai-compat-x", "llama", 1)
	if _, err := Plan(in); err != nil {
		t.Fatalf("free input: %v", err)
	}
	in.Policy.Limits.Link.Credits = nil
	in.Weights = DefaultWeights().For("anthropic", "claude-haiku-5-5", 1)
	if r, err := Plan(in); err != nil || r.CreditCapped {
		t.Fatalf("no credit limit: %+v %v", r, err)
	}
	// The policy check warns about such models.
	env := testEnv()
	tbl := DefaultWeights()
	env.Weights = &tbl
	env.HasCounter = func(id string) bool { return false }
	q := DefaultPolicy("anthropic", "claude-a")
	q.Limits.Link.Credits = &c
	if _, w, err := Normalize(q.MustJSON(), env, ForLink); err != nil || !strings.Contains(strings.Join(w, ";"), "cannot count input exactly") {
		t.Fatalf("%v %v", w, err)
	}
}

func TestFastWeights(t *testing.T) {
	fable := DefaultWeights().For("anthropic", "claude-fable-5-2", 3).WithFast()
	if !fable.Fast || fable.InputPerMTok != cr(16, 0) || fable.OutputPerMTok != cr(80, 0) {
		t.Fatalf("Fable 5.2 fast weights %+v", fable)
	}
	std := DefaultWeights().For("anthropic", "claude-opus-5-5", 3)
	f := std.WithFast()
	// Opus 5.5 fast: $8 / $40 per MTok (2x), tools unchanged.
	if !f.Fast || f.InputPerMTok != cr(8, 0) || f.OutputPerMTok != cr(40, 0) ||
		f.WebSearch != std.WebSearch || f.WebFetch != std.WebFetch || f.CodeExecTurn != std.CodeExecTurn ||
		f.Version != 3 || f.Pattern != std.Pattern || std.Fast {
		t.Fatalf("fast weights %+v (std %+v)", f, std)
	}
	if f.WithFast() != f {
		t.Fatal("WithFast is not idempotent")
	}
	// Tokens cost twice as much, tool uses the same.
	if got, want := f.Cost(1_000_000, 1_000_000, 0, 0, 0), 2*std.Cost(1_000_000, 1_000_000, 0, 0, 0); got != want || got != cr(48, 0) {
		t.Fatalf("token cost %s, want %s", got, want)
	}
	if f.Cost(0, 0, 3, 1, 2) != std.Cost(0, 0, 3, 1, 2) {
		t.Fatal("tool cost changed")
	}
	// Saturates instead of overflowing.
	if h := (TurnWeights{InputPerMTok: math.MaxInt64/2 + 1}).WithFast(); h.InputPerMTok != math.MaxInt64 {
		t.Fatalf("saturation %d", h.InputPerMTok)
	}
	// The snapshot round-trips the marker; standard snapshots omit it.
	b, _ := json.Marshal(f)
	if back, err := ParseTurnWeights(b); err != nil || back != f {
		t.Fatalf("round trip %+v %v", back, err)
	}
	if b, _ := json.Marshal(std); strings.Contains(string(b), "fast") {
		t.Fatalf("standard snapshot %s", b)
	}
}

func TestPlanFast(t *testing.T) {
	p := DefaultPolicy("anthropic", "claude-opus-5-5")
	p.Limits.Session = SessionLimits{}
	w := DefaultWeights().For("anthropic", "claude-opus-5-5", 1)
	in := PlanInput{Policy: p, Bound: InputBound{TextBytes: 1000}, ModelOutputLimit: 64000, HasCounter: true, Weights: w}
	std, err := Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	in.Fast = true
	fast, err := Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	if !fast.Fast || fast.Weights != w.WithFast() || std.Fast || std.Weights != w ||
		fast.In != std.In || fast.Out != std.Out || fast.Credits != fast.Weights.Cost(fast.In, fast.Out, 0, 0, 0) ||
		fast.Credits < 2*std.Credits-1 || fast.Credits > 2*std.Credits {
		t.Fatalf("fast %+v\nstd %+v", fast, std)
	}
	// A credit budget pays for about half the output in fast mode.
	c := std.Weights.Cost(std.In, 3_000, 0, 0, 0) // < the 4096 output cap
	p.Limits.Link.Credits = &c
	in.Policy, in.Fast = p, false
	std, err = Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	in.Fast = true
	fast, err = Plan(in)
	if err != nil {
		t.Fatal(err)
	}
	if !fast.CreditsLimited || fast.Credits > c || fast.Out >= std.Out || fast.Weights.Cost(fast.In, fast.Out+1, 0, 0, 0) <= c ||
		fast.Out != fast.Weights.MaxOutput(c, fast.In, 0, 0, 0) {
		t.Fatalf("fast budget %+v (std out %d)", fast, std.Out)
	}
}
