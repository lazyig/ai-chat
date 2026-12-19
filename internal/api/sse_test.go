package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A single event larger than maxPendingSSE (e.g. the final `done` carrying a
// very long answer) must still reach a healthy client.
func TestSSEWriterLargeSingleEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := newSSEWriter(rec, time.Second)
	big := strings.Repeat("x", maxPendingSSE+1024)
	sw.event("done", map[string]string{"content": big})
	sw.close()

	select {
	case <-sw.Failed():
		t.Fatal("writer failed on a single large event")
	default:
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, "event: done\n") || !strings.Contains(body, big) {
		t.Fatalf("done event not written (got %d bytes)", len(body))
	}
}
