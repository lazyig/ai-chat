package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestErrorKinds(t *testing.T) {
	e := NewError(KindRateLimit, "Anthropic", 429, "rate limit exceeded")
	if e.Error() != "Anthropic: rate limit exceeded" {
		t.Fatalf("Error() = %q", e.Error())
	}
	if KindOf(fmt.Errorf("wrapped: %w", e)) != KindRateLimit {
		t.Fatal("kind of a wrapped *Error")
	}
	if KindOf(errors.New("x")) != KindProvider || KindOf(context.DeadlineExceeded) != KindTimeout {
		t.Fatal("fallback kinds")
	}
	if NewError("", "", 0, "plain").Kind != KindProvider || NewError("", "", 0, "plain").Error() != "plain" {
		t.Fatal("defaults")
	}
}

func TestRedactTruncate(t *testing.T) {
	if got := Redact("key=abc and abc", "abc", ""); got != "key=[redacted] and [redacted]" {
		t.Fatalf("Redact = %q", got)
	}
	if got := Truncate("가나다라", 2); got != "가나…" {
		t.Fatalf("Truncate = %q", got)
	}
	if got := Truncate("abc", 3); got != "abc" {
		t.Fatalf("Truncate = %q", got)
	}
}

func TestIsContextTooLong(t *testing.T) {
	for _, msg := range []string{
		"prompt is too long: 250000 tokens > 200000 maximum",
		"This model's maximum context length is 4096 tokens",
		"The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).",
		"request exceeds the available context size",
		"input is too long for the context window",
		"Input too long: 9000 tokens",
	} {
		if !IsContextTooLong(msg) {
			t.Errorf("not detected: %q", msg)
		}
	}
	for _, msg := range []string{"rate limit exceeded", "invalid api key", "message too long"} {
		if IsContextTooLong(msg) {
			t.Errorf("false positive: %q", msg)
		}
	}
}

func TestActivity(t *testing.T) {
	n := 0
	ctx := WithActivity(context.Background(), func() { n++ })
	NoteActivity(ctx)
	NoteActivity(context.Background()) // no-op
	body := ActivityBody(ctx, io.NopCloser(strings.NewReader("abcdef")))
	buf := make([]byte, 2)
	for {
		if _, err := body.Read(buf); err != nil {
			break
		}
	}
	if n != 4 { // 1 + three 2-byte reads
		t.Fatalf("activity count = %d", n)
	}
	req, _ := http.NewRequestWithContext(context.Background(), "GET", "http://x", nil)
	resp := &http.Response{Body: io.NopCloser(strings.NewReader("x"))}
	WrapActivity(req, resp) // no activity func: body unchanged
	if _, ok := resp.Body.(*activityBody); ok {
		t.Fatal("wrapped without an activity func")
	}
}

func TestStripURLQuery(t *testing.T) {
	in := `Post "https://h.example/upload?key=SECRET&x=1": EOF; see http://a/b?sig=abc#f and https://plain/x`
	got := Redact(in)
	if strings.Contains(got, "SECRET") || strings.Contains(got, "sig=") || !strings.Contains(got, `"https://h.example/upload": EOF`) ||
		!strings.Contains(got, "http://a/b and") || !strings.Contains(got, "https://plain/x") {
		t.Fatalf("%q", got)
	}
}
