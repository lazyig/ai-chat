package api

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"ai-chat/internal/db"
)

// fakeAttachments is the in-memory attachment part of fakeStore (guarded
// by fakeStore.mu).
type fakeAttachments struct {
	rows      map[string]*fakeAttachment
	refs      map[string][]string // message id -> attachment ids (position order)
	usage     int64
	deletions []db.BlobDeletion
	nextDel   int64
}

type fakeAttachment struct {
	meta    db.AttachmentMeta
	conv    string
	sha     string
	created time.Time
}

func newFakeAttachments() fakeAttachments {
	return fakeAttachments{rows: map[string]*fakeAttachment{}, refs: map[string][]string{}}
}

func (f *fakeAttachments) forMessage(id string) []db.AttachmentMeta {
	var out []db.AttachmentMeta
	for _, aid := range f.refs[id] {
		if a, ok := f.rows[aid]; ok {
			out = append(out, a.meta)
		}
	}
	return out
}

func (f *fakeAttachments) bind(conv, msg string, ids []string, maxN int, maxBytes, genMax int64) ([]db.AttachmentMeta, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if maxN > 0 && len(ids) > maxN {
		return nil, db.ErrAttachmentLimit
	}
	var total int64
	var bad []string
	for _, id := range ids {
		a, ok := f.rows[id]
		if !ok || (a.conv != "" && a.conv != conv) || (a.meta.Kind == db.AttachmentGenerated && a.conv != conv) {
			bad = append(bad, id)
			continue
		}
		if a.meta.Kind == db.AttachmentGenerated && (!strings.HasPrefix(a.meta.MimeType, "image/") || a.meta.Width == nil || (genMax > 0 && a.meta.SizeBytes > genMax)) {
			return nil, db.ErrAttachmentNotUsable
		}
		total += a.meta.SizeBytes
	}
	if bad != nil {
		return nil, &db.AttachmentGoneError{IDs: bad}
	}
	if maxBytes > 0 && total > maxBytes {
		return nil, db.ErrAttachmentLimit
	}
	for _, id := range ids {
		f.rows[id].conv = conv
	}
	f.refs[msg] = append([]string(nil), ids...)
	return f.forMessage(msg), nil
}

// mergeSettings merges a JSON object patch into stored settings.
func mergeSettings(cur, patch json.RawMessage) json.RawMessage {
	m := map[string]any{}
	_ = json.Unmarshal(cur, &m)
	if len(patch) > 0 {
		p := map[string]any{}
		_ = json.Unmarshal(patch, &p)
		for k, v := range p {
			m[k] = v
		}
	}
	b, _ := json.Marshal(m)
	return b
}

