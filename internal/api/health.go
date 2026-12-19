package api

import (
	"net/http"
	"sync/atomic"
)

// Health serves liveness and readiness probes.
//
// Readiness only reports shutdown: a database blip must not take the only
// replica out of the Service (requests that need the database fail on their
// own and recover with it; running streams ride it out). The server logs
// failed database pings separately (see cmd/server).
type Health struct {
	ready atomic.Bool
}

// NewHealth creates probes. Starts not ready.
func NewHealth() *Health { return &Health{} }

// SetReady flips readiness (false once shutdown begins).
func (h *Health) SetReady(v bool) { h.ready.Store(v) }

// Register mounts /healthz and /readyz.
func (h *Health) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !h.ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}
