package google

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// Google Search grounding (docs/multimodal-design.md 4.7, Phase B2).
//
// Verified live (gemini-3.5-flash-lite, AI Studio and Agent Platform express,
// 2026-10-21): the grounding metadata arrives once, on the final chunk
// (empty text, finishReason STOP); segment offsets are UTF-8 byte offsets
// into the whole answer text (all text chunks concatenated; startIndex is
// omitted when 0; partIndex is not sent).
//
// The merge also handles what the API documents but was not observed:
//   - Segment.PartIndex > 0: offsets are relative to that Part of the
//     answer. Parts are counted as the aggregated content has them: a run of
//     consecutive thought (or text) chunks is one part. PartIndex 0 (or
//     absent) keeps the observed whole-answer meaning (part 0 would be the
//     thought summary we always request, never a citable text).
//   - metadata spread over chunks: sources are deduplicated by URI; a chunk
//     with groundingChunks redefines the provider index mapping, a chunk
//     without keeps the previous one; a support index the current mapping
//     does not cover is held and resolved against the next mapping that
//     arrives (the first groundingChunks after its chunk); still unresolved
//     at the end, it is dropped.
//   - cite offsets are relative to the app text part as displayed: a hidden
//     thought between two text chunks does not split the displayed part.
//
// Everything retained is bounded (counts, URL length, entry point size) and
// charged to the turn budget; past it, further metadata is ignored.

const (
	maxGroundingSources  = 100
	maxGroundingSupports = 1000
	maxGroundingMapping  = 1000 // provider chunk indexes kept per mapping
	maxGroundingTitle    = 300
	maxGroundingURL      = 2048
	// maxGroundingText bounds the answer text kept to resolve citation
	// offsets (the visible text is capped upstream anyway).
	maxGroundingText   = 4 << 20
	maxEntryPointBytes = 64 << 10
)

type groundingSource struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

type groundingSupport struct {
	part       int // Segment.PartIndex (0 = whole answer)
	start, end int // UTF-8 byte offsets
	sources    []int
	prov       []int32 // unresolved provider chunk indexes (pending)
}

// nativePart is a part of the aggregated answer content.
type nativePart struct {
	appI  int // app part index of a text part; -1 for a thought part
	start int // byte offset in grounding.text (text parts)
}

// grounding accumulates the grounding metadata of one answer.
type grounding struct {
	sources  []groundingSource
	byURL    map[string]int
	provIdx  []int // provider chunk index -> source index (-1 = dropped)
	provLen  int   // groundingChunks count of the current mapping (indexes past provIdx are dropped)
	pending  []int // supports with held indexes (index into supports)
	supports []groundingSupport
	seen     map[string]bool // support keys
	queries  []string
	qseen    map[string]bool
	entry    string

	budget, bytes int64 // turn budget (0 = none) and bytes retained
	full          bool  // the budget is spent: further metadata is ignored

	text  []byte       // the answer text (text parts concatenated)
	parts []nativePart // native parts in order

	// Where the current response starts in text and parts: segments are
	// relative to their own response (a turn with function calls has
	// several).
	baseText, basePart int
}

// nextResponse: what follows belongs to a further response of the turn.
func (g *grounding) nextResponse() {
	g.baseText, g.basePart = len(g.text), len(g.parts)
	g.provIdx, g.provLen = nil, 0
	for _, k := range g.pending {
		g.supports[k].prov = nil // never resolved
	}
	g.pending = g.pending[:0]
}

func newGrounding(budget int64) *grounding {
	return &grounding{byURL: map[string]int{}, seen: map[string]bool{}, qseen: map[string]bool{}, budget: budget}
}

// charge accounts n retained bytes; false = over the turn budget.
func (g *grounding) charge(n int) bool {
	if g.full {
		return false
	}
	g.bytes += int64(n)
	if g.budget > 0 && g.bytes > g.budget {
		g.full = true
		return false
	}
	return true
}

// addThought records a thought chunk (a new native part after text).
func (g *grounding) addThought() {
	if n := len(g.parts); n == g.basePart || g.parts[n-1].appI != -1 {
		g.parts = append(g.parts, nativePart{appI: -1})
	}
}

