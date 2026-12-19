//go:build live

// Live smoke tests against a running OpenAI-compatible server (e.g. Ollama,
// llama.cpp server). Skipped unless OPENAI_COMPAT_LIVE_URL is set to the API
// root (e.g. http://127.0.0.1:11434/v1). OPENAI_COMPAT_LIVE_MODEL picks the
// model (default smollm2:135m); OPENAI_COMPAT_LIVE_KEY is an optional key.
//
//	OPENAI_COMPAT_LIVE_URL=http://127.0.0.1:11434/v1 go test -tags live -run TestLive ./internal/provider/openaicompat/
package openaicompat

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/provider"
)

func liveProvider(t *testing.T) (*Provider, string) {
	t.Helper()
	base := os.Getenv("OPENAI_COMPAT_LIVE_URL")
	if base == "" {
		t.Skip("OPENAI_COMPAT_LIVE_URL not set")
	}
	model := os.Getenv("OPENAI_COMPAT_LIVE_MODEL")
	if model == "" {
		model = "smollm2:135m"
	}
	return New(Options{
		Name:    "live",
		BaseURL: base,
		APIKey:  os.Getenv("OPENAI_COMPAT_LIVE_KEY"),
		Models:  []string{model},
	}), model
}

func TestLiveModels(t *testing.T) {
	p, model := liveProvider(t)
	if err := p.ModelCache().Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	ms := p.Models()
	for _, m := range ms {
		t.Logf("%s", m.ID)
	}
	if len(ms) == 0 || ms[0].ID != model {
		t.Fatalf("models = %v, want %q first", ms, model)
	}
}

func TestLiveStream(t *testing.T) {
	p, model := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{
		Model:     model,
		System:    "Answer in one short sentence.",
		Messages:  []provider.Message{{Role: "user", Content: "What color is the sky?"}},
		MaxTokens: 64,
	})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var last provider.Event
	var usage provider.Usage
	for ev := range ch {
		switch ev.Type {
		case provider.EventDelta:
			text.WriteString(ev.Text)
		case provider.EventUsage:
			usage = ev.Usage
		}
		last = ev
	}
	t.Logf("text: %q", text.String())
	t.Logf("usage: %+v stop: %q", usage, last.StopReason)
	if last.Type != provider.EventDone {
		t.Fatalf("last event = %+v", last)
	}
	if strings.TrimSpace(text.String()) == "" {
		t.Fatal("empty answer")
	}
	if usage.InputTokens == 0 || usage.OutputTokens == 0 {
		t.Errorf("missing usage: %+v", usage)
	}
}

func TestLiveMaxTokens(t *testing.T) {
	p, model := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{
		Model:     model,
		Messages:  []provider.Message{{Role: "user", Content: "Write a long story about a dragon."}},
		MaxTokens: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	var last provider.Event
	for ev := range ch {
		last = ev
	}
	if last.Type != provider.EventDone || last.StopReason != provider.StopMaxTokens {
		t.Fatalf("last event = %+v, want done with max_tokens", last)
	}
}

func TestLiveUnknownModel(t *testing.T) {
	p, _ := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{
		Model:    "no-such-model-xyz",
		Messages: []provider.Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var last provider.Event
	for ev := range ch {
		last = ev
	}
	if last.Type != provider.EventError {
		t.Fatalf("last event = %+v, want error", last)
	}
	t.Logf("error: %v", last.Err)
}
