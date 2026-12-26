package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// Generated-file saver regression tests (design 13.12).

// hangingFetch returns a body that blocks until the saver is cancelled and
// reports that cancellation on done.
func hangingFetch(png []byte, done chan<- time.Time) func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
	return func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		go func() { <-ctx.Done(); done <- time.Now() }()
		return &slowBody{r: bytes.NewReader(png), ctx: ctx, delay: time.Hour}, provider.FileMetadata{Size: int64(len(png)), Name: "x.png", MIME: "image/png"}, nil
	}
}

func waitCancelled(t *testing.T, done <-chan time.Time, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("saver still downloading 3s after %s", what)
	}
}

// After the client left, a lost lease must still cancel the saver.
func TestFileSaverClientGoneThenLeaseLost(t *testing.T) {
	store := newFakeStore()
	done := make(chan time.Time, 1)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: hangingFetch(providertest.LabelPNG("X", 2), done)}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_x"})
	_, ts, st := attachServer(t, store, Options{StaleAfter: time.Second, LeaseRenew: 20 * time.Millisecond, FinalizeTimeout: 20 * time.Second}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	id := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	cancel()
	drain(evs)
	time.Sleep(100 * time.Millisecond)
	store.expire(id)
	waitCancelled(t, done, "lease loss (client gone first)")
	waitFor(t, "objects cleaned", func() bool { return genCount(t, st) == 0 })
}

// After the client left, deleting the conversation must cancel the saver.
func TestFileSaverClientGoneThenDeleted(t *testing.T) {
	store := newFakeStore()
	done := make(chan time.Time, 1)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: hangingFetch(providertest.LabelPNG("Y", 2), done)}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_y"})
	_, ts, _ := attachServer(t, store, Options{FinalizeTimeout: 20 * time.Second}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	waitEvent(t, evs, "message")
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	cancel()
	drain(evs)
	time.Sleep(100 * time.Millisecond)
	if code := doJSON(t, "DELETE", ts.URL+"/api/conversations/"+c.ID, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete %d", code)
	}
	waitCancelled(t, done, "the conversation was deleted (client gone first)")
}

// Stop, then send again: the stopped stream's pending files are superseded
// at once instead of a 409 for up to FINALIZE_TIMEOUT.
func TestFileSaverStopThenSendSupersedesFiles(t *testing.T) {
	store := newFakeStore()
	done := make(chan time.Time, 1)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: hangingFetch(providertest.LabelPNG("Z", 2), done)}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_z"})
	_, ts, _ := attachServer(t, store, Options{FinalizeTimeout: 30 * time.Second}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	url := ts.URL + "/api/conversations/" + c.ID + "/messages"
	_, cancel, evs := startStream(t, url, map[string]any{"content": "x"})
	waitEvent(t, evs, "message")
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	cancel() // Stop
	drain(evs)
	time.Sleep(100 * time.Millisecond)
	p.run = replyWith("next")
	start := time.Now()
	code, _ := streamTurn(t, url, map[string]any{"content": "again"})
	if code != http.StatusOK || time.Since(start) > 5*time.Second {
		t.Fatalf("next send: %d after %s", code, time.Since(start))
	}
	waitCancelled(t, done, "a new turn superseded it")
}

// Shutdown cancels the savers (they clean up within the budget).
func TestFileSaverBeginShutdownCancelsSavers(t *testing.T) {
	store := newFakeStore()
	done := make(chan time.Time, 1)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: hangingFetch(providertest.LabelPNG("S", 2), done)}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_s"})
	s, ts, st := attachServer(t, store, Options{FinalizeTimeout: 30 * time.Second}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, cancel, evs := startStream(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	defer cancel()
	waitEvent(t, evs, "message")
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	s.BeginShutdown()
	waitCancelled(t, done, "BeginShutdown")
	ev := waitEvent(t, evs, "done") // the answer (code) is still saved
	if ev.data["assistant_message"].(map[string]any)["file_count"] != float64(0) || genCount(t, st) != 0 {
		t.Fatalf("after shutdown: %v", ev.data)
	}
}

// An expired generation deadline ends finalizing at once.
func TestFileSaverExpiredDeadlineEndsFinalizing(t *testing.T) {
	store := newFakeStore()
	done := make(chan time.Time, 1)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: hangingFetch(providertest.LabelPNG("D", 2), done)}
	inner := codeTurn(&provider.GeneratedFile{ProviderFile: "file_d"})
	p.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		inner(ctx, req, ch)
	}
	_, ts, _ := attachServer(t, store, Options{GenerationTimeout: 300 * time.Millisecond, FinalizeTimeout: time.Minute}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	start := time.Now()
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("finalizing outlived the generation deadline: %s", d)
	}
	waitCancelled(t, done, "the generation deadline")
}

