package share

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"unicode/utf8"
)

// Credits (docs/share-links-design.md 2.6): a relative, owner-editable cost
// unit (1 credit ≈ US$1 in the default seed) computed from token and tool
// usage with per-model-family weights. They are an additional cap next to
// the token caps, reserved and settled in the same transactions.

// Credits is an amount in micro-credits (1 credit = 1,000,000). JSON carries
// it as a plain decimal number of credits (at most 6 fractional digits), so
// no float arithmetic happens on the server.
type Credits int64

// CreditUnit is one credit.
const CreditUnit Credits = 1_000_000

var errCreditsFormat = errors.New("must be a decimal number with at most 6 decimal places")

// ParseCredits parses a decimal number of credits (JSON number syntax,
// exponents allowed) exactly into micro-credits.
func ParseCredits(s string) (Credits, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "/\"") {
		return 0, errCreditsFormat
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, errCreditsFormat
	}
	r.Mul(r, new(big.Rat).SetInt64(int64(CreditUnit)))
	if !r.IsInt() {
		return 0, errCreditsFormat
	}
	n := r.Num()
	if !n.IsInt64() {
		return 0, errors.New("out of range")
	}
	return Credits(n.Int64()), nil
}

// String formats c as a decimal number of credits ("0.05", "12", "-1.5").
func (c Credits) String() string {
	neg := c < 0
	u := uint64(c)
	if neg {
		u = uint64(-c)
	}
	whole, frac := u/uint64(CreditUnit), u%uint64(CreditUnit)
	s := fmt.Sprintf("%d", whole)
	if frac != 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%06d", frac), "0")
	}
	if neg {
		s = "-" + s
	}
	return s
}

// MarshalJSON writes a decimal number of credits.
func (c Credits) MarshalJSON() ([]byte, error) { return []byte(c.String()), nil }

// UnmarshalJSON reads a JSON number of credits (strings are refused).
func (c *Credits) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] == '"' {
		return errCreditsFormat
	}
	v, err := ParseCredits(string(b))
	if err != nil {
		return err
	}
	*c = v
	return nil
}

// ModelWeight is one entry of the weight table: a glob on
// "provider:model" ('*' any run, '?' one character, case-insensitive) and
// its credits per 1M input and output tokens.
type ModelWeight struct {
	Pattern       string  `json:"pattern"`
	Label         string  `json:"label"`
	InputPerMTok  Credits `json:"input_per_mtok"`
	OutputPerMTok Credits `json:"output_per_mtok"`
	// Approximate marks a coarse seed value the owner should adjust (UI).
	Approximate bool `json:"approximate"`
}

// ToolWeights are the credits per server tool use.
type ToolWeights struct {
	WebSearch    Credits `json:"web_search"`
	WebFetch     Credits `json:"web_fetch"`
	CodeExecTurn Credits `json:"code_exec_turn"`
}

// WeightTable is the owner's credit weight table (share settings). The
// first matching model entry wins.
type WeightTable struct {
	Models []ModelWeight `json:"models"`
	Tools  ToolWeights   `json:"tools"`
}

func cr(whole, micro int64) Credits { return Credits(whole)*CreditUnit + Credits(micro) }

