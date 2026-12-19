package provider

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeProvider struct {
	id     string
	models []Model
	rec    string
}

func (p *fakeProvider) ID() string      { return p.id }
func (p *fakeProvider) Name() string    { return p.id }
func (p *fakeProvider) Models() []Model { return p.models }
func (p *fakeProvider) Stream(context.Context, Request) (<-chan Event, error) {
	return nil, errors.New("not implemented")
}

type recProvider struct{ fakeProvider }

func (p *recProvider) RecommendedModel() string { return p.rec }

func TestRegistryDefault(t *testing.T) {
	empty := &fakeProvider{id: "empty"}
	real := &recProvider{fakeProvider{id: "real", models: []Model{{ID: "a"}, {ID: "b"}}, rec: "b"}}
	mock := &fakeProvider{id: "mock", models: []Model{{ID: "m"}}}

	r := NewRegistry(empty, real, mock)
	if p, m := r.Default(); p != "real" || m != "b" {
		t.Fatalf("recommended: %s/%s", p, m)
	}
	real.rec = "gone"
	if p, m := r.Default(); p != "real" || m != "a" {
		t.Fatalf("recommended missing -> first model: %s/%s", p, m)
	}
	r.SetDefault("mock", "m")
	if p, m := r.Default(); p != "mock" || m != "m" {
		t.Fatalf("configured: %s/%s", p, m)
	}
	r.SetDefault("mock", "nope")
	if p, m := r.Default(); p != "real" || m != "a" {
		t.Fatalf("unavailable configured default must fall back: %s/%s", p, m)
	}
	if p, m := NewRegistry(empty).Default(); p != "" || m != "" {
		t.Fatalf("no models: %s/%s", p, m)
	}
}

func TestModelCache(t *testing.T) {
	fallback := []Model{{ID: "static"}}
	var (
		mu    sync.Mutex
		calls int
		fail  bool
	)
	c := NewModelCache("test", fallback, func(ctx context.Context) ([]Model, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if fail {
			return nil, errors.New("upstream down")
		}
		return []Model{{ID: "live"}}, nil
	})
	c.TTL = time.Hour
	c.RetryAfter = time.Hour
	ctx := context.Background()

	if got := c.Models(); got[0].ID != "static" { // first use: fallback + background fetch
		t.Fatalf("got %v", got)
	}
	if err := c.Refresh(ctx); err != nil { // joins the running fetch or starts one
		t.Fatal(err)
	}
	if got := c.Models(); len(got) != 1 || got[0].ID != "live" || !c.Live() {
		t.Fatalf("got %v", got)
	}
	mu.Lock()
	n := calls
	fail = true
	mu.Unlock()
	c.Models() // fresh: no new fetch
	mu.Lock()
	if calls != n {
		t.Fatalf("fetched again within TTL: %d -> %d", n, calls)
	}
	mu.Unlock()

	// A failed refresh keeps the previous good list.
	if err := c.Refresh(ctx); err == nil {
		t.Fatal("expected error")
	}
	if got := c.Models(); got[0].ID != "live" {
		t.Fatalf("lost previous list: %v", got)
	}

	// Empty listings count as failures.
	empty := NewModelCache("empty", fallback, func(context.Context) ([]Model, error) { return nil, nil })
	if err := empty.Refresh(ctx); err == nil || empty.Models()[0].ID != "static" {
		t.Fatalf("err=%v models=%v", err, empty.Models())
	}

	// The returned slice is a copy.
	got := c.Models()
	got[0].ID = "mutated"
	if c.Models()[0].ID != "live" {
		t.Fatal("Models must return a copy")
	}
}