// A download longer than its metadata is refused (it would be stored cut off).
func TestFileSaverBodyLongerThanMetadata(t *testing.T) {
	store := newFakeStore()
	body := bytes.Repeat([]byte("a,b\n"), 1250)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	p.fetch = func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		return io.NopCloser(bytes.NewReader(body)), provider.FileMetadata{Size: 100, Name: "d.csv", MIME: "text/csv"}, nil
	}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_d", Account: "acct"})
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	if evs["notice"]["kind"] != "files_failed" || evs["done"]["assistant_message"].(map[string]any)["file_count"] != float64(0) {
		t.Fatalf("truncated file stored: %v", evs)
	}
	// Cleanup and the provider-copy deletion: wait for them (deterministic
	// under a loaded -race run).
	waitFor(t, "object removed and reservation released", func() bool { return genCount(t, st) == 0 && store.usage() == 0 })
	waitFor(t, "provider copy queued", func() bool { return hasDeletion(store, db.TargetAnthropic, "file_d") })
}

func hasDeletion(store *fakeStore, target, ref string) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, d := range store.attach.deletions {
		if d.Target == target && d.Ref == ref {
			return true
		}
	}
	return false
}

// A publish that committed although its reply was lost is recovered.
func TestFileSaverLostPublishReplyRecovered(t *testing.T) {
	store := newFakeStore()
	store.publishErr, store.publishCommits = errors.New("connection reset"), true
	png := providertest.LabelPNG("L", 2)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: pngBody(png)}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_l", Account: "acct"})
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	done := evs["done"]["assistant_message"].(map[string]any)
	if evs["notice"] != nil || evs["file"] == nil || done["file_count"] != float64(1) || genCount(t, st) != 1 || store.usage() != int64(len(png)) {
		t.Fatalf("recovered publish: %v notice %v", done, evs["notice"])
	}
	// The row owns the provider copy.
	a := done["attachments"].([]any)[0].(map[string]any)
	row, _ := store.GetAttachment(context.Background(), db.OwnerScope(), a["id"].(string))
	if row.AnthropicFileID == nil || *row.AnthropicFileID != "file_l" {
		t.Fatalf("provider copy not owned: %+v", row)
	}
}

