package google

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// The live shape (gemini-3.5-flash-lite, 2026-10-21): text chunks, then a
// final empty chunk carrying all grounding metadata; segment offsets are
// UTF-8 byte offsets into the whole answer.
const (
	koText1 = "오늘 서울"
	koText2 = "은 흐립니다"
	koText3 = ".\n우승팀은 LG입니다."
	// "오늘 서울은 흐립니다" = 29 bytes, 11 UTF-16 units; ".\n" -> the next
	// segment starts at byte 31; "우승팀은 LG입니다." is 25 bytes (ends at 56).
	groundedFinal = `{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"finishReason":"STOP","groundingMetadata":{` +
		`"searchEntryPoint":{"renderedContent":"<style>.chip{}</style><div class=\"container\"><a class=\"chip\" href=\"https://www.google.com/search?q=x\">x</a></div>"},` +
		`"groundingChunks":[{"web":{"uri":"https://vertexaisearch.cloud.google.com/grounding-api-redirect/A","title":"kma.go.kr"}},{"web":{"uri":"https://vertexaisearch.cloud.google.com/grounding-api-redirect/B","domain":"weather.com"}},{"web":{"uri":"ftp://bad","title":"bad"}}],` +
		`"groundingSupports":[{"segment":{"endIndex":29,"text":"오늘 서울은 흐립니다"},"groundingChunkIndices":[0,1]},{"segment":{"startIndex":31,"endIndex":56,"text":"우승팀은 LG입니다."},"groundingChunkIndices":[1,2,9]},{"segment":{"startIndex":5,"endIndex":999},"groundingChunkIndices":[0]},{"segment":{"startIndex":0,"endIndex":2},"groundingChunkIndices":[0]}],` +
		`"webSearchQueries":["서울 날씨","KBO 우승"]}}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4}}`
)

func groundedStream(w http.ResponseWriter) {
	sseHeaders(w)
	for _, s := range []string{koText1, koText2, koText3} {
		chunk(w, textChunk(s, false))
	}
	chunk(w, groundedFinal)
}

func TestGroundingStream(t *testing.T) {
	var body map[string]any
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		groundedStream(w)
	}))
	rq := req()
	rq.Tools.WebSearch = true
	r := providertest.Collect(mustStream(t, p, rq))
	if r.Err != nil || r.Text != koText1+koText2+koText3 {
		t.Fatalf("%+v", r)
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["googleSearch"] == nil {
		t.Fatalf("tools %v", body["tools"])
	}
	var src, txt map[string]any
	for _, e := range r.Events {
		if e.Type == provider.EventPartEnd {
			m := map[string]any{}
			_ = json.Unmarshal(e.Part.Extra, &m)
			switch e.Part.Type {
			case "sources":
				src = m
				if e.Index != 1 {
					t.Fatalf("sources index %d", e.Index)
				}
			case "text":
				txt = m
				if e.Index != 0 || e.Part.Text != "" {
					t.Fatalf("text part end %+v", e)
				}
			}
		}
	}
	web := src["web"].([]any)
	if len(web) != 2 || web[1].(map[string]any)["title"] != "weather.com" || src["suggestion_ref"] != float64(0) ||
		!strings.Contains(src[provider.SearchEntryPointKey].(string), `class="chip"`) || len(src["search_queries"].([]any)) != 2 {
		t.Fatalf("sources %v", src)
	}
	// Valid supports become cites (UTF-16 ends: 11 and 11+2+11); the one past
	// the text and the one ending inside a UTF-8 sequence are dropped; the
	// unknown chunk indexes (ftp, 9) are dropped from the second.
	b, _ := json.Marshal(txt["cites"])
	if string(b) != `[{"end":11,"web":[0,1]},{"end":24,"web":[1]}]` {
		t.Fatalf("cites %s", b)
	}
}

func mustStream(t *testing.T, p *Provider, rq provider.Request) <-chan provider.Event {
	t.Helper()
	ch, err := p.Stream(context.Background(), rq)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func TestGroundingOffWithoutTool(t *testing.T) {
	var body map[string]any
	p := newAIStudio(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		groundedStream(w)
	}))
	r := providertest.Collect(mustStream(t, p, req()))
	if body["tools"] != nil {
		t.Fatal("tools without web search")
	}
	for _, e := range r.Events {
		if e.Type == provider.EventPartEnd {
			t.Fatalf("parts without the tool: %+v", e)
		}
	}
}

