package openaicompat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"ai-chat/internal/provider"
)

// Redirects are never followed (they could carry the key elsewhere); a 3xx
// is an error.
func TestRedirectNotFollowed(t *testing.T) {
	var followed atomic.Bool
	p := newTestProvider(t, testKey, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	_, evs := streamOK(t, p)
	err := evs[len(evs)-1].Err
	if err == nil || !strings.Contains(err.Error(), "redirect (307)") || followed.Load() {
		t.Fatalf("err = %v, followed = %v", err, followed.Load())
	}
	if _, err := p.listModels(context.Background()); err == nil || followed.Load() {
		t.Fatalf("listing followed a redirect: %v", err)
	}
}

func TestErrorKindsAndPaths(t *testing.T) {
	var path atomic.Value
	cases := map[int]string{401: provider.KindAuth, 429: provider.KindRateLimit, 503: provider.KindOverloaded, 504: provider.KindTimeout}
	for status, kind := range cases {
		p := newTestProvider(t, testKey, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path.Store(r.URL.Path)
			w.WriteHeader(status)
			io.WriteString(w, `{"error":"x"}`)
		}))
		_, evs := streamOK(t, p)
		var pe *provider.Error
		if err := evs[len(evs)-1].Err; !errors.As(err, &pe) || pe.Kind != kind || pe.Status != status {
			t.Errorf("%d: %#v", status, err)
		}
		// base_url "<server>/v1/" + "chat/completions", joined without a double slash.
		if got := path.Load(); got != "/v1/chat/completions" {
			t.Errorf("path = %v", got)
		}
	}
}

// Keep-alive comments and reasoning deltas count as upstream activity.
func TestStreamReportsActivity(t *testing.T) {
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		write(w, ": keep-alive\n\n")
		write(w, `data: {"choices":[{"delta":{"reasoning_content":"hmm"}}]}`+"\n\n")
		write(w, `data: {"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	var n atomic.Int32
	ctx := provider.WithActivity(context.Background(), func() { n.Add(1) })
	ch, err := p.Stream(ctx, basicReq())
	if err != nil {
		t.Fatal(err)
	}
	collect(t, ch)
	if n.Load() < 4 {
		t.Fatalf("activity = %d", n.Load())
	}
}