// DefaultWeights is the built-in seed (1 credit ≈ US$1 per published
// per-MTok list prices at the time of writing; Gemini values are coarse,
// conservative family guesses marked approximate; OpenAI long-context
// Standard rates are conservative even for short contexts; local
// openai-compat models are free). Used while the owner has not saved a table.
func DefaultWeights() WeightTable {
	return WeightTable{
		Models: []ModelWeight{
			{Pattern: "anthropic:claude-fable-5-2", Label: "Claude Fable 5.2", InputPerMTok: cr(8, 0), OutputPerMTok: cr(40, 0)},
			{Pattern: "anthropic:claude-fable-5-2-*", Label: "Claude Fable 5.2", InputPerMTok: cr(8, 0), OutputPerMTok: cr(40, 0)},
			{Pattern: "anthropic:claude-fable*", Label: "Claude Fable", InputPerMTok: cr(10, 0), OutputPerMTok: cr(50, 0)},
			{Pattern: "anthropic:claude-opus-5-6*", Label: "Claude Opus 5.6", InputPerMTok: cr(4, 0), OutputPerMTok: cr(20, 0)},
			{Pattern: "anthropic:claude-opus-5-5*", Label: "Claude Opus 5.5", InputPerMTok: cr(4, 0), OutputPerMTok: cr(20, 0)},
			{Pattern: "anthropic:claude-opus-5*", Label: "Claude Opus 5.x", InputPerMTok: cr(5, 0), OutputPerMTok: cr(25, 0)},
			{Pattern: "anthropic:claude-opus-4*", Label: "Claude Opus 4.x", InputPerMTok: cr(5, 0), OutputPerMTok: cr(25, 0)},
			{Pattern: "anthropic:claude-sonnet-5*", Label: "Claude Sonnet 5.x", InputPerMTok: cr(2, 0), OutputPerMTok: cr(10, 0)},
			{Pattern: "anthropic:claude-sonnet-4*", Label: "Claude Sonnet 4.x", InputPerMTok: cr(3, 0), OutputPerMTok: cr(15, 0)},
			{Pattern: "anthropic:claude-haiku-5*", Label: "Claude Haiku 5.x", InputPerMTok: cr(0, 100_000), OutputPerMTok: cr(0, 500_000)},
			{Pattern: "anthropic:claude-haiku-4*", Label: "Claude Haiku 4.x", InputPerMTok: cr(1, 0), OutputPerMTok: cr(5, 0)},
			{Pattern: "google-*:gemini-*flash-lite*", Label: "Gemini Flash-Lite", InputPerMTok: cr(0, 500_000), OutputPerMTok: cr(2, 0), Approximate: true},
			{Pattern: "google-*:gemini-*flash*", Label: "Gemini Flash", InputPerMTok: cr(1, 0), OutputPerMTok: cr(5, 0), Approximate: true},
			{Pattern: "google-*:gemini-*pro*", Label: "Gemini Pro", InputPerMTok: cr(4, 0), OutputPerMTok: cr(20, 0), Approximate: true},
			// https://developers.openai.com/api/docs/pricing and each model page.
			{Pattern: "openai:gpt-6.3-astra", Label: "GPT-6.3 Astra", InputPerMTok: cr(16, 0), OutputPerMTok: cr(60, 0), Approximate: true},
			{Pattern: "openai:gpt-6.2-astra", Label: "GPT-6.2 Astra", InputPerMTok: cr(16, 0), OutputPerMTok: cr(60, 0), Approximate: true},
			{Pattern: "openai:gpt-6-astra", Label: "GPT-6 Astra", InputPerMTok: cr(20, 0), OutputPerMTok: cr(75, 0), Approximate: true},
			{Pattern: "openai:gpt-6.2-sol", Label: "GPT-6.2 Sol", InputPerMTok: cr(4, 0), OutputPerMTok: cr(15, 0), Approximate: true},
			{Pattern: "openai:gpt-6.1-terra", Label: "GPT-6.1 Terra", InputPerMTok: cr(2, 0), OutputPerMTok: cr(7, 500_000), Approximate: true},
			{Pattern: "openai:gpt-6-luna", Label: "GPT-6 Luna", InputPerMTok: cr(0, 200_000), OutputPerMTok: cr(0, 750_000), Approximate: true},
			{Pattern: "openai:gpt-5.2", Label: "GPT-5.2", InputPerMTok: cr(1, 750_000), OutputPerMTok: cr(14, 0)},
			{Pattern: "openai-compat-*:*", Label: "로컬 모델 (openai-compat)", InputPerMTok: 0, OutputPerMTok: 0},
		},
		Tools: ToolWeights{WebSearch: cr(0, 10_000), WebFetch: 0, CodeExecTurn: cr(0, 50_000)},
	}
}

// Glob reports whether s matches pattern ('*' any run, '?' one rune),
// case-insensitively.
func Glob(pattern, s string) bool {
	p, t := []rune(strings.ToLower(pattern)), []rune(strings.ToLower(s))
	pi, ti, star, mark := 0, 0, -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]):
			pi++
			ti++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// Match returns the index of the first entry matching provider:model (-1:
// none).
func (t WeightTable) Match(providerID, model string) int {
	key := providerID + ":" + model
	for i, m := range t.Models {
		if Glob(m.Pattern, key) {
			return i
		}
	}
	return -1
}

