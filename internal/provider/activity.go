package provider

import (
	"context"
	"io"
	"net/http"
)

// Upstream activity: the API layer aborts a generation when the provider
// has been silent for too long (UPSTREAM_IDLE_TIMEOUT). Events on the
// stream channel count as activity, but a model may think for minutes
// without visible text; adapters report everything else they receive
// (keep-alive pings, thinking deltas, empty chunks, raw body bytes) with
// NoteActivity so such a stream is not mistaken for a dead one.

type activityKey struct{}

// WithActivity returns a context whose NoteActivity calls fn. fn must be
// cheap and safe for concurrent use.
func WithActivity(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, activityKey{}, fn)
}

// NoteActivity reports upstream activity for the stream that ctx belongs to
// (no-op without WithActivity).
func NoteActivity(ctx context.Context) {
	if fn, _ := ctx.Value(activityKey{}).(func()); fn != nil {
		fn()
	}
}

// ActivityBody wraps a response body so every successful read reports
// activity for ctx. Used where an SDK swallows keep-alives (Anthropic
// "ping" events) before they reach the adapter.
func ActivityBody(ctx context.Context, body io.ReadCloser) io.ReadCloser {
	fn, _ := ctx.Value(activityKey{}).(func())
	if fn == nil || body == nil {
		return body
	}
	return &activityBody{ReadCloser: body, fn: fn}
}

type activityBody struct {
	io.ReadCloser
	fn func()
}

func (b *activityBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.fn()
	}
	return n, err
}

// ActivityReader wraps r so every successful read reports activity for ctx.
// Adapters use it to report upload progress as upstream activity.
func ActivityReader(ctx context.Context, r io.Reader) io.Reader {
	return &activityReader{r: r, ctx: ctx}
}

// activityReader reports upload progress as upstream activity.
type activityReader struct {
	r   io.Reader
	ctx context.Context
}

func (r *activityReader) Read(b []byte) (int, error) {
	n, err := r.r.Read(b)
	if n > 0 {
		NoteActivity(r.ctx)
	}
	return n, err
}

// WrapActivity wraps resp.Body (if any) with ActivityBody for the request's
// context; convenient in HTTP middleware.
func WrapActivity(req *http.Request, resp *http.Response) {
	if resp != nil && resp.Body != nil {
		resp.Body = ActivityBody(req.Context(), resp.Body)
	}
}
