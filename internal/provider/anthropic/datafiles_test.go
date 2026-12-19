package anthropic

import (
	"context"
	"testing"

	"ai-chat/internal/blob"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// Data/office files (docs 14): a text file is uploaded as text/plain and
// sent as a titled document block; with code execution, text and office
// files also go into the container (container_upload with the same file
// id), office and large text files only there (with a note naming them).
func TestDataFileBlocks(t *testing.T) {
	api := &fakeAPI{}
	p := newTestProvider(t, api)
	files := providertest.NewFiles()
	csv := files.Add("csv", "sales.csv", "text/csv", []byte("item,amount\napple,120\n"))
	big := files.Add("big", "log:2026|10.txt", "text/plain", []byte("lots of lines\n"))
	xlsx := files.Add("x", "sales.xlsx", blob.MIMEXLSX, providertest.XLSX([][]any{{"a", 1}}))
	big.Container, big.ContainerOnly = true, true
	csvC := csv
	csvC.Container = true
	xlsx.Container, xlsx.ContainerOnly = true, true

	// Code execution off: the csv is a document only.
	ch, err := p.Stream(context.Background(), provider.Request{Model: "claude-haiku-5-5", Files: files,
		Messages: []provider.Message{{Role: "user", Content: "total?", Attachments: []provider.Attachment{csv}}}})
	if err != nil {
		t.Fatal(err)
	}
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
	if u := api.uploads[0]; u.filename != "sales.csv" || u.ctype != "text/plain" {
		t.Fatalf("upload %+v", u)
	}
	content := api.bodies[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	doc := content[0].(map[string]any)
	if len(content) != 2 || doc["type"] != "document" || doc["title"] != "sales.csv" || doc["source"].(map[string]any)["file_id"] != "file_a" {
		t.Fatalf("code off blocks: %v", content)
	}

	// Code execution on.
	ch, _ = p.Stream(context.Background(), provider.Request{Model: "claude-haiku-5-5", Files: files, Tools: provider.Tools{CodeExecution: true},
		Messages: []provider.Message{{Role: "user", Content: "sum B", Attachments: []provider.Attachment{csvC, big, xlsx}}}})
	if r := providertest.Collect(ch); r.Err != nil {
		t.Fatal(r.Err)
	}
	if len(api.uploads) != 3 {
		t.Fatalf("uploads %+v", api.uploads)
	}
	if u := api.uploads[1]; u.filename != "log_2026_10.txt" || u.ctype != "text/plain" {
		t.Fatalf("sanitized upload %+v", u)
	}
	if u := api.uploads[2]; u.filename != "sales.xlsx" || u.ctype != blob.MIMEXLSX {
		t.Fatalf("xlsx upload %+v", u)
	}
	content = api.bodies[1]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	var types []string
	for _, b := range content {
		m := b.(map[string]any)
		ty := m["type"].(string)
		switch ty {
		case "document":
			ty += ":" + m["source"].(map[string]any)["file_id"].(string)
		case "container_upload":
			ty += ":" + m["file_id"].(string)
		case "text":
			ty += ":" + m["text"].(string)
		}
		types = append(types, ty)
	}
	want := []string{
		"document:file_a", "container_upload:file_a", // csv: cached id for both
		"container_upload:file_b", "text:[첨부: log:2026|10.txt — 코드 실행 환경의 입력 디렉터리에 업로드됨. 내용은 코드로 읽으세요]",
		"container_upload:file_c", "text:[첨부: sales.xlsx — 코드 실행 환경의 입력 디렉터리에 업로드됨. 내용은 코드로 읽으세요]",
		"text:sum B",
	}
	if len(types) != len(want) {
		t.Fatalf("blocks %q", types)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("block %d = %q, want %q (all %q)", i, types[i], want[i], types)
		}
	}
	tools := api.bodies[1]["tools"].([]any)
	if tools[0].(map[string]any)["type"] != "code_execution_20260521" {
		t.Fatalf("tools %v", tools)
	}

	// The code execution tool unavailable (e.g. dropped by a fallback): no
	// container_upload; a container-only text file becomes a document only
	// when the text budget had room (FallbackDocument), else a placeholder;
	// the office file is a placeholder. Placeholders are reported once.
	fits := big
	fits.FallbackDocument = true
	over := files.Add("over", "over.csv", "text/csv", []byte("a,b\n"))
	over.Container, over.ContainerOnly = true, true
	ch, _ = p.Stream(context.Background(), provider.Request{Model: "claude-haiku-5-5", Files: files,
		Messages: []provider.Message{{Role: "user", Content: "x", Attachments: []provider.Attachment{fits, over, xlsx}}}})
	r := providertest.Collect(ch)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	content = api.bodies[2]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(content) != 4 || content[0].(map[string]any)["type"] != "document" ||
		content[1].(map[string]any)["text"] != "[첨부: over.csv (text/csv) — 요청 한도를 넘어 생략됨]" ||
		content[2].(map[string]any)["text"] != "[첨부: sales.xlsx ("+blob.MIMEXLSX+") — 코드 실행을 사용할 수 없어 생략됨]" {
		t.Fatalf("no tool: %v", content)
	}
	if len(r.Notices) != 1 || r.Notices[0].Kind != provider.NoticeAttachmentsOmitted || len(r.Notices[0].Detail["items"].([]any)) != 2 {
		t.Fatalf("notices %+v", r.Notices)
	}
}

func TestDataFileCaps(t *testing.T) {
	p := New(Options{APIKey: testKey})
	c := p.Caps("claude-opus-5-5")
	if !c.Attach.Text || !c.Attach.ContainerFiles || !c.CodeExecution {
		t.Fatalf("caps %+v", c.Attach)
	}
	p.rememberToolFallback("claude-opus-5-5", toolFallback{noCode: true})
	if c := p.Caps("claude-opus-5-5"); c.Attach.ContainerFiles || !c.Attach.Text {
		t.Fatalf("after code fallback %+v", c.Attach)
	}
}
