package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/mock"
	"ai-chat/internal/provider/providertest"
)

// newBlob starts gofakes3 and returns a store on it.
func newBlob(t *testing.T) *blob.MinIO {
	t.Helper()
	be := s3mem.New()
	if err := be.CreateBucket("att"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(gofakes3.New(be).Server())
	t.Cleanup(srv.Close)
	st, err := blob.NewMinIO(blob.Config{Endpoint: srv.URL, Bucket: "att", AccessKey: "a", SecretKey: "b"})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// attachServer is a test server with attachments enabled and the CSRF
// middleware in front (like main).
func attachServer(t *testing.T, store *fakeStore, opts Options, ps ...provider.Provider) (*Server, *httptest.Server, *blob.MinIO) {
	t.Helper()
	if opts.Blob == nil {
		opts.Blob = newBlob(t)
	}
	if len(ps) == 0 {
		ps = []provider.Provider{&mock.Provider{}}
	}
	s := New(store, provider.NewRegistry(ps...), opts)
	mux := http.NewServeMux()
	s.Register(mux)
	ts := httptest.NewServer(RequireSameOrigin(mux))
	t.Cleanup(func() { closeTestServer(s, ts) })
	return s, ts, opts.Blob.(*blob.MinIO)
}

func upload(t *testing.T, base, name, mime string, data []byte, query string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/api/attachments?name="+name+query, bytes.NewReader(data))
	req.Header.Set("Content-Type", mime)
	req.Header.Set(UploadHeader, "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestUploadAndServe(t *testing.T) {
	store := newFakeStore()
	_, ts, st := attachServer(t, store, Options{})
	img := providertest.LabelPNG("HELLO", 4)
	code, meta := upload(t, ts.URL, "a%20b.png", "image/png", img, "")
	if code != http.StatusCreated {
		t.Fatalf("upload: %d %v", code, meta)
	}
	if meta["filename"] != "a b.png" || meta["mime_type"] != "image/png" || meta["size_bytes"].(float64) != float64(len(img)) ||
		meta["width"].(float64) <= 0 || meta["height"].(float64) <= 0 {
		t.Fatalf("meta: %v", meta)
	}
	id := meta["id"].(string)
	if got := store.usage(); got != int64(len(img)) {
		t.Fatalf("storage usage = %d", got)
	}
	// The stored object is the exact body (Peek did not duplicate the head).
	row, _ := store.GetAttachment(context.Background(), db.OwnerScope(), id)
	sum := sha256.Sum256(img)
	if row.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("sha256 mismatch")
	}
	obj, err := st.Get(context.Background(), row.ObjectKey)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := io.ReadAll(obj)
	obj.Close()
	if !bytes.Equal(stored, img) || !strings.HasPrefix(row.ObjectKey, "att/") {
		t.Fatalf("stored %d bytes at %s", len(stored), row.ObjectKey)
	}

	resp, err := http.Get(ts.URL + "/api/attachments/" + id)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	h := resp.Header
	if resp.StatusCode != 200 || !bytes.Equal(body, img) {
		t.Fatalf("serve: %d %d bytes", resp.StatusCode, len(body))
	}
	for k, want := range map[string]string{
		"Content-Type":                 "image/png",
		"X-Content-Type-Options":       "nosniff",
		"Content-Security-Policy":      AttachmentCSP,
		"Cross-Origin-Resource-Policy": "same-origin",
		"Referrer-Policy":              "no-referrer",
		"Cache-Control":                "private, max-age=31536000, immutable",
		"ETag":                         `"` + row.SHA256[:16] + `"`,
	} {
		if h.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want)
		}
	}
	if !strings.HasPrefix(h.Get("Content-Disposition"), "inline") {
		t.Errorf("disposition %q", h.Get("Content-Disposition"))
	}
	resp, _ = http.Get(ts.URL + "/api/attachments/" + id + "?download=1")
	resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("download disposition %q", resp.Header.Get("Content-Disposition"))
	}
	req, _ := http.NewRequest("GET", ts.URL+"/api/attachments/"+id, nil)
	req.Header.Set("Range", "bytes=1-3")
	resp, _ = http.DefaultClient.Do(req)
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(part) != string(img[1:4]) {
		t.Fatalf("range: %d %q", resp.StatusCode, part)
	}
	req.Header.Del("Range")
	req.Header.Set("If-None-Match", h.Get("ETag"))
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional: %d", resp.StatusCode)
	}

	// A PDF is always a download.
	code, pdf := upload(t, ts.URL, "d.pdf", "application/pdf", providertest.TextPDF("x"), "")
	if code != 201 {
		t.Fatal(code)
	}
	resp, _ = http.Get(ts.URL + "/api/attachments/" + pdf["id"].(string))
	resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("pdf disposition %q", resp.Header.Get("Content-Disposition"))
	}

	// The object is lost (no backups): 410.
	_ = st.Remove(context.Background(), row.ObjectKey)
	resp, _ = http.Get(ts.URL + "/api/attachments/" + id)
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("lost object: %d", resp.StatusCode)
	}
	resp, _ = http.Get(ts.URL + "/api/attachments/00000000-0000-0000-0000-000000000000")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown id: %d", resp.StatusCode)
	}
}