func TestGroundingMergeAcrossChunks(t *testing.T) {
	g := newGrounding(0)
	g.addText(0, "ab")
	g.addText(2, "가나") // a second text part (after a thought part at 1)
	g.merge(&genai.GroundingMetadata{
		GroundingChunks:   []*genai.GroundingChunk{{Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}},
		GroundingSupports: []*genai.GroundingSupport{{Segment: &genai.Segment{EndIndex: 2}, GroundingChunkIndices: []int32{0}}},
		WebSearchQueries:  []string{"q1"},
	})
	// The next chunk repeats source A at another index, adds B, repeats a
	// support (deduplicated) and a query.
	g.merge(&genai.GroundingMetadata{
		GroundingChunks: []*genai.GroundingChunk{{Web: &genai.GroundingChunkWeb{URI: "https://b", Title: "B"}}, {Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}},
		GroundingSupports: []*genai.GroundingSupport{
			{Segment: &genai.Segment{EndIndex: 2}, GroundingChunkIndices: []int32{1}},
			{Segment: &genai.Segment{StartIndex: 2, EndIndex: 8}, GroundingChunkIndices: []int32{0, 1}},
		},
		WebSearchQueries: []string{"q1", "q2"},
		SearchEntryPoint: &genai.SearchEntryPoint{RenderedContent: "<div>x</div>"},
	})
	if len(g.sources) != 2 || g.sources[1].URL != "https://b" || len(g.supports) != 2 || strings.Join(g.queries, ",") != "q1,q2" || g.entry == "" {
		t.Fatalf("%+v", g)
	}
	c := g.cites(context.Background())
	b, _ := json.Marshal(c)
	// Part 0 "ab": end 2; part 2 "가나" (bytes 2..8): end 2 UTF-16 units.
	if string(b) != `{"0":[{"end":2,"web":[0]}],"2":[{"end":2,"web":[1,0]}]}` {
		t.Fatalf("cites %s", b)
	}
}

func TestGroundingCapsExpress(t *testing.T) {
	p := newAgentPlatformExpress(t, http.NotFoundHandler())
	if !p.Caps("gemini-3.5-flash-lite").WebSearch {
		t.Fatal("express google_search verified live; caps should allow it")
	}
}

// Review regression: UTF-16 conversion, boundaries, bad sources (Claude review).
func TestGroundingUTF16AndBoundaries(t *testing.T) {
	g := newGrounding(0)
	g.addText(0, "a")
	g.addText(0, "😀") // part 0: 5 bytes, 3 UTF-16 units
	g.addThought()
	g.addText(2, "é한b") // part 2: bytes 5..11
	g.merge(&genai.GroundingMetadata{
		GroundingChunks: []*genai.GroundingChunk{{Web: &genai.GroundingChunkWeb{URI: "https://x", Title: "X"}}, {Web: &genai.GroundingChunkWeb{URI: "javascript:alert(1)"}}},
		GroundingSupports: []*genai.GroundingSupport{
			{Segment: &genai.Segment{EndIndex: 5}, GroundingChunkIndices: []int32{0}},                    // end of part 0 -> 3
			{Segment: &genai.Segment{EndIndex: 3}, GroundingChunkIndices: []int32{0}},                    // inside the emoji -> drop
			{Segment: &genai.Segment{StartIndex: 5, EndIndex: 7}, GroundingChunkIndices: []int32{0}},     // after é -> part 2, 1
			{Segment: &genai.Segment{StartIndex: 5, EndIndex: 11}, GroundingChunkIndices: []int32{0, 1}}, // part 2 end -> 3
			{Segment: &genai.Segment{StartIndex: 6, EndIndex: 11}, GroundingChunkIndices: []int32{0}},    // start inside é -> drop
			{Segment: &genai.Segment{EndIndex: 12}, GroundingChunkIndices: []int32{0}},                   // beyond -> drop
			{Segment: &genai.Segment{EndIndex: 4}, GroundingChunkIndices: []int32{1}},                    // only a bad source -> drop
			{Segment: &genai.Segment{EndIndex: 6}, GroundingChunkIndices: []int32{-1, 99}},               // bad indexes -> drop
		},
	})
	b, _ := json.Marshal(g.cites(context.Background()))
	if string(b) != `{"0":[{"end":3,"web":[0]}],"2":[{"end":1,"web":[0]},{"end":3,"web":[0]}]}` {
		t.Fatalf("cites %s", b)
	}
}

