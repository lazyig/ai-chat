package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// Data/office files (docs 14): upload checks, serving, turn checks and the
// history rules.

func storedBytes(t *testing.T, store *fakeStore, st blob.Store, id string) []byte {
	t.Helper()
	row, err := store.GetAttachment(context.Background(), db.OwnerScope(), id)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := st.Get(context.Background(), row.ObjectKey)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	b, _ := io.ReadAll(obj)
	return b
}

func TestUploadTextFiles(t *testing.T) {
	store := newFakeStore()
	_, ts, st := attachServer(t, store, Options{Attach: AttachOptions{TextMaxBytes: 4 << 10}})

	// UTF-8 with BOM: stored without it; the size is the stored one.
	code, meta := upload(t, ts.URL, "sales.csv", "text/csv", []byte("\xEF\xBB\xBFitem,amount\n사과,120\n"), "")
	if code != 201 || meta["mime_type"] != "text/csv" || meta["filename"] != "sales.csv" || meta["width"] != nil {
		t.Fatalf("csv: %d %v", code, meta)
	}
	id := meta["id"].(string)
	if got := storedBytes(t, store, st, id); string(got) != "item,amount\n사과,120\n" || meta["size_bytes"].(float64) != float64(len(got)) {
		t.Fatalf("stored %q (size %v)", got, meta["size_bytes"])
	}
	if store.usage() != int64(len("item,amount\n사과,120\n")) {
		t.Fatalf("usage %d", store.usage())
	}

	// UTF-16 LE with BOM: converted.
	u16 := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune("이름\t값\n")) {
		u16 = append(u16, byte(u), byte(u>>8))
	}
	code, meta = upload(t, ts.URL, "a.tsv", "text/tab-separated-values", u16, "")
	if code != 201 || string(storedBytes(t, store, st, meta["id"].(string))) != "이름\t값\n" {
		t.Fatalf("utf-16: %d %v", code, meta)
	}

	// The extension follows the declared type.
	code, meta = upload(t, ts.URL, "notes", "text/plain", []byte("hello"), "")
	if code != 201 || meta["filename"] != "notes.txt" {
		t.Fatalf("no extension: %d %v", code, meta)
	}

	// Rejected: Latin-1, CP949, NUL bytes, too large, empty after BOM.
	before := objectCount(t, st)
	for _, c := range []struct {
		name, mime string
		data       []byte
		code       int
		reason     string // detail.reason ("" = none)
	}{
		{"l1.csv", "text/csv", []byte("caf\xe9,1\n"), 415, ReasonTextEncoding},
		{"k.csv", "text/csv", []byte("\xc7\xd1\xb1\xdb,1\n"), 415, ReasonTextEncoding},
		{"nul.txt", "text/plain", []byte("abc\x00def"), 415, ReasonTextBinary},
		{"bin.py", "text/x-python", providertest.LabelPNG("X", 1), 415, ReasonTextBinary},
		{"big.txt", "text/plain", bytes.Repeat([]byte("a"), 5<<10), 413, ReasonTooLarge},
		{"bom.txt", "text/plain", []byte("\xEF\xBB\xBF"), 415, ReasonEmptyFile},
		{"x.svg", "image/svg+xml", []byte("<svg/>"), 415, ""},
		{"x.zip", "application/zip", providertest.Zip([2]string{"a", "b"}), 415, ""},
	} {
		code, out := upload(t, ts.URL, c.name, c.mime, c.data, "")
		detail, _ := out["detail"].(map[string]any)
		if code != c.code || (c.reason == "" && detail != nil) || (c.reason != "" && (detail == nil || detail["reason"] != c.reason)) {
			t.Errorf("%s: %d %v", c.name, code, out)
		}
	}
	if objectCount(t, st) != before {
		t.Fatal("a rejected text upload left an object")
	}
}

