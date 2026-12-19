package mock

import (
	"context"
	"strings"
	"testing"

	"ai-chat/internal/provider"
)

func collect(t *testing.T, ch <-chan provider.Event) (string, []provider.Event) {
	t.Helper()
	var b strings.Builder
	var evs []provider.Event
	for ev := range ch {
		evs = append(evs, ev)
		if ev.Type == provider.EventDelta {
			b.WriteString(ev.Text)
		}
	}
	return b.String(), evs
}

func TestStreamComplete(t *testing.T) {
	p := &Provider{}
	ch, err := p.Stream(context.Background(), provider.Request{Model: "mock-fast", Messages: []provider.Message{{Role: "user", Content: "hi there"}}})
	if err != nil {
		t.Fatal(err)
	}
	text, evs := collect(t, ch)
	if !strings.Contains(text, "```go") || !strings.Contains(text, "| mock |") || !strings.Contains(text, "$e^{i\\pi}") {
		t.Fatalf("missing expected content: %q", text)
	}
	if !strings.HasSuffix(text, "hi there") {
		t.Fatalf("should echo user message, got tail %q", text[len(text)-20:])
	}
	if last := evs[len(evs)-1]; last.Type != provider.EventDone {
		t.Fatalf("last event = %v", last.Type)
	}
}

func TestStreamError(t *testing.T) {
	p := &Provider{}
	ch, _ := p.Stream(context.Background(), provider.Request{Messages: []provider.Message{{Role: "user", Content: "[error]"}}})
	_, evs := collect(t, ch)
	if last := evs[len(evs)-1]; last.Type != provider.EventError || last.Err == nil {
		t.Fatalf("last event = %+v", last)
	}
}

func TestStreamCancel(t *testing.T) {
	p := New()
	ctx, cancel := context.WithCancel(context.Background())
	ch, _ := p.Stream(ctx, provider.Request{Messages: []provider.Message{{Role: "user", Content: "x"}}})
	<-ch // usage
	<-ch // first delta
	cancel()
	for range ch { // must close promptly
	}
}

func TestSplitKeepSpace(t *testing.T) {
	in := "a b\n\nc  d"
	got := splitKeepSpace(in)
	if strings.Join(got, "") != in || len(got) != 4 {
		t.Fatalf("got %q", got)
	}
}
