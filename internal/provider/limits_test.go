package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLimitEvents(t *testing.T) {
	read := func(body string, limit int64) (string, error) {
		b, err := io.ReadAll(LimitEvents(io.NopCloser(strings.NewReader(body)), limit))
		return string(b), err
	}
	ok := "data: 12345\n\ndata: 67890\r\n\r\ndata: x\n\n"
	if got, err := read(ok, 14); err != nil || got != ok {
		t.Fatalf("within the limit: %q %v", got, err)
	}
	_, err := read("data: 1234567890123\n\n", 12)
	var tl *ErrEventTooLarge
	if !errors.As(err, &tl) || tl.Limit != 12 {
		t.Fatalf("over the limit: %v", err)
	}
	// A lone newline does not end an event.
	if _, err := read("data: 123\ndata: 456\n\n", 12); err == nil {
		t.Fatal("multi-line event not counted as one")
	}
	// Carriage returns count (the scanners buffer them too).
	if _, err := read("data: x"+strings.Repeat("\r", 100)+"\n\n", 50); err == nil {
		t.Fatal("a run of CRs bypassed the limit")
	}
	// Mixed framing the genai scanner does not split on ("\n\r\n",
	// "\r\r") does not reset the count.
	if _, err := read(strings.Repeat("data: 1234\n\r\n", 10), 50); err == nil {
		t.Fatal("\\n\\r\\n reset the limit")
	}
	if _, err := read(strings.Repeat("data: 1234\r\r", 10), 50); err == nil {
		t.Fatal("\\r\\r reset the limit")
	}
	// CRLF framing resets on "\r\n\r\n".
	if _, err := read(strings.Repeat("data: 1234567890\r\n\r\n", 20), 20); err != nil {
		t.Fatalf("CRLF framing: %v", err)
	}
}

func TestLimitTransportOnlySSE(t *testing.T) {
	big := strings.Repeat("x", 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.URL.Query().Get("ct"))
		_, _ = io.WriteString(w, big)
	}))
	defer srv.Close()
	c := &http.Client{Transport: LimitTransport(nil, 50)}
	for ct, wantErr := range map[string]bool{"application/json": false, "text/event-stream": true} {
		ctx, tripped := WatchEventLimit(context.Background())
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"?ct="+ct, nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if (err != nil) != wantErr || tripped() != wantErr {
			t.Errorf("%s: err=%v tripped=%v", ct, err, tripped())
		}
	}
}

func TestNearestEffortAndCaps(t *testing.T) {
	for _, tc := range []struct {
		effort string
		sup    []string
		want   string
	}{
		{"medium", []string{"low", "high"}, "high"},
		{"max", []string{"low", "medium", "high"}, "high"},
		{"low", []string{"high", "max"}, "high"},
		{"high", []string{"low", "medium", "high", "max"}, "high"},
		{"", []string{"low"}, ""},
		{"low", nil, ""},
		{"weird", []string{"low"}, ""},
	} {
		if got := NearestEffort(tc.effort, tc.sup); got != tc.want {
			t.Errorf("NearestEffort(%q, %v) = %q, want %q", tc.effort, tc.sup, got, tc.want)
		}
	}
	c := Capabilities{Images: true, PDF: true}
	if !c.Supports("image/png") || !c.Supports("application/pdf") || c.Supports("image/gif") || c.Supports("text/plain") {
		t.Fatal("Supports")
	}
	if got := Truncate("가나다라", 2); got != "가나…" || Truncate("ab", 5) != "ab" {
		t.Fatalf("Truncate %q", got)
	}
}