// Fallback is the weight of a model no entry matches: the largest input
// and the largest output weight of the table (conservative).
func (t WeightTable) Fallback() (in, out Credits) {
	for _, m := range t.Models {
		in, out = max(in, m.InputPerMTok), max(out, m.OutputPerMTok)
	}
	return in, out
}

// TurnWeights are the weights a guest turn is charged with: a snapshot
// stored on its ledger row, so later table edits do not change history.
type TurnWeights struct {
	Version int    `json:"version"`
	Pattern string `json:"pattern"` // "" when no entry matched
	Label   string `json:"label"`
	// Unknown: no entry matched; the table's largest weights apply.
	Unknown       bool    `json:"unknown"`
	InputPerMTok  Credits `json:"input_per_mtok"`
	OutputPerMTok Credits `json:"output_per_mtok"`
	WebSearch     Credits `json:"web_search"`
	WebFetch      Credits `json:"web_fetch"`
	CodeExecTurn  Credits `json:"code_exec_turn"`
	// Fast: the turn runs in fast mode; the token weights above are
	// already multiplied by FastTokenMultiplier (WithFast).
	Fast bool `json:"fast,omitempty"`
}

// FastTokenMultiplier scales the token weights of a fast mode turn
// (speed "fast"): Anthropic prices fast mode at 2x the standard token rates
// on Claude Opus 5.5 (US$8 / US$40) and Fable 5.2 (US$16 / US$80 per
// MTok input / output); server tool use is priced unchanged.
const FastTokenMultiplier = 2

// WithFast returns the weights of a fast mode turn: the token weights times
// FastTokenMultiplier (saturating), tool weights unchanged. Idempotent.
func (w TurnWeights) WithFast() TurnWeights {
	if w.Fast {
		return w
	}
	scale := func(c Credits) Credits {
		if c > math.MaxInt64/FastTokenMultiplier {
			return math.MaxInt64
		}
		return c * FastTokenMultiplier
	}
	w.Fast = true
	w.InputPerMTok, w.OutputPerMTok = scale(w.InputPerMTok), scale(w.OutputPerMTok)
	return w
}

// For returns the turn weights of a model (version is the table's version).
func (t WeightTable) For(providerID, model string, version int) TurnWeights {
	w := TurnWeights{Version: version, WebSearch: t.Tools.WebSearch, WebFetch: t.Tools.WebFetch, CodeExecTurn: t.Tools.CodeExecTurn}
	if i := t.Match(providerID, model); i >= 0 {
		m := t.Models[i]
		w.Pattern, w.Label, w.InputPerMTok, w.OutputPerMTok = m.Pattern, m.Label, m.InputPerMTok, m.OutputPerMTok
		return w
	}
	w.Unknown = true
	w.InputPerMTok, w.OutputPerMTok = t.Fallback()
	return w
}

// Unmatched lists the refs no entry matches.
func (t WeightTable) Unmatched(refs []ModelRef) []ModelRef {
	out := []ModelRef{}
	for _, r := range refs {
		if t.Match(r.Provider, r.Model) < 0 {
			out = append(out, r)
		}
	}
	return out
}

var (
	bigUnit = big.NewInt(int64(CreditUnit))
	bigMax  = big.NewInt(math.MaxInt64)
)

func satInt64(x *big.Int) int64 {
	if x.Sign() < 0 {
		return 0
	}
	if x.Cmp(bigMax) > 0 {
		return math.MaxInt64
	}
	return x.Int64()
}

// tokenPart is in*w_in + out*w_out in micro-credits per million tokens.
func (w TurnWeights) tokenPart(in, out int64) *big.Int {
	a := new(big.Int).Mul(big.NewInt(max(in, 0)), big.NewInt(int64(w.InputPerMTok)))
	return a.Add(a, new(big.Int).Mul(big.NewInt(max(out, 0)), big.NewInt(int64(w.OutputPerMTok))))
}

func (w TurnWeights) toolPart(searches, fetches, code int64) *big.Int {
	a := new(big.Int).Mul(big.NewInt(max(searches, 0)), big.NewInt(int64(w.WebSearch)))
	a.Add(a, new(big.Int).Mul(big.NewInt(max(fetches, 0)), big.NewInt(int64(w.WebFetch))))
	return a.Add(a, new(big.Int).Mul(big.NewInt(max(code, 0)), big.NewInt(int64(w.CodeExecTurn))))
}

