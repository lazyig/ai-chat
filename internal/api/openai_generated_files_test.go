package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"ai-chat/internal/provider/openai"
	"ai-chat/internal/provider/providertest"
)

// A Responses annotation identifies the file, but its filename need not be
// the sandbox path used by the Markdown. The server keeps the path returned
// by the container metadata, alongside the local attachment ID.
func TestOpenAIGeneratedFileSandboxPath(t *testing.T) {
	png := providertest.LabelPNG("PLOT", 2)
	const sandboxPath = "/mnt/data/charts/report.png"
	const answer = "![chart](sandbox:/mnt/data/charts/report.png)\n\n[Download](sandbox:/mnt/data/charts/report.png)"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"list","data":[{"id":"gpt-6.3-astra","object":"model","created":0,"owned_by":"openai"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			send := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s) }
			send(`{"type":"response.output_item.done","output_index":0,"item":{"type":"code_interpreter_call","container_id":"cntr_test","code":"plot()","status":"completed"}}`)
			send(fmt.Sprintf(`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":%q}`, answer))
			send(fmt.Sprintf(`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","content":[{"type":"output_text","text":%q,"annotations":[{"type":"container_file_citation","file_id":"cfile_plot","container_id":"cntr_test","filename":"cfile_plot.png","start_index":0,"end_index":0},{"type":"container_file_citation","file_id":"cfile_plot","container_id":"cntr_test","filename":"cfile_plot.png","start_index":0,"end_index":0}]}]}}`, answer))
			send(`{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":10,"output_tokens":10}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/containers/cntr_test/files/cfile_plot":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"cfile_plot","container_id":"cntr_test","bytes":null,"path":%q,"source":"assistant"}`, sandboxPath)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/containers/cntr_test/files/cfile_plot/content":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", strconv.Itoa(len(png)))
			_, _ = w.Write(png)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer up.Close()

	p := openai.New(openai.Options{APIKey: "test", BaseURL: up.URL + "/v1"})
	store := newFakeStore()
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "openai", "model": "gpt-6.3-astra", "settings": map[string]any{"code_execution": true}})
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "plot"})
	if evs["done"] == nil {
		t.Fatalf("turn failed: %v", evs)
	}
	done := evs["done"]["assistant_message"].(map[string]any)
	if done["status"] != "complete" || done["content"] != answer || done["file_count"] != float64(1) || genCount(t, st) != 1 {
		t.Fatalf("turn: %v", done)
	}
	a := done["attachments"].([]any)[0].(map[string]any)
	id := a["id"].(string)
	if a["filename"] != "report.png" || a["mime_type"] != "image/png" {
		t.Fatalf("attachment: %v", a)
	}
	checkBinding := func(raw []byte) {
		t.Helper()
		var parts []map[string]any
		if err := json.Unmarshal(raw, &parts); err != nil {
			t.Fatal(err)
		}
		for _, part := range parts {
			if part["type"] == "file" && part["attachment_id"] == id && part["sandbox_path"] == sandboxPath {
				return
			}
		}
		t.Fatalf("missing sandbox binding: %s", raw)
	}
	raw, _ := json.Marshal(done["parts"])
	checkBinding(raw)
	var reloaded convResponse
	doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &reloaded)
	last := reloaded.Messages[len(reloaded.Messages)-1]
	checkBinding(last.Parts)
	if last.Content != answer || len(last.Attachments) != 1 || last.Attachments[0].ID != id {
		t.Fatalf("reload: %+v", last)
	}
	for _, suffix := range []string{"", "?download=1"} {
		res, err := http.Get(ts.URL + "/api/attachments/" + id + suffix)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		want := "inline"
		if suffix != "" {
			want = "attachment"
		}
		if err != nil || res.StatusCode != http.StatusOK || !bytes.Equal(b, png) ||
			!strings.HasPrefix(res.Header.Get("Content-Disposition"), want) {
			t.Fatalf("serve %s: status=%d, disposition=%s, err=%v", suffix, res.StatusCode, res.Header.Get("Content-Disposition"), err)
		}
	}
}