// Codex P2: offsets relative to Segment.PartIndex (parts as aggregated:
// thought, text, thought, text).
func TestGroundingPartIndex(t *testing.T) {
	g := newGrounding(0)
	g.addThought()
	g.addText(1, "ab")
	g.addThought()
	g.addText(3, "가나") // native part 3, bytes 2..8
	g.merge(&genai.GroundingMetadata{
		GroundingChunks: []*genai.GroundingChunk{{Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}},
		GroundingSupports: []*genai.GroundingSupport{
			{Segment: &genai.Segment{PartIndex: 3, EndIndex: 6}, GroundingChunkIndices: []int32{0}},                // "가나" -> 2
			{Segment: &genai.Segment{PartIndex: 1, EndIndex: 2}, GroundingChunkIndices: []int32{0}},                // "ab" -> 2
			{Segment: &genai.Segment{PartIndex: 2, EndIndex: 1}, GroundingChunkIndices: []int32{0}},                // a thought part -> drop
			{Segment: &genai.Segment{PartIndex: 3, StartIndex: 3, EndIndex: 9}, GroundingChunkIndices: []int32{0}}, // past the part -> drop
			{Segment: &genai.Segment{PartIndex: 9, EndIndex: 1}, GroundingChunkIndices: []int32{0}},                // no such part -> drop
		},
	})
	b, _ := json.Marshal(g.cites(context.Background()))
	if string(b) != `{"1":[{"end":2,"web":[0]}],"3":[{"end":2,"web":[0]}]}` {
		t.Fatalf("cites %s", b)
	}
}

// Codex P2: supports arriving in another chunk than their sources.
func TestGroundingSplitChunks(t *testing.T) {
	g := newGrounding(0)
	g.addText(0, "abcd")
	g.merge(&genai.GroundingMetadata{GroundingChunks: []*genai.GroundingChunk{{Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}}})
	// Supports only: index 0 uses the mapping of the previous chunk; index 1
	// is not known yet and resolves against the final mapping.
	g.merge(&genai.GroundingMetadata{GroundingSupports: []*genai.GroundingSupport{
		{Segment: &genai.Segment{EndIndex: 2}, GroundingChunkIndices: []int32{0}},
		{Segment: &genai.Segment{EndIndex: 4}, GroundingChunkIndices: []int32{1}},
	}})
	g.merge(&genai.GroundingMetadata{GroundingChunks: []*genai.GroundingChunk{
		{Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}, {Web: &genai.GroundingChunkWeb{URI: "https://b", Title: "B"}}}})
	b, _ := json.Marshal(g.cites(context.Background()))
	if string(b) != `{"0":[{"end":2,"web":[0]},{"end":4,"web":[1]}]}` {
		t.Fatalf("cites %s", b)
	}
}