func (s *fakeStore) CreateAttachment(ctx context.Context, scope db.Scope, n db.NewAttachment) (db.AttachmentMeta, error) {
	if err := ctx.Err(); err != nil {
		return db.AttachmentMeta{}, err
	}
	if err := ownerOnly(scope, true); err != nil {
		return db.AttachmentMeta{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.createErr != nil {
		err := s.createErr
		if s.createCommits { // the row is written but the reply is lost
			s.attach.rows[uuid()] = &fakeAttachment{meta: db.AttachmentMeta{ObjectKey: n.ObjectKey, SizeBytes: n.SizeBytes, Kind: n.Kind}, created: time.Now()}
		}
		return db.AttachmentMeta{}, err
	}
	if n.ConversationID != "" {
		if _, ok := s.convs[n.ConversationID]; !ok {
			return db.AttachmentMeta{}, db.ErrNotFound
		}
	}
	m := db.AttachmentMeta{ID: uuid(), Filename: n.Filename, MimeType: n.MimeType, SizeBytes: n.SizeBytes,
		Width: n.Width, Height: n.Height, Kind: n.Kind, ObjectKey: n.ObjectKey}
	s.attach.rows[m.ID] = &fakeAttachment{meta: m, conv: n.ConversationID, sha: n.SHA256, created: time.Now()}
	return m, nil
}

func (s *fakeStore) GetAttachment(ctx context.Context, scope db.Scope, id string) (db.StoredAttachment, error) {
	if err := ctx.Err(); err != nil {
		return db.StoredAttachment{}, err
	}
	if err := ownerOnly(scope, false); err != nil {
		return db.StoredAttachment{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.attach.rows[strings.ToLower(id)]
	if !ok {
		return db.StoredAttachment{}, db.ErrNotFound
	}
	st := db.StoredAttachment{AttachmentMeta: a.meta, SHA256: a.sha}
	if a.conv != "" {
		c := a.conv
		st.ConversationID = &c
	}
	return st, nil
}

func (s *fakeStore) ReserveStorage(ctx context.Context, n, quota int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attach.usage+n > quota {
		return db.ErrQuotaExceeded
	}
	s.attach.usage += n
	return nil
}

func (s *fakeStore) ReleaseStorage(ctx context.Context, n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attach.usage = max(0, s.attach.usage-n)
	s.guardLog = append(s.guardLog, "release")
	return nil
}

func (s *fakeStore) usage() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attach.usage
}

func (s *fakeStore) RecalcStorage(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, a := range s.attach.rows {
		n += a.meta.SizeBytes
	}
	for _, d := range s.attach.deletions {
		if d.Target == db.TargetS3 {
			n += d.SizeBytes
		}
	}
	s.attach.usage = n
	return n, nil
}

func (s *fakeStore) PublishRef(ctx context.Context, id, target, account, ref, name string, expires time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.attach.rows[id]
	if !ok {
		return db.ErrNotFound
	}
	switch target {
	case db.TargetAnthropic:
		a.meta.AnthropicFileID, a.meta.AnthropicAccount, a.meta.AnthropicExpiresAt = &ref, &account, &expires
	case db.TargetGemini:
		a.meta.GeminiFileURI, a.meta.GeminiFileName, a.meta.GeminiAccount, a.meta.GeminiExpiresAt = &ref, &name, &account, &expires
	}
	return nil
}

// deleteAttachmentLocked removes a row and queues its blobs (the trigger).
func (s *fakeStore) deleteAttachmentLocked(id string) {
	a := s.attach.rows[id]
	delete(s.attach.rows, id)
	s.attach.nextDel++
	s.attach.deletions = append(s.attach.deletions, db.BlobDeletion{ID: s.attach.nextDel, Target: db.TargetS3, Ref: a.meta.ObjectKey, SizeBytes: a.meta.SizeBytes})
}

func (s *fakeStore) CollectGarbage(ctx context.Context, p db.GCParams) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	referenced := map[string]bool{}
	for mid, ids := range s.attach.refs {
		if _, ok := s.msgs[mid]; !ok {
			continue
		}
		for _, id := range ids {
			referenced[id] = true
		}
	}
	var del []string
	for id, a := range s.attach.rows {
		age := time.Since(a.created)
		switch {
		case a.conv == "" && age > p.UnboundAfter:
			del = append(del, id)
		case a.conv != "" && !referenced[id] && a.meta.Kind == db.AttachmentUpload && age > p.UploadAfter:
			del = append(del, id)
		}
	}
	sort.Strings(del)
	for _, id := range del {
		s.deleteAttachmentLocked(id)
	}
	return len(del), nil
}

func (s *fakeStore) ClaimBlobDeletions(ctx context.Context, limit int, claimFor time.Duration) ([]db.BlobDeletion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := min(limit, len(s.attach.deletions))
	out := append([]db.BlobDeletion(nil), s.attach.deletions[:n]...)
	for i := range out {
		out[i].Attempts++
	}
	return out, nil
}

func (s *fakeStore) CompleteBlobDeletion(ctx context.Context, d db.BlobDeletion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, x := range s.attach.deletions {
		if x.ID == d.ID {
			s.attach.deletions = append(s.attach.deletions[:i], s.attach.deletions[i+1:]...)
			if d.Target == db.TargetS3 {
				s.attach.usage = max(0, s.attach.usage-d.SizeBytes)
			}
			break
		}
	}
	return nil
}

func (s *fakeStore) RetryBlobDeletion(ctx context.Context, d db.BlobDeletion, cause string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retried = append(s.retried, d.ID)
	return nil
}

func (s *fakeStore) KnownObjectKeys(ctx context.Context, keys []string) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failKnown {
		return nil, errors.New("db down")
	}
	out := map[string]bool{}
	for _, a := range s.attach.rows {
		out[a.meta.ObjectKey] = true
	}
	for _, d := range s.attach.deletions {
		out[d.Ref] = true
	}
	return out, nil
}

// deleteConversationAttachments mirrors the cascade for DeleteConversation.
func (s *fakeStore) deleteConversationAttachmentsLocked(conv string) {
	var ids []string
	for id, a := range s.attach.rows {
		if a.conv == conv {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		s.deleteAttachmentLocked(id)
	}
}

func (s *fakeStore) UploadGuard(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return func() {
		s.mu.Lock()
		s.guardLog = append(s.guardLog, "unlock")
		s.mu.Unlock()
	}, nil
}

func (s *fakeStore) EnqueueS3Deletion(ctx context.Context, key string, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failKnown {
		return errors.New("db down")
	}
	s.attach.nextDel++
	s.attach.deletions = append(s.attach.deletions, db.BlobDeletion{ID: s.attach.nextDel, Target: db.TargetS3, Ref: key, SizeBytes: size})
	return nil
}

func (s *fakeStore) PublishGeneratedFile(ctx context.Context, msgID string, n db.NewAttachment) (db.AttachmentMeta, error) {
	if err := ctx.Err(); err != nil {
		return db.AttachmentMeta{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.msgs[msgID]
	if !ok || m.Status != db.StatusStreaming {
		return db.AttachmentMeta{}, db.ErrNotStreaming
	}
	a := db.AttachmentMeta{ID: uuid(), Filename: n.Filename, MimeType: n.MimeType, SizeBytes: n.SizeBytes,
		Width: n.Width, Height: n.Height, Kind: db.AttachmentGenerated, ObjectKey: n.ObjectKey}
	if n.AnthropicFileID != "" {
		a.AnthropicFileID, a.AnthropicAccount = &n.AnthropicFileID, &n.AnthropicAccount
	}
	s.attach.rows[a.ID] = &fakeAttachment{meta: a, conv: m.ConversationID, sha: n.SHA256, created: time.Now()}
	s.attach.refs[msgID] = append(s.attach.refs[msgID], a.ID)
	m.FileCount++
	s.msgs[msgID] = m
	s.publishCalls++
	if s.publishErr != nil && (s.publishErrAt == 0 || s.publishErrAt == s.publishCalls) {
		err := s.publishErr
		if !s.publishCommits {
			delete(s.attach.rows, a.ID)
			s.attach.refs[msgID] = s.attach.refs[msgID][:len(s.attach.refs[msgID])-1]
			m.FileCount--
			s.msgs[msgID] = m
		}
		return db.AttachmentMeta{}, err
	}
	return a, nil
}

func (s *fakeStore) AttachmentByObjectKey(ctx context.Context, key string) (db.AttachmentMeta, error) {
	if err := ctx.Err(); err != nil {
		return db.AttachmentMeta{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookupErr != nil {
		return db.AttachmentMeta{}, s.lookupErr
	}
	for _, a := range s.attach.rows {
		if a.meta.ObjectKey == key {
			return a.meta, nil
		}
	}
	return db.AttachmentMeta{}, db.ErrNotFound
}

func (s *fakeStore) EnqueueFileDeletion(ctx context.Context, target, ref, account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attach.nextDel++
	acct := account
	s.attach.deletions = append(s.attach.deletions, db.BlobDeletion{ID: s.attach.nextDel, Target: target, Ref: ref, Account: &acct})
	return nil
}
