package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
)

// Upstream SSE event size limits (docs/multimodal-design.md 2.6 rule 3):
// the SDKs buffer a whole event before decoding it (Anthropic up to 32 MiB,
// genai up to 256 MiB), so the response body is cut before that.
const (
	AnthropicEventLimit = 8 << 20
	GenAIEventLimit     = 16 << 20
)

// ErrEventTooLarge is returned by a LimitEvents body when one SSE event
// exceeds the limit.
type ErrEventTooLarge struct{ Limit int64 }

func (e *ErrEventTooLarge) Error() string {
	if e.Limit < 1<<20 {
		return fmt.Sprintf("the response event is too large (over %d bytes)", e.Limit)
	}
	return fmt.Sprintf("the response event is too large (over %d MiB)", e.Limit>>20)
}

// LimitEvents wraps an SSE response body: once more than limit bytes arrive
// without an event separator, Read fails with *ErrEventTooLarge. Every byte
// counts (CRs too: the SDK scanners buffer them), and only the separators
// genai's scanner splits on ("\n\n" and "\r\n\r\n") end an event; the
// Anthropic SDK's line scanner accepts more, which only makes this stricter.
func LimitEvents(body io.ReadCloser, limit int64) io.ReadCloser {
	if body == nil || limit <= 0 {
		return body
	}
	return &eventLimiter{ReadCloser: body, limit: limit}
}

type eventLimiter struct {
	io.ReadCloser
	limit int64
	n     int64  // bytes of the current event
	tail  uint32 // last four bytes, newest lowest
	err   error
	trip  *atomic.Bool // set when the limit is hit (WatchEventLimit)
}

func (l *eventLimiter) Read(p []byte) (int, error) {
	if l.err != nil {
		return 0, l.err
	}
	n, err := l.ReadCloser.Read(p)
	for _, c := range p[:n] {
		l.tail = l.tail<<8 | uint32(c)
		if l.tail&0xFFFF == 0x0A0A || l.tail == 0x0D0A0D0A { // "\n\n", "\r\n\r\n": the event ended
			l.n = 0
			continue
		}
		l.n++
		if l.n > l.limit {
			l.err = &ErrEventTooLarge{Limit: l.limit}
			if l.trip != nil {
				l.trip.Store(true)
			}
			return 0, l.err
		}
	}
	return n, err
}

// LimitTransport wraps a RoundTripper so event-stream responses are
// size-limited (LimitEvents). Other responses pass unchanged.
func LimitTransport(rt http.RoundTripper, limit int64) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		res, err := rt.RoundTrip(req)
		if res != nil && res.Body != nil && strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
			l := &eventLimiter{ReadCloser: res.Body, limit: limit}
			l.trip, _ = req.Context().Value(eventLimitKey{}).(*atomic.Bool)
			res.Body = l
		}
		return res, err
	})
}

type eventLimitKey struct{}

// WatchEventLimit returns a context whose requests report a tripped event
// limit through tripped. Some SDKs (genai) turn the read error into a
// decoding error of the partial event, so the cause would be lost.
func WatchEventLimit(ctx context.Context) (_ context.Context, tripped func() bool) {
	var b atomic.Bool
	return context.WithValue(ctx, eventLimitKey{}, &b), b.Load
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