// Codex P1: retained metadata is bounded and charged to the turn budget;
// long URLs are dropped; a cancelled context stops the conversion.
func TestGroundingBounds(t *testing.T) {
	g := newGrounding(6000) // the 501-entry index mapping alone charges ~4 KB
	g.addText(0, strings.Repeat("x", 100))
	var chunks []*genai.GroundingChunk
	var sups []*genai.GroundingSupport
	for i := 0; i < 500; i++ {
		chunks = append(chunks, &genai.GroundingChunk{Web: &genai.GroundingChunkWeb{URI: "https://s/" + strings.Repeat("p", i%7) + string(rune('a'+i%26)) + strings.Repeat("q", i), Title: "T"}})
		sups = append(sups, &genai.GroundingSupport{Segment: &genai.Segment{StartIndex: int32(i % 50), EndIndex: int32(i%50 + 1)}, GroundingChunkIndices: []int32{0}})
	}
	chunks = append([]*genai.GroundingChunk{{Web: &genai.GroundingChunkWeb{URI: "https://long/" + strings.Repeat("u", maxGroundingURL)}}}, chunks...)
	g.merge(&genai.GroundingMetadata{GroundingChunks: chunks, GroundingSupports: sups})
	if !g.full || g.bytes > 6000+maxGroundingURL || len(g.sources) == 0 || len(g.sources) >= 500 {
		t.Fatalf("full=%v bytes=%d sources=%d supports=%d", g.full, g.bytes, len(g.sources), len(g.supports))
	}
	if _, ok := g.byURL["https://long/"+strings.Repeat("u", maxGroundingURL)]; ok {
		t.Fatal("over-long URL kept")
	}
	// Once full, nothing more is retained.
	n := len(g.supports)
	g.merge(&genai.GroundingMetadata{GroundingSupports: sups})
	if len(g.supports) != n {
		t.Fatal("merged past the budget")
	}
	// Unbudgeted: the support count is capped.
	g2 := newGrounding(0)
	g2.addText(0, strings.Repeat("x", 2000))
	var many []*genai.GroundingSupport
	for i := 0; i < 3000; i++ {
		many = append(many, &genai.GroundingSupport{Segment: &genai.Segment{StartIndex: int32(i % 1999), EndIndex: int32(i%1999 + 1)}, GroundingChunkIndices: []int32{0, int32(i % 3)}})
	}
	g2.merge(&genai.GroundingMetadata{GroundingChunks: chunks[1:4], GroundingSupports: many})
	if len(g2.supports) > maxGroundingSupports {
		t.Fatalf("supports %d", len(g2.supports))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c := g2.cites(ctx); c != nil {
		t.Fatal("cites ran after cancellation")
	}
}

// Codex follow-up: a hidden thought between text chunks does not split the
// displayed part; offsets count from the displayed part's start.
func TestGroundingHiddenThoughtBetweenText(t *testing.T) {
	g := newGrounding(0)
	g.addText(0, "ab")
	g.addThought() // not shown: the adapter keeps app index 0 for "cd"
	g.addText(0, "cd")
	g.merge(&genai.GroundingMetadata{
		GroundingChunks:   []*genai.GroundingChunk{{Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}},
		GroundingSupports: []*genai.GroundingSupport{{Segment: &genai.Segment{StartIndex: 2, EndIndex: 4}, GroundingChunkIndices: []int32{0}}},
	})
	b, _ := json.Marshal(g.cites(context.Background()))
	if string(b) != `{"0":[{"end":4,"web":[0]}]}` {
		t.Fatalf("cites %s", b)
	}
}

// Codex follow-up: a held index resolves against the first mapping after
// its chunk, not the final one.
func TestGroundingDeferredUsesNextMapping(t *testing.T) {
	g := newGrounding(0)
	g.addText(0, "abcd")
	g.merge(&genai.GroundingMetadata{GroundingSupports: []*genai.GroundingSupport{{Segment: &genai.Segment{EndIndex: 2}, GroundingChunkIndices: []int32{1}}}})
	g.merge(&genai.GroundingMetadata{GroundingChunks: []*genai.GroundingChunk{
		{Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}, {Web: &genai.GroundingChunkWeb{URI: "https://b", Title: "B"}}}})
	g.merge(&genai.GroundingMetadata{GroundingChunks: []*genai.GroundingChunk{
		{Web: &genai.GroundingChunkWeb{URI: "https://c", Title: "C"}}, {Web: &genai.GroundingChunkWeb{URI: "https://d", Title: "D"}}}})
	// Held and never resolved: dropped.
	g.merge(&genai.GroundingMetadata{GroundingSupports: []*genai.GroundingSupport{{Segment: &genai.Segment{EndIndex: 4}, GroundingChunkIndices: []int32{7}}}})
	b, _ := json.Marshal(g.cites(context.Background()))
	if string(b) != `{"0":[{"end":2,"web":[1]}]}` || g.sources[1].URL != "https://b" {
		t.Fatalf("cites %s sources %+v", b, g.sources)
	}
}

// Codex follow-up: the index mapping is bounded and charged.
func TestGroundingMappingBounded(t *testing.T) {
	g := newGrounding(0)
	g.addText(0, "ab")
	chunks := make([]*genai.GroundingChunk, maxGroundingMapping+50)
	chunks[0] = &genai.GroundingChunk{Web: &genai.GroundingChunkWeb{URI: "https://a", Title: "A"}}
	g.merge(&genai.GroundingMetadata{GroundingChunks: chunks, GroundingSupports: []*genai.GroundingSupport{
		{Segment: &genai.Segment{EndIndex: 2}, GroundingChunkIndices: []int32{0, int32(maxGroundingMapping + 10)}}}})
	if len(g.provIdx) != maxGroundingMapping || g.bytes < int64(8*maxGroundingMapping) || len(g.pending) != 0 {
		t.Fatalf("mapping %d bytes %d pending %d", len(g.provIdx), g.bytes, len(g.pending))
	}
}