// pngOfSize is a PNG header claiming w x h pixels.
func pngOfSize(t *testing.T, w, h int) []byte {
	t.Helper()
	// A real PNG with the IHDR dimensions patched and its CRC fixed
	// (DecodeConfig only reads the header but checks the chunk's CRC).
	b := providertest.LabelPNG("x", 1)
	out := append([]byte(nil), b...)
	putU32 := func(off int, v int) {
		out[off], out[off+1], out[off+2], out[off+3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
	}
	putU32(16, w)
	putU32(20, h)
	putU32(29, int(crc32.ChecksumIEEE(out[12:29]))) // IHDR: type + 13 data bytes
	return out
}

func TestUploadValidation(t *testing.T) {
	store := newFakeStore()
	s, ts, _ := attachServer(t, store, Options{Attach: AttachOptions{ImageMaxBytes: 50 << 10, QuotaBytes: 100 << 10}})
	img := providertest.LabelPNG("OK", 2)

	errCode := func(code int, body map[string]any) string {
		c, _ := body["code"].(string)
		if d, ok := body["detail"].(map[string]any); ok {
			return fmt.Sprintf("%d %s %v", code, c, d["reason"])
		}
		return fmt.Sprintf("%d %s", code, c)
	}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", bytes.Repeat([]byte{1}, 60<<10), "")); got != "413 attachment_too_large too_large" {
		t.Errorf("too large: %s", got)
	}
	if code, body := upload(t, ts.URL, "x.png", "image/png", bytes.Repeat([]byte{1}, 60<<10), ""); body["detail"].(map[string]any)["max"] != float64(50<<10) {
		t.Errorf("too large max: %d %v", code, body)
	}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", nil, "")); got != "400 bad_request empty_file" {
		t.Errorf("empty: %s", got)
	}
	if got := errCode(upload(t, ts.URL, "x.svg", "image/svg+xml", []byte("<svg/>"), "")); got != "415 unsupported_media_type" {
		t.Errorf("svg: %s", got)
	}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", []byte("%PDF-1.4 not a png"), "")); got != "415 unsupported_media_type type_mismatch" {
		t.Errorf("magic mismatch: %s", got)
	}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", pngOfSize(t, 9000, 100), "")); got != "422 bad_image image_dimensions" {
		t.Errorf("pixel limit: %s", got)
	}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", []byte("\x89PNG\r\n\x1a\nnot a header"), "")); got != "422 bad_image bad_image" {
		t.Errorf("bad header: %s", got)
	}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", img, "&conversation_id=nope")); got != "400 bad_request" {
		t.Errorf("bad conversation id: %s", got)
	}
	// Quota: 100 KiB total.
	big := append(append([]byte(nil), img...), bytes.Repeat([]byte{0}, 45<<10)...)
	for i := 0; i < 2; i++ {
		if code, body := upload(t, ts.URL, "x.png", "image/png", big, ""); code != 201 {
			t.Fatalf("fill %d: %d %v", i, code, body)
		}
	}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", big, "")); got != "507 storage_full storage_full" {
		t.Errorf("quota: %s", got)
	}
	if store.usage() != 2*int64(len(big)) {
		t.Errorf("usage after a refused upload = %d", store.usage())
	}
	// Failed uploads release their reservation.
	before := store.usage()
	upload(t, ts.URL, "x.png", "image/png", pngOfSize(t, 9000, 100), "")
	if store.usage() != before {
		t.Errorf("reservation leaked: %d -> %d", before, store.usage())
	}
	// Concurrency: both upload slots taken -> 429.
	s.uploads <- struct{}{}
	s.uploads <- struct{}{}
	if got := errCode(upload(t, ts.URL, "x.png", "image/png", img, "")); got != "429 busy" {
		t.Errorf("busy: %s", got)
	}
	busyReq, _ := http.NewRequest("POST", ts.URL+"/api/attachments?name=x.png", bytes.NewReader(img))
	busyReq.Header.Set("Content-Type", "image/png")
	busyReq.Header.Set(UploadHeader, "1")
	if res, err := http.DefaultClient.Do(busyReq); err != nil || res.StatusCode != 429 || res.Header.Get("Retry-After") != "1" {
		t.Errorf("busy Retry-After: %v %v", res, err)
	} else {
		res.Body.Close()
	}
	<-s.uploads
	<-s.uploads

	// CSRF: the upload header is required, and other JSON rules still hold.
	req, _ := http.NewRequest("POST", ts.URL+"/api/attachments?name=x.png", bytes.NewReader(img))
	req.Header.Set("Content-Type", "image/png")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("missing %s: %d", UploadHeader, resp.StatusCode)
	}
	req, _ = http.NewRequest("POST", ts.URL+"/api/conversations", bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set(UploadHeader, "1")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("upload header on another path: %d", resp.StatusCode)
	}
	req, _ = http.NewRequest("POST", ts.URL+"/api/attachments?name=x.png", bytes.NewReader(img))
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set(UploadHeader, "1")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site upload: %d", resp.StatusCode)
	}

	// No Content-Length (chunked) -> 411.
	req, _ = http.NewRequest("POST", ts.URL+"/api/attachments?name=x.png", io.MultiReader(bytes.NewReader(img)))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set(UploadHeader, "1")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusLengthRequired {
		t.Errorf("chunked: %d", resp.StatusCode)
	}
}

