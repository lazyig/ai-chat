package anthropic

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/provider"
)

// The SDK swallows "ping" events; the body wrapper still reports them as
// upstream activity, so a long thinking phase is not taken for silence.
func TestPingsCountAsActivity(t *testing.T) {
	var n atomic.Int32
	p := newTestProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sse(w, "message_start", evMessageStart)
		before := n.Load()
		for i := 0; i < 3; i++ {
			sse(w, "ping", `{"type":"ping"}`)
			time.Sleep(20 * time.Millisecond)
		}
		if n.Load() <= before {
			t.Error("pings produced no activity")
		}
		sse(w, "content_block_start", evTextStart)
		sse(w, "content_block_delta", textDelta("hi"))
		sse(w, "content_block_stop", evBlockStop1)
		sse(w, "message_delta", evMessageDelta)
		sse(w, "message_stop", evMessageStop)
	}))
	ctx := provider.WithActivity(context.Background(), func() { n.Add(1) })
	ch, err := p.Stream(ctx, userReq("claude-opus-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := collect(t, ch); text != "hi" {
		t.Fatalf("text = %q", text)
	}
}
