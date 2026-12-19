package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// maxPendingSSE bounds the bytes already queued for a client that is not
// keeping up; once exceeded, the next write treats the client as stalled.
const maxPendingSSE = 4 << 20

// sseWriter queues SSE events and writes them from its own goroutine, so a
// slow or stalled client never delays persistence or lease renewal in the
// generate loop. Each socket write has a deadline; on any write error, or if
// more than maxPendingSSE bytes pile up, the writer fails: further events are
// dropped and Failed() is closed.
type sseWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	timeout time.Duration

	mu       sync.Mutex
	buf      []byte // queued, not yet handed to the writer goroutine
	failed   bool
	closing  bool
	wake     chan struct{} // cap 1
	failedCh chan struct{} // closed on failure
	done     chan struct{} // closed when the writer goroutine exits
}

func newSSEWriter(w http.ResponseWriter, timeout time.Duration) *sseWriter {
	sw := &sseWriter{
		w: w, rc: http.NewResponseController(w), timeout: timeout,
		wake: make(chan struct{}, 1), failedCh: make(chan struct{}), done: make(chan struct{}),
	}
	go sw.run()
	return sw
}

func (sw *sseWriter) run() {
	defer close(sw.done)
	for range sw.wake {
		for {
			sw.mu.Lock()
			chunk, closing := sw.buf, sw.closing
			sw.buf = nil
			sw.mu.Unlock()
			if len(chunk) == 0 {
				if closing {
					if !sw.isFailed() {
						// Don't leak the deadline into the next request on a
						// keep-alive connection.
						_ = sw.rc.SetWriteDeadline(time.Time{})
					}
					return
				}
				break
			}
			if err := sw.writeNow(chunk); err != nil {
				sw.fail()
			}
		}
	}
}

func (sw *sseWriter) writeNow(b []byte) error {
	if sw.isFailed() {
		return nil // drop
	}
	if err := sw.rc.SetWriteDeadline(time.Now().Add(sw.timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	if _, err := sw.w.Write(b); err != nil {
		return err
	}
	return sw.rc.Flush()
}

func (sw *sseWriter) fail() {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if !sw.failed {
		sw.failed = true
		sw.buf = nil
		close(sw.failedCh)
	}
}

func (sw *sseWriter) isFailed() bool {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.failed
}

// Failed is closed once the client is gone or stalled.
func (sw *sseWriter) Failed() <-chan struct{} { return sw.failedCh }

func (sw *sseWriter) write(format string, args ...any) {
	sw.mu.Lock()
	if sw.failed || sw.closing {
		sw.mu.Unlock()
		return
	}
	// Judge the backlog before appending: a single large event (the final
	// `done` carries the whole answer) must not count as a stalled client.
	over := len(sw.buf) > maxPendingSSE
	if !over {
		sw.buf = fmt.Appendf(sw.buf, format, args...)
	}
	sw.mu.Unlock()
	if over {
		sw.fail()
		return
	}
	select {
	case sw.wake <- struct{}{}:
	default:
	}
}

func (sw *sseWriter) event(name string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		slog.Error("sse marshal", "err", err)
		return
	}
	sw.write("event: %s\ndata: %s\n\n", name, b)
}

func (sw *sseWriter) comment(s string) { sw.write(": %s\n\n", s) }

// close flushes what is queued (bounded by the write deadline) and stops the
// writer goroutine. The ResponseWriter is not used after close returns.
func (sw *sseWriter) close() {
	sw.mu.Lock()
	sw.closing = true
	sw.mu.Unlock()
	select {
	case sw.wake <- struct{}{}:
	default:
	}
	<-sw.done
}
