package provider

import (
	"context"
	"errors"
	"testing"
	"time"
)

// funcProvider streams whatever run sends.
type funcProvider struct {
	fakeProvider
	startErr error
	run      func(ctx context.Context, ch chan<- Event)
}

func (p *funcProvider) Stream(ctx context.Context, _ Request) (<-chan Event, error) {
	if p.startErr != nil {
		return nil, p.startErr
	}
	ch := make(chan Event)
	go func() {
		defer close(ch)
		p.run(ctx, ch)
	}()
	return ch, nil
}

func sendAll(ctx context.Context, ch chan<- Event, evs ...Event) {
	for _, ev := range evs {
		select {
		case ch <- ev:
		case <-ctx.Done():
			return
		}
	}
}

func TestComplete(t *testing.T) {
	ctx := context.Background()
	ok := &funcProvider{run: func(ctx context.Context, ch chan<- Event) {
		sendAll(ctx, ch,
			Event{Type: EventUsage, Usage: Usage{InputTokens: 3}},
			Event{Type: EventDelta, Text: "Hel"},
			Event{Type: EventDelta, Text: "lo"},
			Event{Type: EventUsage, Usage: Usage{InputTokens: 3, OutputTokens: 2}},
			Event{Type: EventDone, StopReason: StopMaxTokens})
	}}
	c, err := Complete(ctx, ok, Request{})
	if err != nil || c.Text != "Hello" || c.Usage.OutputTokens != 2 || c.StopReason != StopMaxTokens {
		t.Fatalf("complete: %+v %v", c, err)
	}

	boom := errors.New("boom")
	if _, err := Complete(ctx, &funcProvider{startErr: boom}, Request{}); !errors.Is(err, boom) {
		t.Fatalf("start error: %v", err)
	}
	failing := &funcProvider{run: func(ctx context.Context, ch chan<- Event) {
		sendAll(ctx, ch, Event{Type: EventDelta, Text: "x"}, Event{Type: EventError, Err: boom})
	}}
	if _, err := Complete(ctx, failing, Request{}); !errors.Is(err, boom) {
		t.Fatalf("stream error: %v", err)
	}
	truncated := &funcProvider{run: func(ctx context.Context, ch chan<- Event) {
		sendAll(ctx, ch, Event{Type: EventDelta, Text: "x"})
	}}
	if _, err := Complete(ctx, truncated, Request{}); err == nil {
		t.Fatal("stream without terminal event must fail")
	}

	// A hanging provider is bounded by ctx, and its goroutine is released.
	stopped := make(chan struct{})
	hang := &funcProvider{run: func(ctx context.Context, ch chan<- Event) {
		<-ctx.Done()
		close(stopped)
	}}
	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := Complete(tctx, hang, Request{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("provider goroutine not cancelled")
	}
}