// A text file that is really HTML is stored as text and served only as a
// text/plain download (nosniff, sandbox CSP), never as HTML.
func TestDisguisedHTMLText(t *testing.T) {
	_, ts, _ := attachServer(t, newFakeStore(), Options{})
	html := "<html><body><script>alert(document.cookie)</script></body></html>"
	for _, c := range []struct{ name, mime, want string }{
		{"page.txt", "text/plain", "page.txt"},
		{"page.html", "text/html", "page.html"},
		{"page.html", "text/plain", "page.txt"}, // the extension follows the type
	} {
		code, meta := upload(t, ts.URL, c.name, c.mime, []byte(html), "")
		if code != 201 || meta["filename"] != c.want {
			t.Fatalf("%s: %d %v", c.name, code, meta)
		}
		resp, err := http.Get(ts.URL + "/api/attachments/" + meta["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		h := resp.Header
		if h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("Content-Disposition") != "attachment; filename="+c.want ||
			h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || string(body) != html {
			t.Fatalf("%s served as %v", c.name, h)
		}
		// ?download=0 or anything else never makes it inline.
		resp, _ = http.Get(ts.URL + "/api/attachments/" + meta["id"].(string) + "?download=0")
		resp.Body.Close()
		if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
			t.Fatal("text served inline")
		}
	}
}

func TestUploadOfficeFiles(t *testing.T) {
	store := newFakeStore()
	_, ts, st := attachServer(t, store, Options{Attach: AttachOptions{FileMaxBytes: 1 << 20}})
	xlsx := providertest.XLSX([][]any{{"item", "amount"}, {"apple", 120}, {"banana", 340}})
	code, meta := upload(t, ts.URL, "sales.xlsx", blob.MIMEXLSX, xlsx, "")
	if code != 201 || meta["mime_type"] != blob.MIMEXLSX || meta["filename"] != "sales.xlsx" {
		t.Fatalf("xlsx: %d %v", code, meta)
	}
	if !bytes.Equal(storedBytes(t, store, st, meta["id"].(string)), xlsx) {
		t.Fatal("xlsx stored bytes differ")
	}
	resp, _ := http.Get(ts.URL + "/api/attachments/" + meta["id"].(string))
	resp.Body.Close()
	if resp.Header.Get("Content-Type") != blob.MIMEXLSX || resp.Header.Get("Content-Disposition") != "attachment; filename=sales.xlsx" {
		t.Fatalf("served %v", resp.Header)
	}
	if code, meta := upload(t, ts.URL, "w.docx", blob.MIMEDOCX, providertest.DOCX("hi"), ""); code != 201 {
		t.Fatalf("docx: %d %v", code, meta)
	}
	if code, meta := upload(t, ts.URL, "old", blob.MIMEXLS, providertest.CFB(), ""); code != 201 || meta["filename"] != "old.xls" {
		t.Fatalf("xls: %d %v", code, meta)
	}

	before, used := objectCount(t, st), store.usage()
	ct := `<Types><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/></Types>`
	for _, c := range []struct {
		name, mime string
		data       []byte
		code       int
	}{
		// A ZIP without [Content_Types].xml.
		{"a.xlsx", blob.MIMEXLSX, providertest.Zip([2]string{"xl/workbook.xml", "<w/>"}), 415},
		// The main part named but missing.
		{"b.xlsx", blob.MIMEXLSX, providertest.Zip([2]string{"[Content_Types].xml", ct}), 415},
		// Content types inflating to 3 MiB (a bomb stops at the limit).
		{"c.xlsx", blob.MIMEXLSX, providertest.Zip([2]string{"[Content_Types].xml", strings.Repeat(" ", 3<<20) + ct}, [2]string{"xl/workbook.xml", "x"}), 415},
		// A docx declared as xlsx.
		{"d.xlsx", blob.MIMEXLSX, providertest.DOCX("x"), 415},
		// Polyglot: HTML first, a ZIP after it.
		{"e.xlsx", blob.MIMEXLSX, append([]byte("<html><script>alert(1)</script>"), providertest.XLSX(nil)...), 415},
		// Not a CFB.
		{"f.xls", blob.MIMEXLS, []byte("ID;PWXL\nC;Y1;X1;K\"a\"\nE\n"), 415},
		// A CFB declared as docx.
		{"g.docx", blob.MIMEDOCX, providertest.CFB(), 415},
		// Over ATTACH_FILE_MAX_BYTES.
		{"h.xlsx", blob.MIMEXLSX, make([]byte, 1<<20+1), 413},
		// Truncated ZIP (end record cut off).
		{"i.xlsx", blob.MIMEXLSX, xlsx[:len(xlsx)-30], 415},
	} {
		if code, out := upload(t, ts.URL, c.name, c.mime, c.data, ""); code != c.code {
			t.Errorf("%s: %d %v", c.name, code, out)
		}
	}
	// Rejected after the PUT: the object is gone and the reservation back.
	if objectCount(t, st) != before || store.usage() != used {
		t.Fatalf("objects %d→%d, usage %d→%d", before, objectCount(t, st), used, store.usage())
	}
}

// containerProvider has code execution and container files (like the
// Anthropic adapter) and records the request.
func containerProvider(caps provider.Capabilities) *capsProvider {
	return &capsProvider{scriptProvider: &scriptProvider{id: "cx", run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "ok"}
		ch <- provider.Event{Type: provider.EventDone}
	}}, caps: caps}
}