func TestUploadsDisabled(t *testing.T) {
	_, ts := newTestServer(t, newFakeStore(), Options{})
	if code, body := upload(t, ts.URL, "x.png", "image/png", providertest.LabelPNG("x", 1), ""); code != 503 || body["code"] != CodeAttachmentsDisabled {
		t.Fatalf("%d %v", code, body)
	}
	var m map[string]any
	doJSON(t, "GET", ts.URL+"/api/models", nil, &m)
	if m["limits"].(map[string]any)["attachments"] != false {
		t.Fatalf("limits: %v", m["limits"])
	}
}

// rawUpload sends headers declaring size bytes, then body, then (if
// stall) keeps the connection open without sending the rest.
func rawUpload(t *testing.T, base string, size int, body []byte, closeWrite bool) (int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /api/attachments?name=x.png HTTP/1.1\r\nHost: x\r\nContent-Type: image/png\r\n%s: 1\r\nContent-Length: %d\r\n\r\n", UploadHeader, size)
	_, _ = conn.Write(body)
	if closeWrite {
		_ = conn.(*net.TCPConn).CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	resp, err := http.ReadResponse(bufioReader(conn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestUploadShortAndSlowBodies(t *testing.T) {
	old := uploadBaseWait
	uploadBaseWait = 300 * time.Millisecond
	defer func() { uploadBaseWait = old }()
	store := newFakeStore()
	s, ts, _ := attachServer(t, store, Options{})
	img := providertest.LabelPNG("SHORT", 3)

	// The body ends before the declared length.
	code, body := rawUpload(t, ts.URL, len(img)+500, img, true)
	if code != 400 || !strings.Contains(body, "shorter") {
		t.Fatalf("short body: %d %s", code, body)
	}
	// A client that stops sending is cut off by the read deadline; its slot
	// and reservation are released.
	start := time.Now()
	code, body = rawUpload(t, ts.URL, len(img)+500, img, false)
	if code != 400 || time.Since(start) > 10*time.Second {
		t.Fatalf("stalled body: %d %s after %s", code, body, time.Since(start))
	}
	waitFor(t, "upload slot release", func() bool { return len(s.uploads) == 0 })
	waitFor(t, "reservation release", func() bool { return store.usage() == 0 })
	if code, _ := upload(t, ts.URL, "x.png", "image/png", img, ""); code != 201 {
		t.Fatalf("upload after a stalled one: %d", code)
	}
}

func TestSendWithAttachments(t *testing.T) {
	store := newFakeStore()
	_, ts, _ := attachServer(t, store, Options{Attach: AttachOptions{MaxPerMessage: 2}})
	c := createConv(t, ts.URL, map[string]any{"provider": "mock", "model": "mock-fast"})
	img := providertest.LabelPNG("CAT", 3)
	pdf := providertest.TextPDF("PELICAN")
	_, a1 := upload(t, ts.URL, "cat.png", "image/png", img, "")
	_, a2 := upload(t, ts.URL, "doc.pdf", "application/pdf", pdf, "&conversation_id="+c.ID)
	ids := []string{a1["id"].(string), a2["id"].(string)}

	// Attachments only, no text.
	code, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "", "attachment_ids": ids})
	if code != 200 || evs["done"] == nil {
		t.Fatalf("send: %d %v", code, evs["error"])
	}
	user := evs["message"]["user_message"].(map[string]any)
	if as := user["attachments"].([]any); len(as) != 2 || as[0].(map[string]any)["filename"] != "cat.png" {
		t.Fatalf("user attachments: %v", user["attachments"])
	}
	text := evs["done"]["assistant_message"].(map[string]any)["content"].(string)
	sum := sha256.Sum256(img)
	if !strings.Contains(text, "cat.png (image/png, "+fmt.Sprint(len(img))) || !strings.Contains(text, hex.EncodeToString(sum[:])[:16]) ||
		!strings.Contains(text, "doc.pdf") {
		t.Fatalf("provider did not read the attachments: %q", text)
	}
	var got convResponse
	doJSON(t, "GET", ts.URL+"/api/conversations/"+c.ID, nil, &got)
	if got.Conversation.Title != "파일 2개" || len(got.Messages[0].Attachments) != 2 {
		t.Fatalf("title %q, attachments %v", got.Conversation.Title, got.Messages[0].Attachments)
	}

	// Edit keeps (some of) the attachments; the old ones stay bound.
	code, evs = streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/edit",
		map[string]any{"message_id": got.Messages[0].ID, "content": "only the pdf", "attachment_ids": ids[1:]})
	if code != 200 || evs["done"] == nil {
		t.Fatalf("edit: %d %v", code, evs["error"])
	}
	if as := evs["message"]["user_message"].(map[string]any)["attachments"].([]any); len(as) != 1 {
		t.Fatalf("edited attachments: %v", as)
	}

	// Errors: unknown id, another conversation's attachment, too many, bad id.
	other := createConv(t, ts.URL, nil)
	_, foreign := upload(t, ts.URL, "f.png", "image/png", img, "&conversation_id="+other.ID)
	for _, tc := range []struct {
		ids  []string
		code int
		ec   string
	}{
		{[]string{"00000000-0000-0000-0000-000000000000"}, 409, CodeAttachmentExpired},
		{[]string{foreign["id"].(string)}, 409, CodeAttachmentExpired},
		{[]string{ids[0], ids[1], foreign["id"].(string)}, 413, CodeTooManyAttachments},
		{[]string{"x"}, 400, CodeBadRequest},
	} {
		code, eb := errorBodyOf(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x", "attachment_ids": tc.ids})
		if code != tc.code || eb.Code != tc.ec {
			t.Errorf("%v: %d %s", tc.ids, code, eb.Code)
		}
	}
	// Content is still required without attachments.
	if code, _ := errorBodyOf(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": " "}); code != 400 {
		t.Errorf("blank without attachments: %d", code)
	}
}

func TestAttachmentJobs(t *testing.T) {
	store := newFakeStore()
	s, ts, st := attachServer(t, store, Options{Attach: AttachOptions{UnboundTTL: time.Millisecond}})
	img := providertest.LabelPNG("GC", 2)
	_, draft := upload(t, ts.URL, "draft.png", "image/png", img, "")
	c := createConv(t, ts.URL, nil)
	_, sent := upload(t, ts.URL, "sent.png", "image/png", img, "&conversation_id="+c.ID)
	if code, _ := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "hi", "attachment_ids": []string{sent["id"].(string)}}); code != 200 {
		t.Fatal(code)
	}
	time.Sleep(5 * time.Millisecond)
	ctx := context.Background()
	if n := s.collectGarbage(ctx); n != 1 {
		t.Fatalf("gc deleted %d, want the unsent draft only", n)
	}
	draftRow := store.attach.deletions[0].Ref
	s.deleteBatch(ctx)
	if _, err := st.Stat(ctx, draftRow); err == nil {
		t.Fatal("draft object not deleted")
	}
	if store.usage() != int64(len(img)) {
		t.Fatalf("usage after gc = %d", store.usage())
	}
	if code, _ := http.Get(ts.URL + "/api/attachments/" + draft["id"].(string)); code.StatusCode != 404 {
		t.Fatalf("draft still served: %d", code.StatusCode)
	}
	// Deleting the conversation queues its objects; the worker deletes them.
	sentRow, _ := store.GetAttachment(ctx, db.OwnerScope(), sent["id"].(string))
	if code := doJSON(t, "DELETE", ts.URL+"/api/conversations/"+c.ID, nil, nil); code != 204 {
		t.Fatal(code)
	}
	s.deleteBatch(ctx)
	if _, err := st.Stat(ctx, sentRow.ObjectKey); err == nil {
		t.Fatal("conversation object not deleted")
	}
	if store.usage() != 0 {
		t.Fatalf("usage = %d", store.usage())
	}
}