// Unknown outcome (reply and lookup both fail): a conditional deletion
// carrying no bytes is queued and the provider copy is left alone (a row may
// own it). Byte rule: the reservation is the row's usage if the publish did
// commit (freed once by the row's own deletion), else the recount drops it.
// Both orders of the conditional job and the row's deletion keep the
// counter right.
func TestFileSaverUnknownPublishAccounting(t *testing.T) {
	for _, order := range []string{"job first", "row deleted first"} {
		t.Run(order, func(t *testing.T) {
			store := newFakeStore()
			png := providertest.LabelPNG("U", 2)
			n := int64(len(png))
			// The first file stores normally (a baseline in the counter), the
			// second one's publish commits but the reply and lookup fail.
			store.publishErr, store.publishCommits, store.publishErrAt = errors.New("connection reset"), true, 2
			p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: pngBody(png)}
			p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_a", Account: "acct"}, &provider.GeneratedFile{ProviderFile: "file_u", Account: "acct"})
			s, ts, st := attachServer(t, store, Options{}, p)
			c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
			store.mu.Lock()
			store.lookupErr = errors.New("db down")
			store.mu.Unlock()
			streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
			store.mu.Lock()
			store.lookupErr = nil
			var job *db.BlobDeletion
			var uRow string
			for k := range store.attach.deletions {
				if d := store.attach.deletions[k]; d.Target == db.TargetS3 {
					job = &d
				}
			}
			for id, a := range store.attach.rows {
				if a.meta.AnthropicFileID != nil && *a.meta.AnthropicFileID == "file_u" {
					uRow = id
				}
			}
			store.mu.Unlock()
			if job == nil || job.SizeBytes != 0 || uRow == "" {
				t.Fatalf("conditional job %+v, row %q", job, uRow)
			}
			if hasDeletion(store, db.TargetAnthropic, "file_u") {
				t.Fatal("provider copy owned by the committed row was queued for deletion")
			}
			if genCount(t, st) != 2 || store.usage() != 2*n {
				t.Fatalf("objects %d usage %d", genCount(t, st), store.usage())
			}
			deleteRow := func() {
				store.mu.Lock()
				store.deleteAttachmentLocked(uRow) // e.g. the message was deleted: its trigger job carries the bytes
				store.mu.Unlock()
			}
			if order == "job first" {
				s.deleteBatch(context.Background()) // the row owns it: kept
				if genCount(t, st) != 2 || store.usage() != 2*n {
					t.Fatalf("worker removed an owned object: objects %d usage %d", genCount(t, st), store.usage())
				}
				deleteRow()
			} else {
				deleteRow()
			}
			s.deleteBatch(context.Background())
			s.deleteBatch(context.Background())
			if genCount(t, st) != 1 || store.usage() != n {
				t.Fatalf("after deletion: objects %d usage %d (want 1, %d)", genCount(t, st), store.usage(), n)
			}
		})
	}
}

// The storage lock is released only after a failed publish's reservation
// was released (a recount in between would otherwise drop it first).
func TestFileSaverGuardHeldDuringCleanup(t *testing.T) {
	store := newFakeStore()
	store.publishErr = errors.New("constraint violation") // not committed
	png := providertest.LabelPNG("G", 2)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: pngBody(png)}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_g"})
	_, ts, st := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	store.mu.Lock()
	log := strings.Join(store.guardLog, ",")
	store.mu.Unlock()
	if log != "release,unlock" || genCount(t, st) != 0 || store.usage() != 0 {
		t.Fatalf("guard order %q, objects %d, usage %d", log, genCount(t, st), store.usage())
	}
}

// A refused file (storage disabled) leaves no provider copy behind.
func TestFileSaverRefusedFileDropsProviderCopy(t *testing.T) {
	store := newFakeStore()
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}, fetch: pngBody([]byte("x"))}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_r", Account: "acct"})
	_, ts := newTestServer(t, store, Options{}, p) // attachments disabled
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	waitFor(t, "provider copy queued", func() bool { return hasDeletion(store, db.TargetAnthropic, "file_r") })
}

