package openaicompat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

func TestVisionImages(t *testing.T) {
	var body map[string]any
	var chunked bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunked = r.ContentLength == -1
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(400)
			return
		}
		sseHeaders(w)
		write(w, `data: {"choices":[{"delta":{"content":"a cat"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()
	p := New(Options{Name: "local", BaseURL: ts.URL + "/v1", Models: []string{"llava:7b"}, VisionModels: []string{"llava*", "exact"}})
	if c := p.Caps("llava:7b"); !c.Images || c.PDF || c.MaxInlineBytes != 8<<20 {
		t.Fatalf("caps %+v", c)
	}
	if p.Caps("exact").Images != true || p.Caps("exactly").Images || p.Caps("qwen").Images {
		t.Fatal("vision model matching")
	}
	files := providertest.NewFiles()
	img := files.Add("img", "cat.png", "image/png", providertest.LabelPNG("CAT", 2))
	ch, err := p.Stream(context.Background(), provider.Request{Model: "llava:7b", Files: files, System: "be brief",
		Messages: []provider.Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "hello"},
			{Role: "user", Content: "what is it?", Attachments: []provider.Attachment{img}}}})
	if err != nil {
		t.Fatal(err)
	}
	r := providertest.Collect(ch)
	if r.Err != nil || r.Text != "a cat" {
		t.Fatalf("%+v", r)
	}
	// Streamed: no big buffer, so no budget is taken.
	if log := files.CallLog(); len(log) != 1 || log[0] != "open img" || !chunked {
		t.Fatalf("calls %v chunked=%v", log, chunked)
	}
	ms := body["messages"].([]any)
	if len(ms) != 4 || ms[0].(map[string]any)["content"] != "be brief" || ms[2].(map[string]any)["content"] != "hello" ||
		body["model"] != "llava:7b" || body["stream"] != true {
		t.Fatalf("body %v", body)
	}
	content := ms[3].(map[string]any)["content"].([]any)
	url := content[0].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	data, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(url, "data:image/png;base64,"))
	if !strings.HasPrefix(url, "data:image/png;base64,") || string(data) != string(files.Data["img"]) ||
		content[1].(map[string]any)["text"] != "what is it?" {
		t.Fatalf("content %v", content[1])
	}
}

func TestVisionShortFile(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(500)
	}))
	defer ts.Close()
	p := New(Options{Name: "local", BaseURL: ts.URL + "/v1", VisionModels: []string{"*"}})
	files := providertest.NewFiles()
	img := files.Add("img", "cat.png", "image/png", []byte("short"))
	img.Size = 100 // stored object shorter than recorded
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "m", Files: files,
		Messages: []provider.Message{{Role: "user", Content: "x", Attachments: []provider.Attachment{img}}}})
	r := providertest.Collect(ch)
	if provider.KindOf(r.Err) != provider.KindAttachment || !strings.Contains(r.Err.Error(), "expected 100") {
		t.Fatalf("%v", r.Err)
	}
}
