//go:build live

// Live checks for share links (docs/share-links-design.md 3.3 [live 확인]):
// the exact input count used for guest reservations (system instruction
// folded into the contents on AI Studio), and whether thoughts count
// toward maxOutputTokens (if not, Gemini 3 cannot be bounded for guests).
// Tiny prompts on LIVE_GEMINI_MODEL (default gemini-3.5-flash-lite).
package google

import (
	"context"
	"testing"
	"time"

	"ai-chat/internal/provider"
)

func usageOf(t *testing.T, p *Provider, req provider.Request) (provider.Usage, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var u provider.Usage
	stop := ""
	for ev := range ch {
		switch ev.Type {
		case provider.EventUsage:
			u = ev.Usage
		case provider.EventDone:
			stop = ev.StopReason
		case provider.EventError:
			t.Fatal(ev.Err)
		}
	}
	return u, stop
}

func TestLiveShareCountInput(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			req := provider.Request{Model: liveModel(), System: "Answer with one word.", MaxTokens: 64,
				Messages: []provider.Message{{Role: "user", Content: "Color of the sky?"}}}
			n, err := p.CountInput(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			u, _ := usageOf(t, p, req)
			t.Logf("countTokens %d, billed prompt %d, final %v", n, u.InputTokens, u.Final)
			if n < u.InputTokens {
				t.Errorf("count %d below the billed prompt %d", n, u.InputTokens)
			}
			if !u.Final {
				t.Errorf("usage not final: %+v", u)
			}
		})
	}
}

// TestLiveShareThoughtsWithinMaxOutput: candidates + thoughts must stay
// within maxOutputTokens for a guest's M_out to bound the turn.
func TestLiveShareThoughtsWithinMaxOutput(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			const maxOut = 200
			u, stop := usageOf(t, p, provider.Request{Model: liveModel(), MaxTokens: maxOut, Effort: provider.EffortHigh,
				Messages: []provider.Message{{Role: "user", Content: "Think step by step: what is 17*23? Answer with the number."}}})
			t.Logf("output (candidates+thoughts) %d of max %d, stop %q", u.OutputTokens, maxOut, stop)
			if u.OutputTokens > maxOut {
				t.Errorf("thoughts are not within maxOutputTokens (%d > %d): Gemini 3 cannot be bounded for guests", u.OutputTokens, maxOut)
			}
		})
	}
}
