package provider

import (
	"context"
	"errors"
	"strings"
)

// Completion is the result of Complete.
type Completion struct {
	Text       string
	Usage      Usage
	StopReason string
}

// Complete runs a non-streaming request through any provider's Stream,
// collecting the deltas. It returns the provider's error (start failure or
// EventError), ctx's error if ctx ends first, or an error if the stream ends
// without a terminal event. Bound ctx with a timeout: Complete waits for the
// whole answer.
func Complete(ctx context.Context, p Provider, req Request) (Completion, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops the provider goroutine on every return path
	events, err := p.Stream(ctx, req)
	if err != nil {
		return Completion{}, err
	}
	var (
		out  Completion
		text strings.Builder
	)
	for {
		select {
		case <-ctx.Done():
			return Completion{}, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				if err := ctx.Err(); err != nil {
					return Completion{}, err
				}
				return Completion{}, errors.New("stream ended without a result")
			}
			switch ev.Type {
			case EventDelta:
				text.WriteString(ev.Text)
			case EventUsage:
				out.Usage = ev.Usage
			case EventError:
				if ev.Err == nil {
					return Completion{}, errors.New("unknown provider error")
				}
				return Completion{}, ev.Err
			case EventDone:
				out.Text, out.StopReason = text.String(), ev.StopReason
				return out, nil
			}
		}
	}
}