func TestBigBufferBudget(t *testing.T) {
	s := New(newFakeStore(), provider.NewRegistry(), Options{BigBufferBytes: 16 << 20, BigBufferWait: 50 * time.Millisecond})
	release, err := s.acquireBig(context.Background(), 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.acquireBig(context.Background(), 10<<20); provider.KindOf(err) != provider.KindOverloaded {
		t.Fatalf("over budget: %v", err)
	}
	if _, err := s.acquireBig(context.Background(), 32<<20); provider.KindOf(err) != provider.KindAttachment {
		t.Fatalf("larger than the budget: %v", err)
	}
	release()
	release() // idempotent
	r2, err := s.acquireBig(context.Background(), 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	r2()
}

var _ = db.ErrNotFound

func bufioReader(r io.Reader) *bufio.Reader { return bufio.NewReader(r) }

func TestMissingAndDisabledStorage(t *testing.T) {
	store := newFakeStore()
	p := &scriptProvider{id: "s", run: replyWith("ok")}
	caps := &capsProvider{scriptProvider: p, caps: provider.Capabilities{Images: true}}
	srv, ts, st := attachServer(t, store, Options{}, caps)
	c := createConv(t, ts.URL, nil)
	img := providertest.LabelPNG("GONE", 2)
	_, a1 := upload(t, ts.URL, "gone.png", "image/png", img, "")
	if code, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "one", "attachment_ids": []string{a1["id"].(string)}}); code != 200 || evs["done"] == nil {
		t.Fatalf("first turn: %d %v", code, evs["error"])
	}
	// The object is lost: the history attachment becomes a placeholder and
	// the conversation goes on.
	row, _ := store.GetAttachment(context.Background(), db.OwnerScope(), a1["id"].(string))
	_ = st.Remove(context.Background(), row.ObjectKey)
	if _, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "two"}); evs["done"] == nil {
		t.Fatalf("turn after a lost object: %v", evs["error"])
	}
	rq := p.request()
	if len(rq.Messages[0].Attachments) != 0 || !strings.Contains(rq.Messages[0].Content, "파일을 찾을 수 없음") {
		t.Fatalf("history placeholder: %+v", rq.Messages[0])
	}
	// Regenerating the turn whose own attachment is lost fails clearly.
	c2 := createConv(t, ts.URL, nil)
	_, a2 := upload(t, ts.URL, "x.png", "image/png", img, "")
	streamTurn(t, ts.URL+"/api/conversations/"+c2.ID+"/messages", map[string]any{"content": "q", "attachment_ids": []string{a2["id"].(string)}})
	row2, _ := store.GetAttachment(context.Background(), db.OwnerScope(), a2["id"].(string))
	_ = st.Remove(context.Background(), row2.ObjectKey)
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c2.ID+"/regenerate", nil)
	if e := evs["error"]; e == nil || e["kind"] != provider.KindAttachment || !strings.Contains(e["error"].(string), "missing") {
		t.Fatalf("current turn's object missing: %v", evs)
	}

	// Storage disabled (bucket check failed): history attachments become
	// placeholders; SetBlob turns attachments back on without a restart.
	srv2 := New(store, provider.NewRegistry(caps), Options{})
	mux := http.NewServeMux()
	srv2.Register(mux)
	ts2 := httptest.NewServer(RequireSameOrigin(mux))
	defer ts2.Close()
	if _, evs := streamTurn(t, ts2.URL+"/api/conversations/"+c2.ID+"/messages", map[string]any{"content": "three"}); evs["done"] == nil {
		t.Fatalf("disabled storage: %v", evs["error"])
	}
	if rq := p.request(); !strings.Contains(rq.Messages[0].Content, "사용할 수 없음") || len(rq.Messages[0].Attachments) != 0 {
		t.Fatalf("disabled placeholder: %+v", rq.Messages[0])
	}
	if code, _ := upload(t, ts2.URL, "y.png", "image/png", img, ""); code != 503 {
		t.Fatalf("upload while disabled: %d", code)
	}
	srv2.StartAttachmentJobs(t.Context())
	srv2.SetBlob(st)
	if code, _ := upload(t, ts2.URL, "y.png", "image/png", img, ""); code != 201 {
		t.Fatalf("upload after SetBlob: %d", code)
	}
	_ = srv
}

