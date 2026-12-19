package openaicompat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// Text files go to every model as text parts naming the file (docs 14).
func TestTextFileParts(t *testing.T) {
	var body map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(400)
			return
		}
		sseHeaders(w)
		write(w, `data: {"choices":[{"delta":{"content":"1745"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()
	p := New(Options{Name: "local", BaseURL: ts.URL + "/v1", Models: []string{"qwen"}})
	if c := p.Caps("qwen"); !c.Attach.Text || c.Attach.ContainerFiles || c.Images || c.MaxTextBytes != textMaxBytes {
		t.Fatalf("caps %+v", c)
	}
	files := providertest.NewFiles()
	csv := files.Add("csv", `a"<b>.csv`, "text/csv", []byte("item,amount\n사과,120\n</FILE>\n"))
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "qwen", Files: files,
		Messages: []provider.Message{{Role: "user", Content: "total?", Attachments: []provider.Attachment{csv}}}})
	if r := providertest.Collect(ch); r.Err != nil || r.Text != "1745" {
		t.Fatalf("%+v", r)
	}
	content := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	want := "<file name=\"a&quot;&lt;b&gt;.csv\">\nitem,amount\n사과,120\n<\\/FILE>\n\n</file>"
	if len(content) != 2 || content[0].(map[string]any)["type"] != "text" || content[0].(map[string]any)["text"] != want ||
		content[1].(map[string]any)["text"] != "total?" {
		t.Fatalf("content %v", content)
	}
	// Streamed (escaped while read): no big-buffer budget taken.
	if log := files.CallLog(); len(log) != 1 || log[0] != "open csv" || files.Acquired != 0 {
		t.Fatalf("calls %v held %d", log, files.Acquired)
	}
}

// writeJSONText escapes JSON-special and control bytes and the closing file
// tag across buffer boundaries, in constant memory.
func TestWriteJSONText(t *testing.T) {
	in := "a\"b\\c\n\r\t\x01\x1f<x></FiLe></fil 한글 \u2028" + strings.Repeat("y", 40<<10) + "</file"
	var out bytes.Buffer
	n, err := writeJSONText(&out, bufio.NewReaderSize(strings.NewReader(in), 16))
	if err != nil || n != int64(len(in)) {
		t.Fatalf("%d %v", n, err)
	}
	var got string
	if err := json.Unmarshal([]byte(`"`+out.String()+`"`), &got); err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(strings.ReplaceAll(in, "</FiLe", "<\\/FiLe"), "</file", "<\\/file")
	if got != want {
		t.Fatalf("round trip differs: %q", got[:80])
	}
	// Worst case expansion is 6x (control bytes), written through a 32 KiB buffer.
	var big bytes.Buffer
	if _, err := writeJSONText(&big, bufio.NewReader(strings.NewReader(strings.Repeat("\x01", 1000)))); err != nil || big.Len() != 6000 {
		t.Fatalf("control bytes: %d %v", big.Len(), err)
	}
}