func TestOfficeFilesNeedCodeExecution(t *testing.T) {
	store := newFakeStore()
	cx := containerProvider(provider.Capabilities{CodeExecution: true, Attach: provider.AttachCaps{Text: true, ContainerFiles: true}})
	gem := &capsProvider{scriptProvider: &scriptProvider{id: "gx", run: cx.run}, caps: provider.Capabilities{CodeExecution: true, Attach: provider.AttachCaps{Text: true}}}
	_, ts, _ := attachServer(t, store, Options{}, cx, gem)
	c := createConv(t, ts.URL, map[string]any{"provider": "cx", "model": "m1"})
	_, x := upload(t, ts.URL, "sales.xlsx", blob.MIMEXLSX, providertest.XLSX([][]any{{"a", 1}}), "")
	_, csv := upload(t, ts.URL, "s.csv", "text/csv", []byte("a,b\n1,2\n"), "")
	xid, cid := x["id"].(string), csv["id"].(string)
	url := ts.URL + "/api/conversations/" + c.ID + "/messages"

	// Code execution off: refused before anything is written; the upload
	// stays unbound (can be sent again).
	code, eb := errorBodyOf(t, "POST", url, map[string]any{"content": "sum B", "attachment_ids": []string{xid, cid}})
	if code != 400 || eb.Code != CodeNeedsCodeExecution || !strings.Contains(eb.Error, "sales.xlsx") || strings.Contains(eb.Error, "s.csv") {
		t.Fatalf("code off: %d %+v", code, eb)
	}
	var got convResponse
	doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &got)
	if len(got.Messages) != 0 {
		t.Fatalf("messages written: %d", len(got.Messages))
	}
	// A model without container files (Gemini): refused even with the
	// setting on.
	code, eb = errorBodyOf(t, "POST", url, map[string]any{"content": "x", "attachment_ids": []string{xid}, "provider": "gx", "model": "m1",
		"settings": map[string]any{"code_execution": true}})
	if code != 400 || eb.Code != CodeNeedsCodeExecution || !strings.Contains(eb.Error, "이 모델에서는 이 파일을 사용할 수 없습니다") {
		t.Fatalf("no container: %d %+v", code, eb)
	}

	// The turn's settings turn code execution on: accepted, delivered into
	// the container.
	code, evs := streamTurn(t, url, map[string]any{"content": "sum B", "attachment_ids": []string{xid, cid}, "provider": "cx", "model": "m1",
		"settings": map[string]any{"code_execution": true}})
	if code != 200 || evs["done"] == nil {
		t.Fatalf("code on: %d %v", code, evs["error"])
	}
	req := cx.request()
	as := req.Messages[len(req.Messages)-1].Attachments
	if !req.Tools.CodeExecution || len(as) != 2 || as[0].Kind != provider.AttachFile || !as[0].Container || !as[0].ContainerOnly ||
		as[1].Kind != provider.AttachText || !as[1].Container || as[1].ContainerOnly {
		t.Fatalf("delivered %+v tools %+v", as, req.Tools)
	}

	// Code execution turned off later: the xlsx of the older message is a
	// placeholder; a regenerate of a message with it fails clearly.
	off := false
	doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"settings": map[string]any{"code_execution": off}}, nil)
	code, evs = streamTurn(t, url, map[string]any{"content": "and now?"})
	if code != 200 || evs["done"] == nil {
		t.Fatalf("follow-up: %d %v", code, evs["error"])
	}
	req = cx.request()
	if first := req.Messages[0]; len(first.Attachments) != 1 || first.Attachments[0].Container ||
		!strings.Contains(first.Content, "[첨부: sales.xlsx ("+blob.MIMEXLSX+") — 코드 실행이 꺼져 있어 생략됨") {
		t.Fatalf("history: %+v", first)
	}
	_, x2 := upload(t, ts.URL, "b.xlsx", blob.MIMEXLSX, providertest.XLSX(nil), "")
	streamTurn(t, url, map[string]any{"content": "x", "attachment_ids": []string{x2["id"].(string)}, "settings": map[string]any{"code_execution": true}})
	doJSON(t, "PATCH", ts.URL+"/api/conversations/"+c.ID, map[string]any{"settings": map[string]any{"code_execution": false}}, nil)
	code, evs = streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/regenerate", map[string]any{})
	if code != 200 || evs["error"] == nil || !strings.Contains(evs["error"]["error"].(string), "코드 실행을 켜야") {
		t.Fatalf("regenerate: %d %v", code, evs)
	}
}