func TestUploadJPEGWithLargeMetadata(t *testing.T) {
	_, ts, _ := attachServer(t, newFakeStore(), Options{})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1200, 900)), nil); err != nil {
		t.Fatal(err)
	}
	j := buf.Bytes()
	app := func(marker byte, n int) []byte {
		return append([]byte{0xFF, marker, byte((n + 2) >> 8), byte((n + 2) & 0xff)}, make([]byte, n)...)
	}
	out := append(append(append(append([]byte{}, j[:2]...), app(0xE1, 60000)...), app(0xE2, 8000)...), j[2:]...)
	code, meta := upload(t, ts.URL, "photo.jpg", "image/jpeg", out, "")
	if code != 201 || meta["width"].(float64) != 1200 || meta["height"].(float64) != 900 {
		t.Fatalf("%d %v", code, meta)
	}
}

func TestServeHardening(t *testing.T) {
	_, ts, _ := attachServer(t, newFakeStore(), Options{})
	// A PDF/HTML polyglot named x.html is saved as x.pdf.
	code, meta := upload(t, ts.URL, "x.html", "application/pdf", []byte("%PDF-1.4\n<html><script>alert(1)</script></html>"), "")
	if code != 201 {
		t.Fatal(code)
	}
	resp, _ := http.Get(ts.URL + "/api/attachments/" + meta["id"].(string))
	resp.Body.Close()
	if cd := resp.Header.Get("Content-Disposition"); cd != `attachment; filename=x.pdf` {
		t.Fatalf("disposition %q", cd)
	}
	if downloadName("a.jpeg", "image/jpeg") != "a.jpeg" || downloadName("noext", "image/png") != "noext.png" || downloadName("png", "image/png") != "png.png" ||
		downloadName("Makefile", "text/plain") != "Makefile" || downloadName("x.html", "text/plain") != "x.txt" {
		t.Fatal("downloadName")
	}
	// Many ranges: the whole file (200), not one S3 request per range.
	_, img := upload(t, ts.URL, "r.png", "image/png", providertest.LabelPNG("R", 3), "")
	req, _ := http.NewRequest("GET", ts.URL+"/api/attachments/"+img["id"].(string), nil)
	req.Header.Set("Range", "bytes="+strings.Repeat("0-1,", 20)+"0-1")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("multi-range: %d", resp.StatusCode)
	}
	req.Header.Set("Range", "bytes=0-1,3-4")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 206 {
		t.Fatalf("two ranges: %d", resp.StatusCode)
	}
}