// Cost is the credits of a usage: ceil((in·w_in + out·w_out) / 1M) + tool
// uses × tool weights (micro-credits; saturates at MaxInt64). It is
// monotone in every argument, so a charge within the reservation never
// costs more than the reservation.
func (w TurnWeights) Cost(in, out, searches, fetches, code int64) Credits {
	q, m := new(big.Int).DivMod(w.tokenPart(in, out), bigUnit, new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return Credits(satInt64(q.Add(q, w.toolPart(searches, fetches, code))))
}

// MaxOutput is the most output tokens with Cost(in, out, tools) <= budget
// (MaxInt64 when output is free and the rest fits; -1 when even no output
// fits).
func (w TurnWeights) MaxOutput(budget Credits, in, searches, fetches, code int64) int64 {
	if w.Cost(in, 0, searches, fetches, code) > budget {
		return -1
	}
	if w.OutputPerMTok <= 0 {
		return math.MaxInt64
	}
	// ceil(X/1M) <= B - tools  <=>  X <= (B - tools)·1M.
	avail := new(big.Int).Sub(big.NewInt(int64(budget)), w.toolPart(searches, fetches, code))
	avail.Mul(avail, bigUnit)
	avail.Sub(avail, w.tokenPart(in, 0))
	if avail.Sign() < 0 {
		return -1
	}
	return satInt64(avail.Quo(avail, big.NewInt(int64(w.OutputPerMTok))))
}

// Weight table limits.
const (
	MaxWeightEntries = 100
	MaxPatternLen    = 200
	MaxWeightLabel   = 80
)

var (
	maxTokenWeight = 10_000 * CreditUnit // credits per 1M tokens
	maxToolWeight  = 1_000 * CreditUnit  // credits per use
)

type rawWeight struct {
	Pattern       *string         `json:"pattern"`
	Label         *string         `json:"label"`
	InputPerMTok  json.RawMessage `json:"input_per_mtok"`
	OutputPerMTok json.RawMessage `json:"output_per_mtok"`
	Approximate   *bool           `json:"approximate"`
}

type rawTools struct {
	WebSearch    json.RawMessage `json:"web_search"`
	WebFetch     json.RawMessage `json:"web_fetch"`
	CodeExecTurn json.RawMessage `json:"code_exec_turn"`
}

type rawTable struct {
	Models *[]rawWeight `json:"models"`
	Tools  *rawTools    `json:"tools"`
}

func validPatternRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-*?:/@+", r)
}

// creditValue parses a required credits number in [0, hi].
func (c *checker) creditValue(raw json.RawMessage, path string, hi Credits) Credits {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		c.fail(path, "required")
		return 0
	}
	if t[0] == '"' {
		c.fail(path, "%s", errCreditsFormat)
		return 0
	}
	v, err := ParseCredits(string(t))
	switch {
	case err != nil:
		c.fail(path, "%s", err)
	case v < 0 || v > hi:
		c.fail(path, "must be between 0 and %s", hi)
	}
	return v
}