func TestBuildHistoryDataFiles(t *testing.T) {
	att := func(id, name, mime string, size int64) db.AttachmentMeta {
		return db.AttachmentMeta{ID: id, Filename: name, MimeType: mime, SizeBytes: size}
	}
	user := func(id string, as ...db.AttachmentMeta) db.HistoryMessage {
		return db.HistoryMessage{Message: db.Message{ID: id, Role: db.RoleUser, Content: "q " + id, Attachments: as, Status: db.StatusComplete}}
	}
	asst := func(id string) db.HistoryMessage {
		return db.HistoryMessage{Message: db.Message{ID: id, Role: db.RoleAssistant, Content: "a", Status: db.StatusComplete}}
	}
	anth := provider.Capabilities{CodeExecution: true, MaxMediaBlocks: 100, Attach: provider.AttachCaps{Text: true, ContainerFiles: true}}
	gem := provider.Capabilities{CodeExecution: true, MaxMediaBlocks: 100, Attach: provider.AttachCaps{Text: true}}

	// Text budget: the oldest text documents go first; with a container
	// they stay in it (container only) instead of being dropped.
	hist := []db.HistoryMessage{
		user("u1", att("t1", "old.csv", "text/csv", 600)), asst("a1"),
		user("u2", att("t2", "mid.md", "text/markdown", 300)), asst("a2"),
		user("u3", att("t3", "new.py", "text/x-python", 500)),
	}
	out, _, err := BuildHistory(hist, gem, HistoryOptions{TextBudget: 1000})
	if err != nil || len(out[0].Attachments) != 0 || !strings.Contains(out[0].Content, "[첨부: old.csv (text/csv) — 요청 한도를 넘어 생략됨]") ||
		len(out[2].Attachments) != 1 || len(out[4].Attachments) != 1 {
		t.Fatalf("gemini budget: %v %+v", err, out)
	}
	out, _, err = BuildHistory(hist, anth, HistoryOptions{TextBudget: 1000, CodeExecution: true})
	if err != nil || len(out[0].Attachments) != 1 || !out[0].Attachments[0].ContainerOnly || out[2].Attachments[0].ContainerOnly || out[4].Attachments[0].ContainerOnly {
		t.Fatalf("anthropic budget: %v %+v", err, out)
	}
	// Moved out by the budget: no room as a document if the tool is dropped.
	if out[0].Attachments[0].FallbackDocument {
		t.Fatal("budget-moved text may fall back to a document")
	}
	// Large text with a container: container only from the start; without
	// code execution, a document.
	big := []db.HistoryMessage{user("u1", att("t1", "big.csv", "text/csv", 400<<10))}
	out, _, _ = BuildHistory(big, anth, HistoryOptions{CodeExecution: true, TextContextMax: 256 << 10, TextBudget: 3 << 20})
	if a := out[0].Attachments[0]; !a.Container || !a.ContainerOnly || !a.FallbackDocument {
		t.Fatalf("big csv: %+v", a)
	}
	out, _, _ = BuildHistory(big, anth, HistoryOptions{TextContextMax: 256 << 10, TextBudget: 3 << 20})
	if a := out[0].Attachments[0]; a.Container || a.ContainerOnly || a.Kind != provider.AttachText {
		t.Fatalf("big csv without code: %+v", a)
	}
	// This turn's text alone over the budget: an error (Gemini), container
	// only (Anthropic).
	cur := []db.HistoryMessage{user("u1", att("t1", "a.csv", "text/csv", 2000))}
	if _, _, err := BuildHistory(cur, gem, HistoryOptions{TextBudget: 1000}); provider.KindOf(err) != provider.KindAttachment {
		t.Fatalf("over budget: %v", err)
	}
	if out, _, err := BuildHistory(cur, anth, HistoryOptions{TextBudget: 1000, CodeExecution: true}); err != nil || !out[0].Attachments[0].ContainerOnly {
		t.Fatalf("over budget with container: %v", err)
	}
	// A model's own text cap (openai-compat) lowers the server budget.
	if _, _, err := BuildHistory(cur, provider.Capabilities{MaxTextBytes: 1500, Attach: provider.AttachCaps{Text: true}}, HistoryOptions{TextBudget: 1 << 20}); err == nil {
		t.Fatal("MaxTextBytes ignored")
	}
	// Office files: placeholder in history, error in this turn; Gemini
	// never gets them.
	x := att("x1", "s.xlsx", blob.MIMEXLSX, 100)
	h2 := []db.HistoryMessage{user("u1", x), asst("a1"), user("u2")}
	out, omitted, err := BuildHistory(h2, gem, HistoryOptions{CodeExecution: true})
	if err != nil || len(out[0].Attachments) != 0 || !strings.Contains(out[0].Content, "코드 실행 환경에 올릴 수 없어") || len(omitted) != 0 {
		t.Fatalf("gemini office: %v %+v", err, out)
	}
	out, _, err = BuildHistory(h2, anth, HistoryOptions{CodeExecution: true})
	if err != nil || len(out[0].Attachments) != 1 || !out[0].Attachments[0].ContainerOnly {
		t.Fatalf("anthropic office: %v %+v", err, out)
	}
	_, omitted, err = BuildHistory([]db.HistoryMessage{user("u1", x)}, anth, HistoryOptions{})
	if provider.KindOf(err) != provider.KindAttachment || len(omitted) != 1 || omitted[0].Reason != "needs_code_execution" {
		t.Fatalf("current office without code: %v %v", err, omitted)
	}
	// Images do not count against the text budget, text not against the
	// image byte budget of a vision model... (it does count inline bytes).
	mixed := []db.HistoryMessage{user("u1", att("i1", "a.png", "image/png", 5000), att("t1", "b.txt", "text/plain", 100))}
	out, _, err = BuildHistory(mixed, provider.Capabilities{Images: true, Attach: provider.AttachCaps{Text: true}}, HistoryOptions{TextBudget: 1000})
	if err != nil || len(out[0].Attachments) != 2 {
		t.Fatalf("mixed: %v %+v", err, out)
	}
}