// A new request that is then rejected (stale) does not cancel the previous
// answer's pending files.
func TestFileSaverRejectedTurnKeepsPendingFiles(t *testing.T) {
	store := newFakeStore()
	done := make(chan time.Time, 1)
	release := make(chan struct{})
	png := providertest.LabelPNG("K", 2)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	p.fetch = func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		go func() { <-ctx.Done(); done <- time.Now() }()
		select {
		case <-release:
		case <-ctx.Done():
			return nil, provider.FileMetadata{}, ctx.Err()
		}
		return io.NopCloser(bytes.NewReader(png)), provider.FileMetadata{Size: int64(len(png)), Name: "k.png", MIME: "image/png"}, nil
	}
	p.run = codeTurn(&provider.GeneratedFile{ProviderFile: "file_k"})
	_, ts, _ := attachServer(t, store, Options{FinalizeTimeout: 30 * time.Second}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	url := ts.URL + "/api/conversations/" + c.ID + "/messages"
	_, cancel, evs := startStream(t, url, map[string]any{"content": "x"})
	id := waitEvent(t, evs, "message").data["assistant_message"].(map[string]any)["id"].(string)
	waitFor(t, "download started", func() bool { return p.fetches.Load() == 1 })
	cancel() // Stop
	drain(evs)
	time.Sleep(100 * time.Millisecond)
	var body map[string]any
	if code := doJSON(t, "POST", url, map[string]any{"content": "again", "expected_last_message_id": "00000000-0000-4000-8000-000000000000"}, &body); code != http.StatusConflict || body["code"] != CodeStale {
		t.Fatalf("stale request: %d %v (validated past the busy check?)", code, body)
	}
	select {
	case <-done:
		t.Fatal("a rejected request cancelled the previous answer's files")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	waitFor(t, "previous answer finished with its file", func() bool {
		m := store.message(id)
		return m.Status != db.StatusStreaming && m.FileCount == 1
	})
}

// Gemini bytes take the memory budget before they are accepted; a file over
// the per-file limit is refused at once.
func TestFileSaverInMemoryFilesReserveBudget(t *testing.T) {
	store := newFakeStore()
	big := bytes.Repeat([]byte{1}, 3<<20)
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	p.run = codeTurn(&provider.GeneratedFile{Name: "a.bin", Data: big}, &provider.GeneratedFile{Name: "b.bin", Data: big})
	s, ts, _ := attachServer(t, store, Options{BigBufferBytes: 4 << 20, GeneratedFileMaxBytes: 8 << 20}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	// The second 3 MiB file does not fit next to the first in a 4 MiB budget.
	if n := evs["done"]["assistant_message"].(map[string]any)["file_count"]; n != float64(1) || evs["notice"]["kind"] != "files_failed" {
		t.Fatalf("file_count %v notice %v", n, evs["notice"])
	}
	if !s.bigBuffers.TryAcquire(4 << 20) {
		t.Fatal("budget not released")
	}
	s.bigBuffers.Release(4 << 20)
	p.run = codeTurn(&provider.GeneratedFile{Name: "c.bin", Data: big})
	_, ts2, _ := attachServer(t, store, Options{GeneratedFileMaxBytes: 1 << 20}, p)
	c2 := createConv(t, ts2.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs = streamTurn(t, ts2.URL+"/api/conversations/"+c2.ID+"/messages", map[string]any{"content": "x"})
	if evs["notice"]["kind"] != "files_failed" {
		t.Fatalf("oversized in-memory file accepted: %v", evs)
	}
}

// A regenerate starts in a fresh container.
func TestFileSaverRegenerateUsesFreshContainer(t *testing.T) {
	store := newFakeStore()
	p := &reuseProvider{fileProvider: &fileProvider{scriptProvider: &scriptProvider{id: "s", run: replyWith("ok")}}}
	_, ts := newTestServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	u := store.addMessage(db.Message{ConversationID: c.ID, Role: db.RoleUser, Content: "q"})
	a := store.addMessage(db.Message{ConversationID: c.ID, ParentID: &u.ID, Role: db.RoleAssistant, Content: "a", Provider: "s", Model: "m1"})
	u2 := store.addMessage(db.Message{ConversationID: c.ID, ParentID: &a.ID, Role: db.RoleUser, Content: "q2"})
	a2 := store.addMessage(db.Message{ConversationID: c.ID, ParentID: &u2.ID, Role: db.RoleAssistant, Content: "a2", Provider: "s", Model: "m1"})
	store.mu.Lock()
	store.raw[a.ID], store.raw[a2.ID] = []byte(`container_1`), []byte(`container_2`)
	store.mu.Unlock()
	streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/regenerate", map[string]any{})
	if rq := p.request(); rq.Container != "" || !rq.FreshContainer {
		t.Fatalf("regenerate reused container %q (fresh %v)", rq.Container, rq.FreshContainer)
	}
}

// Only images within the limits can be bound ("use as attachment").
func TestFileSaverBindGeneratedChecks(t *testing.T) {
	store := newFakeStore()
	csv := []byte("a,b\n")
	p := &fileProvider{scriptProvider: &scriptProvider{id: "s"}}
	p.run = codeTurn(&provider.GeneratedFile{Name: "d.csv", MIME: "text/csv", Data: csv})
	_, ts, _ := attachServer(t, store, Options{}, p)
	c := createConv(t, ts.URL, map[string]any{"provider": "s", "model": "m1"})
	_, evs := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "x"})
	id := evs["file"]["attachment"].(map[string]any)["id"].(string)
	p.run = replyWith("ok")
	code, _ := streamTurn(t, ts.URL+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "y", "attachment_ids": []string{id}})
	if code != http.StatusBadRequest {
		t.Fatalf("binding a CSV: %d", code)
	}
}
