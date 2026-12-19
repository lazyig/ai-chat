package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// fakeStore is an in-memory Store. Like a real DB call, every method fails
// when given a cancelled context.
type fakeStore struct {
	// ShareStore is not faked (nil): guest paths are tested against a real
	// database (integration tests).
	ShareStore
	mu         sync.Mutex
	convs      map[string]db.Conversation
	msgs       map[string]db.Message
	replacedBy map[string]string // replaced message id -> assistant placeholder id
	progress   []string          // contents passed to SaveMessageProgress
	progParts  [][]byte          // parts passed to SaveMessageProgress
	raw        map[string][]byte // provider_raw by message id
	attach     fakeAttachments
	// Attachment fault injection.
	createErr      error // CreateAttachment fails with it
	publishErr     error // PublishGeneratedFile fails with it (publishCommits: after writing)
	publishCommits bool
	lookupErr      error // AttachmentByObjectKey fails with it
	publishErrAt   int   // >0: only that publish call (1-based) fails with publishErr
	publishCalls   int
	guardLog       []string // "release" (ReleaseStorage) / "unlock" (UploadGuard release) in order
	createCommits  bool     // ...after writing the row (lost reply)
	failKnown      bool     // KnownObjectKeys and EnqueueS3Deletion fail
	retried        []int64
	heartbeats     int
	finishErr      error // injected FinishMessage failure
	last           time.Time
	// blockWrites, when set, makes SaveMessageProgress and HeartbeatMessage
	// hang until their context ends (an unresponsive database).
	blockWrites atomic.Bool
	blocked     atomic.Int32 // writes that hung
}

func newFakeStore() *fakeStore {
	return &fakeStore{convs: map[string]db.Conversation{}, msgs: map[string]db.Message{}, replacedBy: map[string]string{},
		raw: map[string][]byte{}, attach: newFakeAttachments()}
}

