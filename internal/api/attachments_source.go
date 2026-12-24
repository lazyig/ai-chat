package api

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// missingObjects checks (HEAD, in parallel, bounded) which attachments of
// the history no longer have their object (e.g. a store without backups lost
// it): they are sent as placeholders instead of failing the conversation.
// Other errors count as present (the adapter reports them if they persist).
func (s *Server) missingObjects(ctx context.Context, hist []db.HistoryMessage) map[string]bool {
	st := s.objects()
	keys := map[string]string{}
	for _, m := range hist {
		if m.Role != db.RoleUser {
			continue // generated files are not sent upstream
		}
		for _, a := range m.Attachments {
			keys[a.ID] = a.ObjectKey
		}
	}
	missing := map[string]bool{}
	if st == nil || len(keys) == 0 {
		return missing
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for id, key := range keys {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			if _, err := st.Stat(ctx, key); errors.Is(err, blob.ErrNotFound) {
				mu.Lock()
				missing[id] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return missing
}

// fileSource implements provider.FileSource for one turn.
type fileSource struct {
	s    *Server
	mu   sync.Mutex
	atts map[string]db.AttachmentMeta
	// guest: big buffers come out of the guests' budget first.
	guest bool
}

// fileSource returns the attachment access for a turn's history, or nil
// when attachments are disabled.
func (s *Server) fileSource(hist []db.HistoryMessage) *fileSource {
	if !s.AttachmentsEnabled() {
		return nil
	}
	fs := &fileSource{s: s, atts: map[string]db.AttachmentMeta{}}
	for _, m := range hist {
		if m.Role != db.RoleUser {
			continue
		}
		for _, a := range m.Attachments {
			fs.atts[a.ID] = a
		}
	}
	return fs
}

func (f *fileSource) meta(id string) (db.AttachmentMeta, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.atts[id]
	return a, ok
}

func (f *fileSource) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	a, ok := f.meta(id)
	if !ok {
		return nil, provider.NewError(provider.KindAttachment, "", 0, "unknown attachment")
	}
	obj, err := f.s.objects().Get(ctx, a.ObjectKey)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, provider.NewError(provider.KindAttachment, "", 0, "the file "+a.Filename+" is missing from storage")
	}
	return obj, err
}

func (f *fileSource) Ref(id, target, account string) (string, time.Time) {
	a, ok := f.meta(id)
	if !ok {
		return "", time.Time{}
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	var ref, acct string
	var exp *time.Time
	switch target {
	case provider.FileTargetAnthropic:
		ref, acct, exp = deref(a.AnthropicFileID), deref(a.AnthropicAccount), a.AnthropicExpiresAt
	case provider.FileTargetGemini:
		ref, acct, exp = deref(a.GeminiFileURI), deref(a.GeminiAccount), a.GeminiExpiresAt
	case provider.FileTargetOpenAI:
		ref, acct, exp = deref(a.OpenAIFileID), deref(a.OpenAIAccount), a.OpenAIExpiresAt
	}
	if ref == "" || acct != account {
		return "", time.Time{}
	}
	var t time.Time
	if exp != nil {
		t = *exp
	}
	return ref, t
}

func (f *fileSource) PublishRef(ctx context.Context, id, target, account, ref, name string, expires time.Time) error {
	if err := f.s.store.PublishRef(ctx, id, target, account, ref, name, expires); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.atts[id]
	switch target {
	case provider.FileTargetAnthropic:
		a.AnthropicFileID, a.AnthropicAccount, a.AnthropicExpiresAt = &ref, &account, &expires
	case provider.FileTargetGemini:
		a.GeminiFileURI, a.GeminiFileName, a.GeminiAccount, a.GeminiExpiresAt = &ref, &name, &account, &expires
	case provider.FileTargetOpenAI:
		a.OpenAIFileID, a.OpenAIAccount, a.OpenAIExpiresAt = &ref, &account, &expires
	}
	f.atts[id] = a
	return nil
}

func (f *fileSource) Acquire(ctx context.Context, n int64) (func(), error) {
	if f.guest {
		return f.s.acquireGuestBig(ctx, n)
	}
	return f.s.acquireBig(ctx, n)
}

// acquireGuestBig takes n bytes of the guests' big-buffer budget, then of
// the shared one (design 3.8: the owner's part stays available).
func (s *Server) acquireGuestBig(ctx context.Context, n int64) (func(), error) {
	if n <= 0 {
		return func() {}, nil
	}
	if n > s.opts.Share.GuestBigBufferBytes {
		return nil, provider.NewError(provider.KindAttachment, "", 0, "the attachments are too large to send in one request")
	}
	wctx, cancel := context.WithTimeout(ctx, s.opts.BigBufferWait)
	err := s.guestBig.Acquire(wctx, n)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, provider.NewError(provider.KindOverloaded, "", 0, "the server is busy; try again shortly")
	}
	rel, err := s.acquireBig(ctx, n)
	if err != nil {
		s.guestBig.Release(n)
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { rel(); s.guestBig.Release(n) }) }, nil
}

// acquireBig takes n bytes of the big-buffer budget, waiting at most
// BigBufferWait (then KindOverloaded).
func (s *Server) acquireBig(ctx context.Context, n int64) (func(), error) {
	if n <= 0 {
		return func() {}, nil
	}
	if n > s.opts.BigBufferBytes {
		return nil, provider.NewError(provider.KindAttachment, "", 0, "the attachments are too large to send in one request")
	}
	wctx, cancel := context.WithTimeout(ctx, s.opts.BigBufferWait)
	defer cancel()
	if err := s.bigBuffers.Acquire(wctx, n); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, provider.NewError(provider.KindOverloaded, "", 0, "the server is busy; try again shortly")
	}
	var once sync.Once
	return func() { once.Do(func() { s.bigBuffers.Release(n) }) }, nil
}

var _ provider.FileSource = (*fileSource)(nil)
