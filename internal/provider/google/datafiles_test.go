package google

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"ai-chat/internal/blob"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// Text files (docs 14): a name part, then the file as text/csv (CSV) or
// text/plain (other text types); office files are never sent.
func TestTextFileParts(t *testing.T) {
	files := providertest.NewFiles()
	csv := files.Add("csv", "sales.csv", "text/csv", []byte("item,amount\napple,120\n"))
	js := files.Add("js", "app.json", "application/json", []byte(`{"a":1}`))
	xlsx := files.Add("x", "s.xlsx", blob.MIMEXLSX, []byte("PK"))
	req := provider.Request{Model: "gemini-3.5-flash-lite", Files: files, Tools: provider.Tools{CodeExecution: true},
		Messages: []provider.Message{{Role: "user", Content: "sum", Attachments: []provider.Attachment{csv, js, xlsx}}}}

	// Agent Platform: inline.
	f := &fakeGemini{}
	p := newAgentPlatformExpress(t, f)
	ch, _ := p.Stream(context.Background(), req)
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
	parts := f.bodies[0]["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if len(parts) != 6 {
		t.Fatalf("parts %v", parts)
	}
	if parts[0].(map[string]any)["text"] != "[첨부 파일: sales.csv]" || parts[2].(map[string]any)["text"] != "[첨부 파일: app.json]" ||
		!strings.Contains(parts[4].(map[string]any)["text"].(string), "s.xlsx") || parts[5].(map[string]any)["text"] != "sum" {
		t.Fatalf("parts %v", parts)
	}
	in := parts[1].(map[string]any)["inlineData"].(map[string]any)
	data, _ := base64.StdEncoding.DecodeString(in["data"].(string))
	if in["mimeType"] != "text/csv" || string(data) != "item,amount\napple,120\n" ||
		parts[3].(map[string]any)["inlineData"].(map[string]any)["mimeType"] != "text/plain" {
		t.Fatalf("inline parts %v", parts)
	}
	if log := files.CallLog(); len(log) != 3 || log[1] != "open csv" || log[2] != "open js" {
		t.Fatalf("calls %v (the xlsx must not be read)", log)
	}

	// AI Studio: Files API with the same types.
	fastPoll(t)
	g := &fakeGemini{state: "ACTIVE", final: "ACTIVE"}
	s := studioWith(t, g)
	ch, _ = s.Stream(context.Background(), req)
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
	parts = g.bodies[0]["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if parts[1].(map[string]any)["fileData"].(map[string]any)["mimeType"] != "text/csv" ||
		parts[3].(map[string]any)["fileData"].(map[string]any)["mimeType"] != "text/plain" || g.uploads != 2 {
		t.Fatalf("file parts %v (uploads %d)", parts, g.uploads)
	}
	if c := s.Caps("gemini-3.5-flash-lite"); !c.Attach.Text || c.Attach.ContainerFiles {
		t.Fatalf("caps %+v", c.Attach)
	}
}
