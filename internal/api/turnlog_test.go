package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ai-chat/internal/provider/anthropic"
)

// The turn log records whether fast mode was requested and the speed the
// API reported (usage.speed), so fast mode can be verified from logs alone.
func TestTurnLogSpeed(t *testing.T) {
	for _, fast := range []bool{true, false} {
		t.Run(fmt.Sprint("fast=", fast), func(t *testing.T) {
			var mu sync.Mutex
			var buf bytes.Buffer
			prev := slog.Default()
			defer slog.SetDefault(prev)
			slog.SetDefault(slog.New(slog.NewJSONHandler(&lockedWriter{mu: &mu, w: &buf}, nil)))

			speed := "standard"
			if fast {
				speed = "fast"
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					http.NotFound(w, r)
					return
				}
				body, _ := io.ReadAll(r.Body)
				// The title request (another model) is never fast.
				if strings.Contains(string(body), `"model":"claude-opus-5-5"`) {
					if got := strings.Contains(string(body), `"speed":"fast"`); got != fast {
						t.Errorf("request speed fast = %v, want %v", got, fast)
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				send := func(ev, data string) {
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data)
					w.(http.Flusher).Flush()
				}
				send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":9,"output_tokens":1,"speed":"`+speed+`"}}}`)
				send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
				send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`)
				send("content_block_stop", `{"type":"content_block_stop","index":0}`)
				send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`)
				send("message_stop", `{"type":"message_stop"}`)
			}))
			defer upstream.Close()
			zero := 0
			p := anthropic.New(anthropic.Options{APIKey: "sk-ant-test", BaseURL: upstream.URL, MaxRetries: &zero})

			store := newFakeStore()
			srv, ts := newTestServer(t, store, Options{}, p)
			c := createConv(t, ts.URL, map[string]any{"provider": "anthropic", "model": "claude-opus-5-5", "settings": map[string]any{"fast": fast}})
			resp, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "go"})
			defer cancel()
			defer resp.Body.Close()
			waitEvent(t, evs, "done")
			wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer wcancel()
			if err := srv.WaitStreams(wctx); err != nil {
				t.Fatal(err)
			}

			mu.Lock()
			defer mu.Unlock()
			var line map[string]any
			for _, l := range strings.Split(buf.String(), "\n") {
				var m map[string]any
				if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == "turn" {
					line = m
				}
			}
			if line == nil {
				t.Fatalf("no turn log in %s", buf.String())
			}
			if line["fast_requested"] != fast || line["speed"] != speed {
				t.Fatalf("fast_requested = %v, speed = %v; want %v, %q", line["fast_requested"], line["speed"], fast, speed)
			}
		})
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