// Count pruning inside a merged message (a failed answer in between) keeps
// the protection flags aligned: this turn's container-only text gets the
// fallback room before an older one.
func TestFitAttachmentsMergedPruning(t *testing.T) {
	att := func(id, name, mime string, size int64) db.AttachmentMeta {
		return db.AttachmentMeta{ID: id, Filename: name, MimeType: mime, SizeBytes: size}
	}
	hist := []db.HistoryMessage{
		{Message: db.Message{ID: "u1", Role: db.RoleUser, Content: "old", Status: db.StatusComplete,
			Attachments: []db.AttachmentMeta{att("o1", "a.png", "image/png", 10), att("o2", "old.csv", "text/csv", 600)}}},
		{Message: db.Message{ID: "a1", Role: db.RoleAssistant, Status: db.StatusError, Error: "boom"}},
		{Message: db.Message{ID: "u2", Role: db.RoleUser, Content: "new", Status: db.StatusComplete,
			Attachments: []db.AttachmentMeta{att("t1", "new.csv", "text/csv", 600)}}},
	}
	caps := provider.Capabilities{Images: true, CodeExecution: true, MaxMediaBlocks: 2, Attach: provider.AttachCaps{Text: true, ContainerFiles: true}}
	out, _, err := BuildHistory(hist, caps, HistoryOptions{CodeExecution: true, TextBudget: 1000, TextContextMax: 100})
	if err != nil || len(out) != 1 {
		t.Fatalf("%v %+v", err, out)
	}
	as := out[0].Attachments
	if len(as) != 2 || as[0].ID != "o2" || as[1].ID != "t1" || !strings.Contains(out[0].Content, "a.png") {
		t.Fatalf("pruned %+v", out[0])
	}
	if !as[1].FallbackDocument || as[0].FallbackDocument {
		t.Fatalf("fallback room went to the older file: %+v", as)
	}
}
