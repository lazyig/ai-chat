package openaicompat

import (
	"bufio"
	"net/http"
	"strings"
	"testing"

	"ai-chat/internal/provider"
)

func rawServer(t *testing.T, body string) *Provider {
	return newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		write(w, body)
	}))
}

func terminal(evs []provider.Event) provider.Event { return evs[len(evs)-1] }

// An event's data may span several "data:" lines (joined with "\n").
func TestMultiLineDataEvent(t *testing.T) {
	p := rawServer(t, "data: {\"choices\":[{\"delta\":\n"+
		"data: {\"content\":\"Hel\"}}]}\n\n"+
		"data:{\"choices\":[{\"delta\":{\"content\":\"lo\"},\n"+
		"data:\"finish_reason\":\"stop\"}]}\n\n"+
		"data: [DONE]\n\n")
	text, evs := streamOK(t, p)
	if text != "Hello" || terminal(evs).Type != provider.EventDone {
		t.Fatalf("text=%q last=%+v", text, terminal(evs))
	}
}

// Bare "\r" and "\r\n" line endings, and a leading BOM.
func TestLineEndingsAndBOM(t *testing.T) {
	for name, body := range map[string]string{
		"cr":   "\uFEFFdata: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\r\rdata: {\"choices\":[{\"delta\":{\"content\":\"b\"},\"finish_reason\":\"stop\"}]}\r\rdata: [DONE]\r\r",
		"crlf": "\uFEFF: hi\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\r\n\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"b\"}}]}\r\n\r\ndata: [DONE]\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			text, evs := streamOK(t, rawServer(t, body))
			if text != "ab" || terminal(evs).Type != provider.EventDone {
				t.Fatalf("text=%q last=%+v", text, terminal(evs))
			}
		})
	}
}

// A chunk that cannot be decoded ends the stream with an error, not Done.
func TestMalformedChunkIsError(t *testing.T) {
	text, evs := streamOK(t, rawServer(t, "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"+
		"data: {\"choices\":[{\"delta\":\n\n"+
		"data: {\"choices\":[{\"delta\":{\"content\":\"b\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	last := terminal(evs)
	if text != "a" || last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "malformed") {
		t.Fatalf("text=%q last=%+v", text, last)
	}
}

// A 200 response with a pretty-printed JSON error instead of SSE.
func TestPrettyPrintedErrorBody(t *testing.T) {
	p := newTestProvider(t, "", nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write(w, "{\n  \"error\": {\n    \"message\": \"model failed to load\",\n    \"type\": \"server_error\"\n  }\n}\n")
	}))
	_, evs := streamOK(t, p)
	if last := terminal(evs); last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "model failed to load") {
		t.Fatalf("last = %+v", last)
	}
	// Non-JSON, non-SSE body: generic error.
	_, evs = streamOK(t, rawServer(t, "<html>oops</html>\n"))
	if last := terminal(evs); last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "ended unexpectedly") {
		t.Fatalf("html body: %+v", last)
	}
}

// The final event may lack its terminating blank line.
func TestLastEventWithoutBlankLine(t *testing.T) {
	text, evs := streamOK(t, rawServer(t, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"},\"finish_reason\":\"length\"}]}"))
	if last := terminal(evs); text != "x" || last.Type != provider.EventDone || last.StopReason != provider.StopMaxTokens {
		t.Fatalf("text=%q last=%+v", text, last)
	}
}

func TestScanSSELines(t *testing.T) {
	sc := bufio.NewScanner(strings.NewReader("a\r\nb\rc\n\rd\r"))
	sc.Split(scanSSELines)
	var got []string
	for sc.Scan() {
		got = append(got, sc.Text())
	}
	if strings.Join(got, "|") != "a|b|c||d" {
		t.Fatalf("lines = %q", got)
	}
}
