package provider

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// ModelCache serves a provider's model list from a periodically refreshed
// upstream listing (e.g. a Models API), with a static fallback.
//
// Models never blocks on the network: it returns the last good listing (or
// the fallback before the first successful fetch) and starts a background
// refresh when the cached list is due. A failed refresh keeps the previous
// list and is retried after RetryAfter.
type ModelCache struct {
	name     string // for logs
	fetch    func(ctx context.Context) ([]Model, error)
	fallback []Model

	TTL        time.Duration // how long a successful listing is used (default 10m)
	RetryAfter time.Duration // delay before retrying a failed fetch (default 1m)
	Timeout    time.Duration // per-fetch timeout (default 15s)

	mu       sync.Mutex
	models   []Model   // nil until the first successful fetch
	next     time.Time // zero: refresh on first use
	inflight *refreshCall
}

type refreshCall struct {
	done chan struct{}
	err  error
}

// NewModelCache returns a cache that lists models with fetch and serves
// fallback until (and whenever) no successful listing is available.
func NewModelCache(name string, fallback []Model, fetch func(ctx context.Context) ([]Model, error)) *ModelCache {
	return &ModelCache{
		name:       name,
		fetch:      fetch,
		fallback:   fallback,
		TTL:        10 * time.Minute,
		RetryAfter: time.Minute,
		Timeout:    15 * time.Second,
	}
}

// Models returns the current list (a copy) and triggers a background
// refresh if one is due.
func (c *ModelCache) Models() []Model {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inflight == nil && !time.Now().Before(c.next) {
		c.startLocked()
	}
	return c.currentLocked()
}

// Refresh fetches the listing now (or joins a fetch already running), waits
// for it and reports its error. ctx only bounds the wait.
func (c *ModelCache) Refresh(ctx context.Context) error {
	c.mu.Lock()
	call := c.inflight
	if call == nil {
		call = c.startLocked()
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Live reports whether the list comes from a successful upstream listing.
func (c *ModelCache) Live() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.models != nil
}

func (c *ModelCache) currentLocked() []Model {
	src := c.models
	if src == nil {
		src = c.fallback
	}
	return append([]Model(nil), src...)
}

// startLocked launches a background fetch bounded by Timeout.
func (c *ModelCache) startLocked() *refreshCall {
	call := &refreshCall{done: make(chan struct{})}
	c.inflight = call
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
		defer cancel()
		call.err = c.refresh(ctx)
		close(call.done)
	}()
	return call
}

func (c *ModelCache) refresh(ctx context.Context) error {
	ms, err := c.fetch(ctx)
	if err == nil && len(ms) == 0 {
		err = errors.New("listing returned no usable models")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inflight = nil
	if err != nil {
		c.next = time.Now().Add(c.RetryAfter)
		state := "using static list"
		if c.models != nil {
			state = "keeping previous list"
		}
		slog.Warn("model list refresh failed; "+state, "provider", c.name, "err", err)
		return err
	}
	if c.models == nil {
		slog.Info("model list loaded", "provider", c.name, "count", len(ms))
	}
	c.models = ms
	c.next = time.Now().Add(c.TTL)
	return nil
}