// hang blocks like an unresponsive database if blockWrites is set.
func (s *fakeStore) hang(ctx context.Context) error {
	if !s.blockWrites.Load() {
		return nil
	}
	s.blocked.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ownerOnly mirrors db.Scope for the fake: a zero scope is
// db.ErrInvalidScope, a guest or link scope sees nothing (the fake holds
// owner data only), write reports a mutation (a link read scope may not
// change anything).
func ownerOnly(scope db.Scope, write bool) error {
	switch {
	case !scope.Valid():
		if db.PanicOnInvalidScope {
			panic("fakeStore: zero db.Scope")
		}
		return db.ErrInvalidScope
	case scope.IsLinkRead() && write:
		return db.ErrInvalidScope
	case !scope.IsOwner():
		return db.ErrNotFound
	}
	return nil
}

// now is wall-clock time, strictly increasing (lease checks compare to real time).
func (s *fakeStore) now() time.Time {
	t := time.Now()
	if !t.After(s.last) {
		t = s.last.Add(time.Microsecond)
	}
	s.last = t
	return t
}

func (s *fakeStore) ListConversations(ctx context.Context, scope db.Scope, limit int, after *db.ConversationCursor) ([]db.ConversationSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ownerOnly(scope, false); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	less := func(a db.Conversation, t time.Time, id string) bool { // a sorts after (t, id)
		return a.UpdatedAt.Before(t) || a.UpdatedAt.Equal(t) && a.ID < id
	}
	var out []db.Conversation
	for _, c := range s.convs {
		if after == nil || less(c, after.UpdatedAt, after.ID) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return !less(out[i], out[j].UpdatedAt, out[j].ID) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	sums := make([]db.ConversationSummary, len(out))
	for i, c := range out {
		sums[i] = db.ConversationSummary{ID: c.ID, Title: c.Title, TitleSet: c.TitleSet, Provider: c.Provider, Model: c.Model,
			CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
	}
	return sums, nil
}

func (s *fakeStore) SetAutoTitle(ctx context.Context, id, provisional, firstUserID, title string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.convs[id]
	if !ok || c.TitleSet || c.Title != provisional {
		return false, nil
	}
	firstOK := false
	for _, m := range s.listLocked(id) {
		if m.Role == db.RoleUser {
			firstOK = m.ID == firstUserID
			break
		}
	}
	if !firstOK {
		return false, nil
	}
	c.Title, c.TitleSet = title, true
	s.convs[id] = c
	return true, nil
}

func (s *fakeStore) conv(id string) db.Conversation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.convs[id]
}

func (s *fakeStore) CreateConversation(ctx context.Context, scope db.Scope, c db.Conversation) (db.Conversation, error) {
	if err := ctx.Err(); err != nil {
		return c, err
	}
	if err := ownerOnly(scope, true); err != nil {
		return c, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c.ID = uuid()
	c.TitleSet = c.Title != ""
	c.Settings = mergeSettings(nil, c.Settings)
	c.CreatedAt = s.now()
	c.UpdatedAt = c.CreatedAt
	s.convs[c.ID] = c
	return c, nil
}

func (s *fakeStore) GetConversation(ctx context.Context, scope db.Scope, id string) (db.Conversation, error) {
	if err := ctx.Err(); err != nil {
		return db.Conversation{}, err
	}
	if err := ownerOnly(scope, false); err != nil {
		return db.Conversation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.convs[id]
	if !ok {
		return c, db.ErrNotFound
	}
	return c, nil
}

func (s *fakeStore) UpdateConversation(ctx context.Context, scope db.Scope, id string, p db.ConversationPatch) (db.Conversation, error) {
	if err := ctx.Err(); err != nil {
		return db.Conversation{}, err
	}
	if err := ownerOnly(scope, true); err != nil {
		return db.Conversation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.convs[id]
	if !ok {
		return c, db.ErrNotFound
	}
	if p.Title != nil {
		c.Title = *p.Title
		c.TitleSet = true
	}
	if p.Provider != nil {
		c.Provider = *p.Provider
	}
	if p.Model != nil {
		c.Model = *p.Model
	}
	if p.SystemPrompt != nil {
		c.SystemPrompt = *p.SystemPrompt
	}
	c.Settings = mergeSettings(c.Settings, p.Settings)
	s.convs[id] = c // like the store: a PATCH does not bump updated_at
	return c, nil
}

func (s *fakeStore) DeleteConversation(ctx context.Context, scope db.Scope, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ownerOnly(scope, true); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.convs[id]; !ok {
		return db.ErrNotFound
	}
	delete(s.convs, id)
	s.deleteConversationAttachmentsLocked(id)
	for mid, m := range s.msgs {
		if m.ConversationID == id {
			delete(s.msgs, mid)
		}
	}
	return nil
}

// ListMessages returns all visible messages (test helper).
func (s *fakeStore) ListMessages(ctx context.Context, conversationID string) ([]db.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(conversationID), nil
}

func (s *fakeStore) ListMessagesPage(ctx context.Context, scope db.Scope, conversationID string, limit int, before string) ([]db.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := ownerOnly(scope, false); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ms := s.listLocked(conversationID)
	if before != "" {
		b, ok := s.msgs[before]
		if !ok || b.ConversationID != conversationID {
			return nil, false, db.ErrUnknownCursor
		}
		i := 0
		for i < len(ms) && ms[i].CreatedAt.Before(b.CreatedAt) {
			i++
		}
		ms = ms[:i]
	}
	more := len(ms) > limit
	if more {
		ms = ms[len(ms)-limit:]
	}
	for i := range ms {
		ms[i].Attachments = s.attach.forMessage(ms[i].ID)
	}
	return ms, more, nil
}

// insertLocked adds a message; caller holds s.mu.
func (s *fakeStore) insertLocked(m db.Message) db.Message {
	m.ID = uuid()
	if m.Status == "" {
		m.Status = db.StatusComplete
	}
	m.CreatedAt = s.now()
	m.UpdatedAt = m.CreatedAt
	s.msgs[m.ID] = m
	return m
}

// addMessage inserts a message directly (test setup).
func (s *fakeStore) addMessage(m db.Message) db.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.insertLocked(m)
}

func (s *fakeStore) listLocked(conversationID string) []db.Message {
	var out []db.Message
	for _, m := range s.msgs {
		if _, hidden := s.replacedBy[m.ID]; m.ConversationID == conversationID && !hidden {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *fakeStore) markStaleLocked(olderThan time.Duration, conversationID string) int64 {
	var n int64
	cutoff := time.Now().Add(-olderThan)
	for id, m := range s.msgs {
		if m.Status == db.StatusStreaming && m.UpdatedAt.Before(cutoff) && (conversationID == "" || m.ConversationID == conversationID) {
			m.Status = db.StatusInterrupted
			m.UpdatedAt = s.now()
			s.msgs[id] = m
			s.settleLocked(m)
			n++
		}
	}
	return n
}

// StartTurn mirrors db.Store.StartTurn (one mutex = one transaction).
func (s *fakeStore) StartTurn(ctx context.Context, p db.StartTurnParams) (db.Turn, error) {
	if err := ctx.Err(); err != nil {
		return db.Turn{}, err
	}
	if p.Guest != nil {
		return db.Turn{}, db.ErrInvalidScope // guest turns need the real store
	}
	if err := ownerOnly(p.Scope, true); err != nil {
		return db.Turn{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.convs[p.ConversationID]
	if !ok {
		return db.Turn{}, db.ErrNotFound
	}
	s.markStaleLocked(p.StaleAfter, conv.ID)
	msgs := s.listLocked(conv.ID)
	for _, m := range msgs {
		if m.Status == db.StatusStreaming && m.ID != p.Supersede {
			return db.Turn{}, db.ErrBusy
		}
	}
	if p.ExpectedLastMessageID != nil {
		last := ""
		if n := len(msgs); n > 0 {
			last = msgs[n-1].ID
		}
		if !strings.EqualFold(*p.ExpectedLastMessageID, last) {
			return db.Turn{}, db.ErrStale
		}
	}
	pid, model, err := p.Resolve(conv)
	if err != nil {
		return db.Turn{}, err
	}
	var t db.Turn
	lastUser := func() int {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == db.RoleUser {
				return i
			}
		}
		return -1
	}
	tooLarge := func(extra string) bool {
		if p.MaxBytes <= 0 {
			return false
		}
		total := int64(len(extra))
		for _, m := range msgs {
			total += int64(len(m.Content) + len(m.Parts))
		}
		return total > p.MaxBytes
	}
	var replaced []string
	switch p.Kind {
	case db.TurnSend, db.TurnEdit:
		if p.Kind == db.TurnEdit {
			idx := lastUser()
			if idx < 0 || msgs[idx].ID != p.EditMessageID {
				return db.Turn{}, db.ErrCannotEdit
			}
			for _, m := range msgs[idx:] {
				replaced = append(replaced, m.ID)
			}
			msgs = msgs[:idx]
		}
		if tooLarge(p.UserContent) {
			return db.Turn{}, db.ErrConversationTooLarge
		}
		firstUser := lastUser() < 0
		var parent *string
		if n := len(msgs); n > 0 {
			parent = &msgs[n-1].ID
		}
		u := s.insertLocked(db.Message{ConversationID: conv.ID, ParentID: parent, Role: db.RoleUser, Content: p.UserContent})
		prevConv := map[string]string{}
		for _, id := range p.AttachmentIDs {
			if a, ok := s.attach.rows[id]; ok {
				prevConv[id] = a.conv
			}
		}
		as, err := s.attach.bind(conv.ID, u.ID, p.AttachmentIDs, p.MaxAttachments, p.MaxAttachmentBytes, p.GeneratedMaxBytes)
		if err == nil && p.CheckAttachments != nil && len(as) > 0 {
			if err = p.CheckAttachments(conv, pid, model, as); err != nil {
				// Roll the binding back (one transaction in the real store).
				for id, c := range prevConv {
					s.attach.rows[id].conv = c
				}
				delete(s.attach.refs, u.ID)
			}
		}
		if err != nil {
			delete(s.msgs, u.ID)
			return db.Turn{}, err
		}
		u.Attachments = as
		t.User = &u
		msgs = append(msgs, u)
		title := p.ProvisionalTitle
		if title == "" {
			title = db.AttachmentsTitle(as)
		}
		if !conv.TitleSet && title != "" && (conv.Title == "" || firstUser) {
			conv.Title = title
		}
	case db.TurnRegenerate:
		for len(msgs) > 0 && msgs[len(msgs)-1].Role == db.RoleAssistant {
			replaced = append(replaced, msgs[len(msgs)-1].ID)
			msgs = msgs[:len(msgs)-1]
		}
		if len(msgs) == 0 || msgs[len(msgs)-1].Role != db.RoleUser {
			return db.Turn{}, db.ErrNothingToRegenerate
		}
		if tooLarge("") {
			return db.Turn{}, db.ErrConversationTooLarge
		}
	}
	parent := msgs[len(msgs)-1].ID
	a := s.insertLocked(db.Message{ConversationID: conv.ID, ParentID: &parent, Role: db.RoleAssistant, Provider: pid, Model: model, Status: db.StatusStreaming})
	for _, id := range replaced {
		s.replacedBy[id] = a.ID
	}
	conv.Provider, conv.Model = pid, model
	conv.Settings = mergeSettings(conv.Settings, p.Settings)
	conv.UpdatedAt = s.now()
	s.convs[conv.ID] = conv
	hist := make([]db.HistoryMessage, len(msgs))
	for i, m := range msgs {
		if m.Attachments == nil {
			m.Attachments = s.attach.forMessage(m.ID)
		}
		hist[i] = db.HistoryMessage{Message: m, ProviderRaw: s.raw[m.ID]}
	}
	t.Conversation, t.Assistant, t.History, t.Replaced = conv, a, hist, replaced
	return t, nil
}

// settleLocked mirrors db.settleReplaced.
func (s *fakeStore) settleLocked(a db.Message) bool {
	var rows []string
	for id, by := range s.replacedBy {
		if by == a.ID {
			rows = append(rows, id)
		}
	}
	if db.ReplacementSucceeded(a.Status, db.HasVisibleOutputRaw(a.Content, a.Parts, a.FileCount)) {
		for _, id := range rows {
			delete(s.replacedBy, id)
			delete(s.msgs, id)
		}
		return false
	}
	if len(rows) == 0 {
		return false
	}
	edit := false
	for _, id := range rows {
		delete(s.replacedBy, id)
		edit = edit || s.msgs[id].Role == db.RoleUser
	}
	delete(s.msgs, a.ID)
	if edit && a.ParentID != nil {
		delete(s.msgs, *a.ParentID)
	}
	return true
}

func (s *fakeStore) SaveMessageProgress(ctx context.Context, id, content string, parts []byte) (bool, error) {
	if err := s.hang(ctx); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.msgs[id]
	if !ok || m.Status != db.StatusStreaming {
		return false, nil
	}
	m.Content = content
	m.Parts = parts
	m.UpdatedAt = s.now()
	s.msgs[id] = m
	s.progress = append(s.progress, content)
	s.progParts = append(s.progParts, parts)
	return true, nil
}

func (s *fakeStore) HeartbeatMessage(ctx context.Context, id string) (bool, error) {
	if err := s.hang(ctx); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.msgs[id]
	if !ok || m.Status != db.StatusStreaming {
		return false, nil
	}
	m.UpdatedAt = s.now()
	s.msgs[id] = m
	s.heartbeats++
	return true, nil
}

func (s *fakeStore) FinishMessage(ctx context.Context, id string, f db.MessageFinal) (db.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return db.Message{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finishErr != nil {
		return db.Message{}, false, s.finishErr
	}
	m, ok := s.msgs[id]
	if !ok || m.Status != db.StatusStreaming {
		return db.Message{}, false, db.ErrNotStreaming
	}
	m.Content, m.Status, m.Error, m.ErrorKind, m.InputTokens, m.OutputTokens = f.Content, f.Status, f.Error, f.ErrorKind, f.InputTokens, f.OutputTokens
	m.Parts = f.Parts
	m.UpdatedAt = s.now()
	s.msgs[id] = m
	if f.ProviderRaw != nil {
		s.raw[id] = f.ProviderRaw
	}
	return m, s.settleLocked(m), nil
}

func (s *fakeStore) GetMessageParts(ctx context.Context, scope db.Scope, id string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ownerOnly(scope, false); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.msgs[id]
	if _, hidden := s.replacedBy[id]; !ok || hidden {
		return nil, db.ErrNotFound
	}
	return m.Parts, nil
}

func (s *fakeStore) MarkStaleStreaming(ctx context.Context, olderThan time.Duration, conversationID string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.markStaleLocked(olderThan, conversationID), nil
}

func (s *fakeStore) CountVisible(ctx context.Context, ids []string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, id := range ids {
		if _, ok := s.msgs[id]; ok {
			if _, hidden := s.replacedBy[id]; !hidden {
				n++
			}
		}
	}
	return n, nil
}

// expire ends a streaming message like another pod's sweep would
// (interrupted, then settled).
func (s *fakeStore) expire(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.msgs[id]
	m.Status = db.StatusInterrupted
	s.msgs[id] = m
	s.settleLocked(m)
}

// setMessage applies fn to a stored message (test manipulation).
func (s *fakeStore) setMessage(id string, fn func(*db.Message)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.msgs[id]
	fn(&m)
	s.msgs[id] = m
}

func (s *fakeStore) message(id string) db.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.msgs[id]
}

// scriptProvider runs a custom function to produce events.
type scriptProvider struct {
	id     string
	run    func(ctx context.Context, req provider.Request, ch chan<- provider.Event)
	mu     sync.Mutex
	lastRq provider.Request
}

func (p *scriptProvider) ID() string   { return p.id }
func (p *scriptProvider) Name() string { return p.id }
func (p *scriptProvider) Models() []provider.Model {
	return []provider.Model{{ID: "m1", Name: "M1"}}
}

func (p *scriptProvider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	p.mu.Lock()
	p.lastRq = req
	p.mu.Unlock()
	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		p.run(ctx, req, ch)
	}()
	return ch, nil
}

func (p *scriptProvider) request() provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastRq
}

// capsProvider is a scriptProvider with capabilities.
type capsProvider struct {
	*scriptProvider
	caps provider.Capabilities
}

func (p *capsProvider) Caps(string) provider.Capabilities { return p.caps }

func replyWith(text string) func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
	return func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: text}
		ch <- provider.Event{Type: provider.EventDone}
	}
}

type staticProvider struct {
	id     string
	models []provider.Model
}

func (p *staticProvider) ID() string               { return p.id }
func (p *staticProvider) Name() string             { return p.id }
func (p *staticProvider) Models() []provider.Model { return p.models }
func (p *staticProvider) Stream(context.Context, provider.Request) (<-chan provider.Event, error) {
	return nil, errors.New("static")
}

// blockingProvider emits one delta and then waits for cancellation.
func blockingProvider(cancelled chan<- struct{}) *scriptProvider {
	return &scriptProvider{id: "s", run: func(ctx context.Context, _ provider.Request, ch chan<- provider.Event) {
		select {
		case ch <- provider.Event{Type: provider.EventDelta, Text: "partial"}:
		case <-ctx.Done():
		}
		<-ctx.Done()
		if cancelled != nil {
			close(cancelled)
		}
	}}
}
