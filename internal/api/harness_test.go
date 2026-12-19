package api

// Helpers shared by the unit tests: a test server over a fakeStore, JSON
// and SSE requests, and stream and event waits.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/mock"
)

func newTestServer(t *testing.T, store *fakeStore, opts Options, ps ...provider.Provider) (*Server, *httptest.Server) {
	t.Helper()
	if len(ps) == 0 {
		ps = []provider.Provider{&mock.Provider{}}
	}
	s := New(store, provider.NewRegistry(ps...), opts)
	mux := http.NewServeMux()
	s.Register(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() { closeTestServer(s, ts) })
	return s, ts
}

func doJSON(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("decode: %v", err)
		}
	}
	return resp.StatusCode
}

// convResponse is the GET /api/conversations/{id} body.
type convResponse struct {
	Conversation  db.Conversation `json:"conversation"`
	Messages      []db.Message    `json:"messages"`
	HasMoreBefore bool            `json:"has_more_before"`
}

type sseEvent struct {
	name string
	data map[string]any
}

// readSSE parses events from r; onEvent may return false to stop early.
func readSSE(t *testing.T, r io.Reader, onEvent func(sseEvent) bool) {
	t.Helper()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var name, data string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if name != "" {
				var m map[string]any
				if err := json.Unmarshal([]byte(data), &m); err != nil {
					t.Fatalf("bad event data %q: %v", data, err)
				}
				if !onEvent(sseEvent{name, m}) {
					return
				}
			}
			name, data = "", ""
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		}
	}
}

func createConv(t *testing.T, base string, body map[string]any) db.Conversation {
	t.Helper()
	var c db.Conversation
	if code := doJSON(t, "POST", base+"/api/conversations", body, &c); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	return c
}

func postStream(t *testing.T, ctx context.Context, url string, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// streamTurn posts to an SSE endpoint and returns the status code and the
// data of the terminal event (done/error) by name.
func streamTurn(t *testing.T, url string, body any) (int, map[string]map[string]any) {
	t.Helper()
	resp := postStream(t, context.Background(), url, body)
	defer resp.Body.Close()
	evs := map[string]map[string]any{}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, evs
	}
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		evs[ev.name] = ev.data
		return true
	})
	return resp.StatusCode, evs
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startStream(t *testing.T, url string, body any) (*http.Response, context.CancelFunc, <-chan sseEvent) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	resp := postStream(t, ctx, url, body)
	evs := make(chan sseEvent, 64)
	go func() {
		defer close(evs)
		readSSE(t, resp.Body, func(ev sseEvent) bool { evs <- ev; return true })
	}()
	return resp, cancel, evs
}

func waitEvent(t *testing.T, evs <-chan sseEvent, name string) sseEvent {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-evs:
			if !ok {
				t.Fatalf("stream closed before %q", name)
			}
			if ev.name == name {
				return ev
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %q", name)
		}
	}
}

func drain(evs <-chan sseEvent) []string {
	var names []string
	for ev := range evs {
		names = append(names, ev.name)
	}
	return names
}

// errorBodyOf performs a request and decodes the JSON error body.
func errorBodyOf(t *testing.T, method, url string, body any) (int, errorBody) {
	t.Helper()
	var eb errorBody
	code := doJSON(t, method, url, body, &eb)
	return code, eb
}

// closeTestServer stops the generations still running (they outlive a
// test's disconnected client), then closes the server.
func closeTestServer(s *Server, ts *httptest.Server) {
	s.StopStreams()
	ts.Close()
}