func TestExpiredAttachmentIDs(t *testing.T) {
	store := newFakeStore()
	_, ts, _ := attachServer(t, store, Options{})
	c := createConv(t, ts.URL, nil)
	_, ok := upload(t, ts.URL, "ok.png", "image/png", providertest.LabelPNG("x", 1), "")
	gone := "00000000-0000-0000-0000-000000000001"
	var body struct {
		Code string   `json:"code"`
		IDs  []string `json:"attachment_ids"`
	}
	code := doJSON(t, "POST", ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x", "attachment_ids": []string{ok["id"].(string), gone}}, &body)
	if code != 409 || body.Code != CodeAttachmentExpired || len(body.IDs) != 1 || body.IDs[0] != gone {
		t.Fatalf("%d %+v", code, body)
	}
}

// flakyBlob wraps a store with injectable Remove behaviour.
type flakyBlob struct {
	blob.Store
	mu        sync.Mutex
	removeErr error
	hang      bool
}

func (f *flakyBlob) Remove(ctx context.Context, key string) error {
	f.mu.Lock()
	err, hang := f.removeErr, f.hang
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	return f.Store.Remove(ctx, key)
}

func (f *flakyBlob) set(err error, hang bool) {
	f.mu.Lock()
	f.removeErr, f.hang = err, hang
	f.mu.Unlock()
}

func objectCount(t *testing.T, st blob.Store) int {
	n := 0
	_ = st.List(context.Background(), "att/", func(blob.ObjectInfo) error { n++; return nil })
	return n
}

func TestUploadInsertFailures(t *testing.T) {
	store := newFakeStore()
	fb := &flakyBlob{Store: newBlob(t)}
	s, ts, _ := attachServerWith(t, store, fb)
	img := providertest.LabelPNG("INS", 2)
	n := int64(len(img))

	// Plain failure (no row): object removed, reservation released.
	store.createErr = errors.New("insert failed")
	if code, _ := upload(t, ts.URL, "a.png", "image/png", img, ""); code != 500 {
		t.Fatalf("code %d", code)
	}
	if objectCount(t, fb) != 0 || store.usage() != 0 {
		t.Fatalf("plain failure: objects %d usage %d", objectCount(t, fb), store.usage())
	}
	// The row was committed but the reply lost: keep object and bytes.
	store.createCommits = true
	code, body := upload(t, ts.URL, "b.png", "image/png", img, "")
	if code != 500 {
		t.Fatalf("lost reply: %d %v", code, body)
	}
	if objectCount(t, fb) != 1 || store.usage() != n {
		t.Fatalf("lost reply: objects %d usage %d rows %d body %v", objectCount(t, fb), store.usage(), len(store.attach.rows), body)
	}
	// Outcome unknown (verification fails too): keep both.
	store.createCommits, store.failKnown = false, true
	upload(t, ts.URL, "c.png", "image/png", img, "")
	if objectCount(t, fb) != 2 || store.usage() != 2*n {
		t.Fatalf("unknown outcome: objects %d usage %d", objectCount(t, fb), store.usage())
	}
	// No row and the immediate removal fails: the object is queued for
	// deletion and its bytes stay reserved until the worker deletes it.
	store.failKnown = false
	fb.set(errors.New("s3 down"), false)
	upload(t, ts.URL, "d.png", "image/png", img, "")
	if objectCount(t, fb) != 3 || store.usage() != 3*n || len(store.attach.deletions) != 1 || store.attach.deletions[0].SizeBytes != n {
		t.Fatalf("failed removal: objects %d usage %d jobs %+v", objectCount(t, fb), store.usage(), store.attach.deletions)
	}
	fb.set(nil, false)
	s.deleteBatch(context.Background())
	if objectCount(t, fb) != 2 || store.usage() != 2*n {
		t.Fatalf("after the worker: objects %d usage %d", objectCount(t, fb), store.usage())
	}
}

func TestDeletionTimeoutStillRecordsRetry(t *testing.T) {
	old := deleteTimeout
	deleteTimeout = 50 * time.Millisecond
	defer func() { deleteTimeout = old }()
	store := newFakeStore()
	fb := &flakyBlob{Store: newBlob(t)}
	s, _, _ := attachServerWith(t, store, fb)
	_ = store.EnqueueS3Deletion(context.Background(), "att/x", 1)
	fb.set(nil, true)
	s.deleteBatch(context.Background())
	if len(store.retried) != 1 {
		t.Fatalf("retry not recorded after a timed-out deletion: %v", store.retried)
	}
}

// attachServerWith is attachServer with a given object store.
func attachServerWith(t *testing.T, store *fakeStore, st blob.Store) (*Server, *httptest.Server, blob.Store) {
	t.Helper()
	s := New(store, provider.NewRegistry(&mock.Provider{}), Options{Blob: st})
	mux := http.NewServeMux()
	s.Register(mux)
	ts := httptest.NewServer(RequireSameOrigin(mux))
	t.Cleanup(func() { closeTestServer(s, ts) })
	return s, ts, st
}

func TestRecordingUploadLimits(t *testing.T) {
	s := &Server{opts: Options{Attach: AttachOptions{FileMaxBytes: 256 << 20}}}
	if s.maxBytesFor(blob.MIMEWAV) != 100<<20 || s.maxBytesFor(blob.MIMEMP4) != 256<<20 {
		t.Fatal("expected upstream audio cap and configured video cap")
	}
	s.opts.Attach.FileMaxBytes = 64 << 20
	if s.maxBytesFor(blob.MIMEWAV) != 64<<20 || s.maxBytesFor(blob.MIMEMP4) != 64<<20 {
		t.Fatal("configured lower media cap ignored")
	}
}

func TestUploadAudioVideo(t *testing.T) {
	store := newFakeStore()
	_, ts, _ := attachServer(t, store, Options{Attach: AttachOptions{FileMaxBytes: 50 << 10}})
	for _, tc := range []struct{ name, mime, body string }{
		{"audio.wav", blob.MIMEWAV, "RIFF\x00\x00\x00\x00WAVE"},
		{"video.mp4", blob.MIMEMP4, "\x00\x00\x00\x10ftypmp42\x00\x00\x00\x00"},
	} {
		status, meta := upload(t, ts.URL, tc.name, tc.mime, []byte(tc.body), "")
		if status != http.StatusCreated {
			t.Fatalf("upload %s: %d %v", tc.name, status, meta)
		}
		res, err := http.Get(ts.URL + "/api/attachments/" + meta["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(body) != tc.body || res.StatusCode != 200 ||
			!strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment;") ||
			res.Header.Get("Content-Type") != tc.mime || res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("download %s: %d %v %q %v", tc.name, res.StatusCode, res.Header, body, err)
		}
	}
	before := store.usage()
	if status, _ := upload(t, ts.URL, "bad.mp4", blob.MIMEMP4, []byte("<html>"), ""); status != 415 {
		t.Fatalf("mismatch: %d", status)
	}
	if status, _ := upload(t, ts.URL, "oversize.wav", blob.MIMEWAV, bytes.Repeat([]byte{1}, 51<<10), ""); status != 413 {
		t.Fatalf("limit: %d", status)
	}
	if store.usage() != before {
		t.Fatal("storage reservation leaked")
	}
}