// addText records answer text of app part i.
func (g *grounding) addText(i int, s string) {
	if n := len(g.parts); n == g.basePart || g.parts[n-1].appI != i {
		g.parts = append(g.parts, nativePart{appI: i, start: len(g.text)})
	}
	limit := maxGroundingText
	if g.budget > 0 && g.budget < int64(limit) {
		limit = int(g.budget)
	}
	if len(g.text)+len(s) <= limit {
		g.text = append(g.text, s...)
	}
}

// merge folds one chunk's metadata in.
func (g *grounding) merge(m *genai.GroundingMetadata) {
	if m == nil || g.full {
		return
	}
	if len(m.GroundingChunks) > 0 {
		// The mapping is bounded and charged; indexes past the bound map to
		// nothing.
		n := min(len(m.GroundingChunks), maxGroundingMapping)
		if !g.charge(8 * n) {
			return
		}
		g.provIdx, g.provLen = make([]int, n), len(m.GroundingChunks)
		for k, c := range m.GroundingChunks[:n] {
			g.provIdx[k] = g.addSource(c)
		}
		g.resolvePending()
	}
	for _, s := range m.GroundingSupports {
		if s == nil || s.Segment == nil || len(g.supports) >= maxGroundingSupports {
			continue
		}
		sup := groundingSupport{part: int(s.Segment.PartIndex), start: int(s.Segment.StartIndex), end: int(s.Segment.EndIndex)}
		if sup.part > 0 {
			sup.part += g.basePart
		} else {
			sup.start, sup.end = sup.start+g.baseText, sup.end+g.baseText
		}
		for _, ci := range s.GroundingChunkIndices {
			switch {
			case ci < 0 || ci >= maxGroundingMapping:
			case int(ci) < len(g.provIdx):
				if si := g.provIdx[ci]; si >= 0 && !containsInt(sup.sources, si) {
					sup.sources = append(sup.sources, si)
				}
			case int(ci) < g.provLen: // in the mapping but past its bound
			default:
				sup.prov = append(sup.prov, ci) // not known yet
			}
		}
		if len(sup.sources) == 0 && len(sup.prov) == 0 {
			continue
		}
		key, _ := json.Marshal([]any{sup.part, sup.start, sup.end, sup.sources, sup.prov})
		if g.seen[string(key)] {
			continue
		}
		if !g.charge(len(key) + 48) {
			return
		}
		g.seen[string(key)] = true
		if len(sup.prov) > 0 {
			g.pending = append(g.pending, len(g.supports))
		}
		g.supports = append(g.supports, sup)
	}
	for _, q := range m.WebSearchQueries {
		if q = strings.TrimSpace(q); q != "" && !g.qseen[q] && len(g.queries) < 20 {
			q = provider.Clip(q, 500)
			if !g.charge(len(q)) {
				return
			}
			g.qseen[q] = true
			g.queries = append(g.queries, q)
		}
	}
	if m.SearchEntryPoint != nil {
		if e := m.SearchEntryPoint.RenderedContent; strings.TrimSpace(e) != "" && len(e) <= maxEntryPointBytes && g.charge(len(e)-len(g.entry)) {
			g.entry = e
		}
	}
}

// resolvePending resolves held support indexes against the mapping that
// just arrived (the first after their chunk).
func (g *grounding) resolvePending() {
	for _, k := range g.pending {
		s := &g.supports[k]
		for _, ci := range s.prov {
			if int(ci) < len(g.provIdx) && g.provIdx[ci] >= 0 && !containsInt(s.sources, g.provIdx[ci]) {
				s.sources = append(s.sources, g.provIdx[ci])
			}
		}
		s.prov = nil
	}
	g.pending = g.pending[:0]
}

// addSource returns the source index of a grounding chunk (-1 = dropped).
func (g *grounding) addSource(c *genai.GroundingChunk) int {
	if c == nil || c.Web == nil {
		return -1
	}
	u := c.Web.URI
	if len(u) > maxGroundingURL || (!strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://")) {
		return -1
	}
	if si, ok := g.byURL[u]; ok {
		return si
	}
	if len(g.sources) >= maxGroundingSources {
		return -1
	}
	title := c.Web.Title
	if title == "" {
		title = c.Web.Domain
	}
	title = provider.Clip(title, maxGroundingTitle)
	if !g.charge(len(u) + len(title) + 32) {
		return -1
	}
	g.sources = append(g.sources, groundingSource{URL: u, Title: title})
	g.byURL[u] = len(g.sources) - 1
	return len(g.sources) - 1
}