// NormalizeWeights validates an owner weight table (*ValidationError).
func NormalizeWeights(raw json.RawMessage) (WeightTable, error) {
	var rt rawTable
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rt); err != nil {
		return WeightTable{}, &ValidationError{Errors: []FieldError{{Path: "", Message: "invalid JSON: " + err.Error()}}}
	}
	c := &checker{}
	var t WeightTable
	if rt.Models == nil {
		c.fail("models", "required")
	} else {
		if n := len(*rt.Models); n == 0 || n > MaxWeightEntries {
			c.fail("models", "must list 1 to %d entries", MaxWeightEntries)
		}
		seen := map[string]int{}
		for i, r := range *rt.Models {
			p := fmt.Sprintf("models[%d]", i)
			m := ModelWeight{}
			if r.Pattern == nil {
				c.fail(p+".pattern", "required")
			} else {
				m.Pattern = strings.TrimSpace(*r.Pattern)
				prov, model, ok := strings.Cut(m.Pattern, ":")
				switch {
				case m.Pattern == "":
					c.fail(p+".pattern", "required")
				case utf8.RuneCountInString(m.Pattern) > MaxPatternLen:
					c.fail(p+".pattern", "at most %d characters", MaxPatternLen)
				case !ok || prov == "" || model == "" || strings.Contains(model, ":"):
					c.fail(p+".pattern", "must look like provider:model (globs * and ? allowed)")
				case strings.IndexFunc(m.Pattern, func(r rune) bool { return !validPatternRune(r) }) >= 0:
					c.fail(p+".pattern", "may only contain letters, digits and . _ - * ? : / @ +")
				default:
					k := strings.ToLower(m.Pattern)
					if j, dup := seen[k]; dup {
						c.fail(p+".pattern", "duplicate of models[%d]", j)
					}
					seen[k] = i
				}
			}
			if r.Label != nil {
				m.Label = strings.TrimSpace(*r.Label)
				if utf8.RuneCountInString(m.Label) > MaxWeightLabel {
					c.fail(p+".label", "at most %d characters", MaxWeightLabel)
				}
			}
			m.InputPerMTok = c.creditValue(r.InputPerMTok, p+".input_per_mtok", maxTokenWeight)
			m.OutputPerMTok = c.creditValue(r.OutputPerMTok, p+".output_per_mtok", maxTokenWeight)
			if r.Approximate != nil {
				m.Approximate = *r.Approximate
			}
			t.Models = append(t.Models, m)
		}
	}
	if rt.Tools == nil {
		c.fail("tools", "required")
	} else {
		t.Tools = ToolWeights{
			WebSearch:    c.creditValue(rt.Tools.WebSearch, "tools.web_search", maxToolWeight),
			WebFetch:     c.creditValue(rt.Tools.WebFetch, "tools.web_fetch", maxToolWeight),
			CodeExecTurn: c.creditValue(rt.Tools.CodeExecTurn, "tools.code_exec_turn", maxToolWeight),
		}
	}
	if len(c.errs) > 0 {
		return WeightTable{}, &ValidationError{Errors: c.errs}
	}
	return t, nil
}

// ParseStoredWeights reads the stored table (nil/empty = the defaults).
func ParseStoredWeights(raw []byte) (WeightTable, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return DefaultWeights(), nil
	}
	var t WeightTable
	if err := json.Unmarshal(raw, &t); err != nil {
		return WeightTable{}, err
	}
	return t, nil
}

// MustJSON marshals a table.
func (t WeightTable) MustJSON() json.RawMessage {
	if t.Models == nil {
		t.Models = []ModelWeight{}
	}
	b, err := json.Marshal(t)
	if err != nil {
		panic(err)
	}
	return b
}

// ParseTurnWeights reads a ledger row's snapshot (nil = zero weights: rows
// from before credits existed cost nothing).
func ParseTurnWeights(raw []byte) (TurnWeights, error) {
	var w TurnWeights
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return w, nil
	}
	err := json.Unmarshal(raw, &w)
	return w, err
}

// creditLim converts an optional credits limit.
func creditLim(c *Credits) *int64 {
	if c == nil {
		return nil
	}
	v := int64(*c)
	return &v
}

// CreditWarnings are the policy warnings about credits (design 2.6):
// unknown-model weights matter only with a credit limit.
func CreditWarnings(p Policy, t WeightTable, usable func(ModelRef) bool) []string {
	l := p.Limits
	if l.Link.Credits == nil && l.Session.Credits == nil && l.Turn.MaxCredits == nil {
		return nil
	}
	var out []string
	in, o := t.Fallback()
	allFree, n := true, 0
	for _, r := range p.Models.Allowed {
		if usable != nil && !usable(r) {
			continue
		}
		n++
		w := t.For(r.Provider, r.Model, 0)
		if w.Unknown {
			out = append(out, fmt.Sprintf("model %s/%s matches no credit weight; the highest weight is used (%s / %s credits per 1M input/output tokens)",
				r.Provider, r.Model, in, o))
		}
		if w.InputPerMTok > 0 || w.OutputPerMTok > 0 {
			allFree = false
		}
	}
	if n > 0 && allFree {
		out = append(out, "every allowed model has credit weight 0: the credit limits only count tool uses")
	}
	return out
}