func (g *grounding) empty() bool { return len(g.sources) == 0 && len(g.queries) == 0 && g.entry == "" }

// sourcesPart is the display part (with the server-only entry point).
func (g *grounding) sourcesPart() *provider.Part {
	m := map[string]any{"web": g.sources}
	if g.sources == nil {
		m["web"] = []groundingSource{}
	}
	if len(g.queries) > 0 {
		m["search_queries"] = g.queries
	}
	if g.entry != "" {
		m["suggestion_ref"] = 0
		m[provider.SearchEntryPointKey] = g.entry
	}
	extra, _ := json.Marshal(m)
	return &provider.Part{Type: "sources", Extra: extra}
}

type cite struct {
	End int   `json:"end"`
	Web []int `json:"web"`
}

// located is a support placed in the answer text.
type located struct {
	end, partStart int // absolute byte offsets
	appI           int
	sources        []int
}

// cites maps the supports to the app text parts: each cite's end is the
// UTF-16 offset of the segment end within its part. Segments outside their
// part or the text, with a start or end inside a UTF-8 sequence, in a
// thought part, or without known sources are dropped. One pass over the
// text computes every offset; ctx cancellation stops the work.
func (g *grounding) cites(ctx context.Context) map[int][]cite {
	var locs []located
	for k, s := range g.supports {
		if k%256 == 0 && ctx.Err() != nil {
			return nil
		}
		srcs := s.sources // held indexes never resolved are dropped
		if len(srcs) == 0 || s.start < 0 || s.start >= s.end {
			continue
		}
		var np nativePart
		var absStart, absEnd, partEnd int
		if s.part > 0 {
			if s.part >= len(g.parts) || g.parts[s.part].appI < 0 {
				continue
			}
			np = g.parts[s.part]
			partEnd = g.partEnd(s.part)
			absStart, absEnd = np.start+s.start, np.start+s.end
			if absEnd > partEnd {
				continue
			}
		} else {
			absStart, absEnd = s.start, s.end
			if absEnd > len(g.text) {
				continue
			}
			// The text part holding the last byte of the segment.
			k := len(g.parts) - 1
			for k >= 0 && (g.parts[k].appI < 0 || g.parts[k].start >= absEnd) {
				k--
			}
			if k < 0 {
				continue
			}
			np = g.parts[k]
		}
		if !runeBoundary(g.text, absStart) || !runeBoundary(g.text, absEnd) {
			continue
		}
		// Offsets count from where the app part starts in the displayed
		// text (its first native part), not from this native part.
		locs = append(locs, located{end: absEnd, partStart: g.displayStart(np.appI), appI: np.appI, sources: srcs})
	}
	if len(locs) == 0 {
		return map[int][]cite{}
	}
	// UTF-16 positions of every needed byte offset, in one sweep.
	need := make([]int, 0, 2*len(locs))
	for _, l := range locs {
		need = append(need, l.partStart, l.end)
	}
	sort.Ints(need)
	u16 := make(map[int]int, len(need))
	pos, units := 0, 0
	for i, n := range need {
		if i%256 == 0 && ctx.Err() != nil {
			return nil
		}
		for pos < n {
			r, size := utf8.DecodeRune(g.text[pos:])
			units += utf16.RuneLen(r)
			pos += size
		}
		u16[n] = units
	}
	sort.SliceStable(locs, func(a, b int) bool { return locs[a].end < locs[b].end })
	out := map[int][]cite{}
	for _, l := range locs {
		out[l.appI] = append(out[l.appI], cite{End: u16[l.end] - u16[l.partStart], Web: l.sources})
	}
	return out
}

// displayStart is the byte offset where app text part appI starts (its
// first native part; hidden thoughts do not split a displayed part).
func (g *grounding) displayStart(appI int) int {
	for _, np := range g.parts {
		if np.appI == appI {
			return np.start
		}
	}
	return 0
}

// partEnd is the end byte of native text part k.
func (g *grounding) partEnd(k int) int {
	for j := k + 1; j < len(g.parts); j++ {
		if g.parts[j].appI >= 0 {
			return g.parts[j].start
		}
	}
	return len(g.text)
}

func runeBoundary(b []byte, i int) bool { return i <= 0 || i >= len(b) || utf8.RuneStart(b[i]) }

func containsInt(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
