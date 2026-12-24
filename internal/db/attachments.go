package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Attachments (docs/multimodal-design.md 3.2, 3.3).
//
// Lock convention: every transaction that touches attachment rows first
// locks them with SELECT ... ORDER BY id FOR UPDATE and re-checks its
// conditions (binding in StartTurn, publishing generated files, GC).
// message_attachments rows of hidden (replaced_at) messages stay, so the GC
// never deletes an attachment a restorable message still references.

// Attachment kinds.
const (
	AttachmentUpload    = "upload"
	AttachmentGenerated = "generated"
)

// Blob deletion targets.
const (
	TargetS3        = "s3"
	TargetAnthropic = "anthropic"
	TargetGemini    = "gemini"
	TargetOpenAI    = "openai"
)

var (
	// ErrQuotaExceeded is returned by ReserveStorage when the storage quota
	// would be exceeded.
	ErrQuotaExceeded = errors.New("attachment storage is full")
)

// AttachmentMeta is the client-visible description of an attachment plus
// the provider file cache (never sent to the client).
type AttachmentMeta struct {
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	MimeType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	Width     *int   `json:"width"`
	Height    *int   `json:"height"`

	Kind               string     `json:"-"`
	ObjectKey          string     `json:"-"`
	AnthropicFileID    *string    `json:"-"`
	AnthropicAccount   *string    `json:"-"`
	AnthropicExpiresAt *time.Time `json:"-"`
	GeminiFileName     *string    `json:"-"`
	GeminiFileURI      *string    `json:"-"`
	GeminiAccount      *string    `json:"-"`
	GeminiExpiresAt    *time.Time `json:"-"`
	OpenAIFileID       *string    `json:"-"`
	OpenAIAccount      *string    `json:"-"`
	OpenAIExpiresAt    *time.Time `json:"-"`
}

const attachCols = `a.id::text, a.kind, a.object_key, a.filename, a.mime_type, a.size_bytes, a.width, a.height,
	a.anthropic_file_id, a.anthropic_account, a.anthropic_expires_at,
	a.gemini_file_name, a.gemini_file_uri, a.gemini_account, a.gemini_expires_at,
	a.openai_file_id, a.openai_account, a.openai_expires_at`

func scanAttachment(r pgx.Row, extra ...any) (AttachmentMeta, error) {
	var a AttachmentMeta
	dst := append(extra, &a.ID, &a.Kind, &a.ObjectKey, &a.Filename, &a.MimeType, &a.SizeBytes, &a.Width, &a.Height,
		&a.AnthropicFileID, &a.AnthropicAccount, &a.AnthropicExpiresAt,
		&a.GeminiFileName, &a.GeminiFileURI, &a.GeminiAccount, &a.GeminiExpiresAt,
		&a.OpenAIFileID, &a.OpenAIAccount, &a.OpenAIExpiresAt)
	err := r.Scan(dst...)
	return a, err
}

// AttachmentGoneError is ErrAttachmentGone naming the attachments that
// cannot be bound.
type AttachmentGoneError struct{ IDs []string }

func (e *AttachmentGoneError) Error() string        { return ErrAttachmentGone.Error() }
func (e *AttachmentGoneError) Is(target error) bool { return target == ErrAttachmentGone }

// NewAttachment is an uploaded (or generated) object to record.
type NewAttachment struct {
	ConversationID string // "" = unbound draft
	Kind           string
	ObjectKey      string
	MimeType       string
	Filename       string
	SizeBytes      int64
	SHA256         string
	Width, Height  *int
	// AnthropicFileID / AnthropicAccount (generated files): the provider's
	// copy the file was downloaded from; it is deleted with the attachment
	// (trigger) or once no stored answer re-sends it (releaseProviderCopies).
	AnthropicFileID, AnthropicAccount string
}

// CreateAttachment inserts an attachment row of the scope. The storage it
// uses must have been reserved (ReserveStorage); the reservation becomes
// the usage. With a conversation, the row's scope is derived from the
// conversation in the same statement (INSERT ... SELECT; ErrNotFound when
// the conversation is outside the scope); a draft takes the scope's.
func (s *Store) CreateAttachment(ctx context.Context, scope Scope, n NewAttachment) (AttachmentMeta, error) {
	var row pgx.Row
	if n.ConversationID != "" {
		cond, args, err := scope.sqlCond("c", 10, true)
		if err != nil {
			return AttachmentMeta{}, err
		}
		row = s.pool.QueryRow(ctx, `INSERT INTO attachments AS a
			(conversation_id, link_id, guest_session_id, kind, object_key, mime_type, filename, size_bytes, sha256, width, height)
			SELECT c.id, c.link_id, c.guest_session_id, $2, $3, $4, $5, $6, $7, $8, $9 FROM conversations c WHERE c.id = $1 AND `+cond+`
			RETURNING `+attachCols,
			append([]any{n.ConversationID, n.Kind, n.ObjectKey, n.MimeType, n.Filename, n.SizeBytes, n.SHA256, n.Width, n.Height}, args...)...)
	} else {
		if err := scope.valid(true); err != nil {
			return AttachmentMeta{}, err
		}
		row = s.pool.QueryRow(ctx, `INSERT INTO attachments AS a
			(conversation_id, link_id, guest_session_id, kind, object_key, mime_type, filename, size_bytes, sha256, width, height)
			VALUES (NULL, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+attachCols,
			scope.linkArg(), scope.sessionArg(), n.Kind, n.ObjectKey, n.MimeType, n.Filename, n.SizeBytes, n.SHA256, n.Width, n.Height)
	}
	a, err := scanAttachment(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" { // conversation deleted meanwhile
			return AttachmentMeta{}, ErrNotFound
		}
		return AttachmentMeta{}, notFound(err)
	}
	return a, nil
}

// StoredAttachment is an attachment row as needed for serving it.
type StoredAttachment struct {
	AttachmentMeta
	SHA256         string
	ConversationID *string
}

// GetAttachment returns one attachment of the scope: a bound one whose
// conversation is in the scope, or a draft of the scope (ErrNotFound
// otherwise).
func (s *Store) GetAttachment(ctx context.Context, scope Scope, id string) (StoredAttachment, error) {
	ccond, args, err := scope.sqlCond("c", 2, false)
	if err != nil {
		return StoredAttachment{}, err
	}
	acond, aargs, _ := scope.sqlCond("a", 2+len(args), false)
	args = append(args, aargs...)
	var st StoredAttachment
	a, err := scanAttachment(s.pool.QueryRow(ctx, "SELECT a.sha256, a.conversation_id::text, "+attachCols+
		` FROM attachments a WHERE a.id = $1 AND (
			(a.conversation_id IS NOT NULL AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = a.conversation_id AND `+ccond+`))
			OR (a.conversation_id IS NULL AND `+acond+`))`, append([]any{id}, args...)...), &st.SHA256, &st.ConversationID)
	if err != nil {
		return StoredAttachment{}, notFound(err)
	}
	st.AttachmentMeta = a
	return st, nil
}

// ReserveStorage adds n bytes to the storage counter if the total stays
// within quota (ErrQuotaExceeded otherwise). Undo with ReleaseStorage when
// the object is not kept; deleted objects are subtracted by the deletion
// worker.
func (s *Store) ReserveStorage(ctx context.Context, n, quota int64) error {
	tag, err := s.pool.Exec(ctx, "UPDATE storage_usage SET bytes = bytes + $1 WHERE id = 1 AND bytes + $1 <= $2", n, quota)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrQuotaExceeded
	}
	return nil
}

// ReleaseStorage subtracts n bytes from the storage counter (not below 0).
func (s *Store) ReleaseStorage(ctx context.Context, n int64) error {
	_, err := s.pool.Exec(ctx, "UPDATE storage_usage SET bytes = greatest(0, bytes - $1) WHERE id = 1", n)
	return err
}

// StorageUsed returns the storage counter.
func (s *Store) StorageUsed(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, "SELECT bytes FROM storage_usage WHERE id = 1").Scan(&n)
	return n, err
}

// storageLockKey is the advisory lock between uploads (shared: their
// reservation is not in a row yet) and RecalcStorage (exclusive).
const storageLockKey int64 = 0x61692d7374 // "ai-st"

// ErrStorageBusy is returned by RecalcStorage while an upload runs.
var ErrStorageBusy = errors.New("an upload is in progress")

// UploadGuard takes the shared storage lock for one upload (on its own
// pooled connection, across all instances) and returns its release.
func (s *Store) UploadGuard(ctx context.Context) (func(), error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock_shared($1)", storageLockKey); err != nil {
		conn.Release()
		return nil, err
	}
	return func() {
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, "SELECT pg_advisory_unlock_shared($1)", storageLockKey); err != nil {
			// The session lock could stay held: drop the connection.
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, nil
}

// RecalcStorage recomputes the storage counters from the attachment rows
// and the queued S3 deletions (fixes reservations leaked by crashes): the
// global one, every link's attach_bytes and the guests' total. It takes
// the storage lock exclusively and returns ErrStorageBusy while any upload
// (on any instance) holds a reservation not yet recorded in a row. Lock
// order: L1(x) -> L6 (links, id order) -> L8a -> L8b.
func (s *Store) RecalcStorage(ctx context.Context) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var got bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", storageLockKey).Scan(&got); err != nil {
			return err
		}
		if !got {
			return ErrStorageBusy
		}
		if _, err := tx.Exec(ctx, `WITH l AS (SELECT id FROM share_links ORDER BY id FOR NO KEY UPDATE)
			UPDATE share_links sl SET attach_bytes =
				(SELECT coalesce(sum(size_bytes), 0) FROM attachments WHERE link_id = sl.id) +
				(SELECT coalesce(sum(size_bytes), 0) FROM blob_deletions WHERE target = 's3' AND share_link_id = sl.id)
			FROM l WHERE sl.id = l.id`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE share_storage_usage SET bytes =
			(SELECT coalesce(sum(size_bytes), 0) FROM attachments WHERE guest_session_id IS NOT NULL) +
			(SELECT coalesce(sum(size_bytes), 0) FROM blob_deletions WHERE target = 's3' AND guest)
			WHERE id = 1`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT bytes FROM storage_usage WHERE id = 1 FOR UPDATE"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `UPDATE storage_usage SET bytes =
			(SELECT coalesce(sum(size_bytes), 0) FROM attachments) +
			(SELECT coalesce(sum(size_bytes), 0) FROM blob_deletions WHERE target = 's3')
			WHERE id = 1 RETURNING bytes`).Scan(&n)
	})
	return n, err
}

// bindAttachments binds ids (in this order) to user message msgID of
// conversation convID, under the attachment lock convention. See
// StartTurnParams.AttachmentIDs. A draft is bound only within the
// conversation's own scope (session = the conversation's guest session,
// nil for the owner): the condition is part of the locking SELECT, which
// READ COMMITTED re-evaluates on the newest row version, and of the UPDATE
// (design 5.3, atomic draft binding). Nobody can bind another scope's
// draft, the owner included.
func bindAttachments(ctx context.Context, tx pgx.Tx, convID string, session *string, msgID string, ids []string, maxN int, maxBytes, genMaxBytes int64) ([]AttachmentMeta, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var order []string
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.ToLower(strings.TrimSpace(id))
		if !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	if maxN > 0 && len(order) > maxN {
		return nil, ErrAttachmentLimit
	}
	sorted := slices.Sorted(slices.Values(order))
	gone := func(ids []string) error { return &AttachmentGoneError{IDs: ids} }
	var sess any
	if session != nil {
		sess = *session
	}
	rows, err := tx.Query(ctx, `SELECT id::text, conversation_id::text, kind, size_bytes, mime_type, width IS NOT NULL AND height IS NOT NULL FROM attachments
		WHERE id = ANY($1::uuid[]) AND (conversation_id = $2 OR (conversation_id IS NULL AND guest_session_id IS NOT DISTINCT FROM $3::uuid))
		ORDER BY id FOR UPDATE`, sorted, convID, sess)
	if err != nil {
		if errors.Is(notFound(err), ErrNotFound) {
			return nil, gone(order)
		}
		return nil, err
	}
	type row struct {
		id, kind, mime string
		conv           *string
		size           int64
		sized          bool
	}
	locked, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.id, &x.conv, &x.kind, &x.size, &x.mime, &x.sized)
		return x, err
	})
	if err != nil {
		if errors.Is(notFound(err), ErrNotFound) {
			return nil, gone(order)
		}
		return nil, err
	}
	var total int64
	ok := map[string]bool{}
	for _, x := range locked {
		mine := x.conv != nil && *x.conv == convID
		if (x.conv != nil && !mine) || (x.kind == AttachmentGenerated && !mine) {
			continue
		}
		if x.kind == AttachmentGenerated && (!rasterImage(x.mime) || !x.sized || (genMaxBytes > 0 && x.size > genMaxBytes)) {
			return nil, ErrAttachmentNotUsable
		}
		ok[x.id] = true
		total += x.size
	}
	if len(ok) != len(order) {
		var bad []string
		for _, id := range order {
			if !ok[id] {
				bad = append(bad, id)
			}
		}
		return nil, gone(bad)
	}
	if maxBytes > 0 && total > maxBytes {
		return nil, ErrAttachmentLimit
	}
	var unbound []string
	for _, x := range locked {
		if x.conv == nil {
			unbound = append(unbound, x.id)
		}
	}
	if len(unbound) > 0 {
		tag, err := tx.Exec(ctx, `UPDATE attachments SET conversation_id = $2
			WHERE id = ANY($1::uuid[]) AND conversation_id IS NULL AND guest_session_id IS NOT DISTINCT FROM $3::uuid`,
			unbound, convID, sess)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() != int64(len(unbound)) {
			return nil, gone(unbound)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO message_attachments (message_id, attachment_id, position)
		SELECT $1, t.a, t.o - 1 FROM unnest($2::uuid[]) WITH ORDINALITY AS t(a, o)`, msgID, order); err != nil {
		return nil, err
	}
	byID, err := attachmentsByMessage(ctx, tx, []string{msgID})
	if err != nil {
		return nil, err
	}
	return byID[msgID], nil
}

// rasterImage reports the image types attachments accept (blob.IsImage).
func rasterImage(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	}
	return false
}

// attachmentsByMessage loads the attachments of the given messages, in
// position order.
func attachmentsByMessage(ctx context.Context, q querier, msgIDs []string) (map[string][]AttachmentMeta, error) {
	out := map[string][]AttachmentMeta{}
	if len(msgIDs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, "SELECT ma.message_id::text, "+attachCols+` FROM message_attachments ma
		JOIN attachments a ON a.id = ma.attachment_id
		WHERE ma.message_id = ANY($1::uuid[]) ORDER BY ma.message_id, ma.position`, msgIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var mid string
		a, err := scanAttachment(rows, &mid)
		if err != nil {
			return nil, err
		}
		out[mid] = append(out[mid], a)
	}
	return out, rows.Err()
}

// fillAttachments sets Attachments of the messages in ms: a user message's
// uploads, an assistant message's generated files.
func fillAttachments(ctx context.Context, q querier, ms []Message) error {
	ps := make([]*Message, len(ms))
	for i := range ms {
		ps[i] = &ms[i]
	}
	return fillAttachmentsPtr(ctx, q, ps)
}

func fillAttachmentsPtr(ctx context.Context, q querier, ms []*Message) error {
	var ids []string
	for _, m := range ms {
		if m.Role == RoleUser || (m.Role == RoleAssistant && m.FileCount > 0) {
			ids = append(ids, m.ID)
		}
	}
	byID, err := attachmentsByMessage(ctx, q, ids)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if as, ok := byID[m.ID]; ok {
			m.Attachments = as
		}
	}
	return nil
}

// AttachmentsTitle is the provisional title of a first message that only
// has attachments: the file name, or "사진 N장" / "파일 N개".
func AttachmentsTitle(as []AttachmentMeta) string {
	switch len(as) {
	case 0:
		return ""
	case 1:
		return as[0].Filename
	}
	for _, a := range as {
		if !strings.HasPrefix(a.MimeType, "image/") {
			return fmt.Sprintf("파일 %d개", len(as))
		}
	}
	return fmt.Sprintf("사진 %d장", len(as))
}

// PublishRef records a provider file id for an attachment (anthropic:
// ref = file id; gemini: ref = file URI, name = files/...). A replaced
// previous reference of the same provider is queued for deletion in the
// same transaction. It returns ErrNotFound if the attachment is gone (the
// caller then deletes the new provider file itself).
func (s *Store) PublishRef(ctx context.Context, id, target, account, ref, name string, expires time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var oldRef, oldAcct *string
		var q string
		switch target {
		case TargetAnthropic:
			q = `SELECT anthropic_file_id, anthropic_account FROM attachments WHERE id = $1 FOR UPDATE`
		case TargetGemini:
			q = `SELECT gemini_file_name, gemini_account FROM attachments WHERE id = $1 FOR UPDATE`
		case TargetOpenAI:
			q = `SELECT openai_file_id, openai_account FROM attachments WHERE id = $1 FOR UPDATE`
		default:
			return fmt.Errorf("unknown provider file target %q", target)
		}
		if err := tx.QueryRow(ctx, q, id).Scan(&oldRef, &oldAcct); err != nil {
			return notFound(err)
		}
		var err error
		switch target {
		case TargetAnthropic:
			_, err = tx.Exec(ctx, `UPDATE attachments SET anthropic_file_id = $2, anthropic_account = $3, anthropic_expires_at = $4 WHERE id = $1`,
				id, ref, account, expires)
		case TargetOpenAI:
			_, err = tx.Exec(ctx, `UPDATE attachments SET openai_file_id = $2, openai_account = $3, openai_expires_at = $4 WHERE id = $1`,
				id, ref, account, expires)
		case TargetGemini:
			_, err = tx.Exec(ctx, `UPDATE attachments SET gemini_file_name = $2, gemini_file_uri = $3, gemini_account = $4, gemini_expires_at = $5 WHERE id = $1`,
				id, name, ref, account, expires)
		}
		if err != nil {
			return err
		}
		newRef := ref
		if target == TargetGemini {
			newRef = name
		}
		if oldRef != nil && *oldRef != "" && *oldRef != newRef {
			_, err = tx.Exec(ctx, "INSERT INTO blob_deletions (target, ref, account) VALUES ($1, $2, $3)", target, *oldRef, oldAcct)
		}
		return err
	})
}

// PublishGeneratedFile records a stored generated file (code execution
// output) for the assistant message msgID in one transaction: only while
// the message is still streaming (ErrNotStreaming otherwise: the lease was
// lost or the conversation deleted; the caller deletes the object), it
// inserts the attachment (kind generated, bound to the message's
// conversation), links it at the next position and bumps file_count. The
// storage it uses must have been reserved; the reservation becomes usage.
// Lock order: conversation row first (like FinishMessage and the stale
// sweep), then the message row.
func (s *Store) PublishGeneratedFile(ctx context.Context, msgID string, n NewAttachment) (AttachmentMeta, error) {
	var a AttachmentMeta
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockConversationOf(ctx, tx, msgID); err != nil {
			return err
		}
		var conv string
		var pos int
		err := tx.QueryRow(ctx, `SELECT conversation_id::text, file_count FROM messages
			WHERE id = $1 AND status = 'streaming' AND role = 'assistant' FOR UPDATE`, msgID).Scan(&conv, &pos)
		if errors.Is(notFound(err), ErrNotFound) {
			return ErrNotStreaming
		}
		if err != nil {
			return err
		}
		var fileID, acct any
		if n.AnthropicFileID != "" {
			fileID, acct = n.AnthropicFileID, n.AnthropicAccount
		}
		// The file inherits the conversation's scope (guest files count
		// toward their link).
		row := tx.QueryRow(ctx, `INSERT INTO attachments AS a
			(conversation_id, link_id, guest_session_id, kind, object_key, mime_type, filename, size_bytes, sha256, width, height, anthropic_file_id, anthropic_account)
			SELECT c.id, c.link_id, c.guest_session_id, 'generated', $2, $3, $4, $5, $6, $7, $8, $9, $10 FROM conversations c WHERE c.id = $1
			RETURNING `+attachCols,
			conv, n.ObjectKey, n.MimeType, n.Filename, n.SizeBytes, n.SHA256, n.Width, n.Height, fileID, acct)
		if a, err = scanAttachment(row); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO message_attachments (message_id, attachment_id, position) VALUES ($1, $2, $3)",
			msgID, a.ID, pos); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE messages SET file_count = file_count + 1 WHERE id = $1", msgID)
		return err
	})
	if err != nil {
		return AttachmentMeta{}, err
	}
	return a, nil
}

// AttachmentByObjectKey returns the attachment stored under key
// (ErrNotFound if none): recovers a publish whose reply was lost, and lets
// the deletion worker skip objects a row still owns.
func (s *Store) AttachmentByObjectKey(ctx context.Context, key string) (AttachmentMeta, error) {
	a, err := scanAttachment(s.pool.QueryRow(ctx, "SELECT "+attachCols+" FROM attachments a WHERE a.object_key = $1", key))
	if err != nil {
		return AttachmentMeta{}, notFound(err)
	}
	return a, nil
}

// EnqueueFileDeletion queues the deletion of a provider file (target
// anthropic | gemini) of the given API key account.
func (s *Store) EnqueueFileDeletion(ctx context.Context, target, ref, account string) error {
	_, err := s.pool.Exec(ctx, "INSERT INTO blob_deletions (target, ref, account) VALUES ($1, $2, $3)", target, ref, account)
	return err
}

// releaseProviderCopies queues the deletion of the provider copies of the
// generated files of the given assistant messages once nothing re-sends
// them (their raw frames are gone or were never stored) and clears the
// reference. Rows are locked in id order (attachment lock convention).
func releaseProviderCopies(ctx context.Context, q querier, msgIDs []string) error {
	if len(msgIDs) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `WITH old AS (
			SELECT a.id, a.anthropic_file_id, a.anthropic_account FROM attachments a
			WHERE a.kind = 'generated' AND a.anthropic_file_id IS NOT NULL
			  AND a.id IN (SELECT ma.attachment_id FROM message_attachments ma WHERE ma.message_id = ANY($1::uuid[]))
			ORDER BY a.id FOR UPDATE OF a),
		queued AS (INSERT INTO blob_deletions (target, ref, account) SELECT 'anthropic', anthropic_file_id, anthropic_account FROM old)
		UPDATE attachments SET anthropic_file_id = NULL, anthropic_account = NULL, anthropic_expires_at = NULL
		WHERE id IN (SELECT id FROM old)`, msgIDs)
	return err
}

// GCParams selects attachments for CollectGarbage.
type GCParams struct {
	UnboundAfter   time.Duration // (a) never-bound drafts older than this (24h)
	UploadAfter    time.Duration // (b) unreferenced uploads older than this (24h)
	GeneratedAfter time.Duration // (c) unreferenced generated files older than this (10m)
	Limit          int           // rows per call (100)
}

// CollectGarbage deletes unbound or unreferenced attachments in two steps
// within one transaction: lock candidates (id order, SKIP LOCKED: rows a
// binding holds are skipped), then delete those still matching in a new
// statement (a fresh snapshot under READ COMMITTED). The trigger queues
// their objects and provider files. Returns the number deleted.
func (s *Store) CollectGarbage(ctx context.Context, p GCParams) (int, error) {
	if p.Limit <= 0 {
		p.Limit = 100
	}
	const cond = `(
		(a.conversation_id IS NULL AND a.created_at < now() - make_interval(secs => $1))
		OR (a.conversation_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM message_attachments ma WHERE ma.attachment_id = a.id)
		    AND ((a.kind = 'upload' AND a.created_at < now() - make_interval(secs => $2))
		      OR (a.kind = 'generated' AND a.created_at < now() - make_interval(secs => $3))))
	)`
	var n int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT a.id::text FROM attachments a WHERE "+cond+
			" ORDER BY a.id LIMIT $4 FOR UPDATE SKIP LOCKED",
			p.UnboundAfter.Seconds(), p.UploadAfter.Seconds(), p.GeneratedAfter.Seconds(), p.Limit)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) == 0 {
			return err
		}
		// Re-check in a new statement: a binding that won the row lock first
		// committed before we got it, and this snapshot sees its references.
		tag, err := tx.Exec(ctx, "DELETE FROM attachments a WHERE a.id = ANY($4::uuid[]) AND "+cond+
			" AND NOT EXISTS (SELECT 1 FROM message_attachments ma WHERE ma.attachment_id = a.id)",
			p.UnboundAfter.Seconds(), p.UploadAfter.Seconds(), p.GeneratedAfter.Seconds(), ids)
		n = int(tag.RowsAffected())
		return err
	})
	return n, err
}

// EnqueueS3Deletion queues the deletion of an object no row knows (a
// failed upload whose immediate removal failed); its size stays counted
// until the worker deletes it.
func (s *Store) EnqueueS3Deletion(ctx context.Context, key string, size int64) error {
	_, err := s.pool.Exec(ctx, "INSERT INTO blob_deletions (target, ref, size_bytes) VALUES ('s3', $1, $2)", key, size)
	return err
}

// EnqueueGuestS3Deletion is EnqueueS3Deletion for a guest object counted
// toward link linkID: the worker also releases the link's and the guests'
// counters once it is gone.
func (s *Store) EnqueueGuestS3Deletion(ctx context.Context, key string, size int64, linkID string) error {
	_, err := s.pool.Exec(ctx, "INSERT INTO blob_deletions (target, ref, size_bytes, share_link_id, guest) VALUES ('s3', $1, $2, $3, true)", key, size, linkID)
	return err
}

// BlobDeletion is a claimed deletion job.
type BlobDeletion struct {
	ID        int64
	Target    string
	Ref       string
	Account   *string
	SizeBytes int64
	Attempts  int
	// ShareLinkID / Guest: the object counted toward a link and the
	// guests' total (released only once it is deleted, design 3.7).
	ShareLinkID *string
	Guest       bool
}

// ClaimBlobDeletions claims up to limit due jobs for claimFor (committed
// before the caller does any network call, so no lock is held meanwhile).
func (s *Store) ClaimBlobDeletions(ctx context.Context, limit int, claimFor time.Duration) ([]BlobDeletion, error) {
	rows, err := s.pool.Query(ctx, `UPDATE blob_deletions SET claimed_until = now() + make_interval(secs => $2), attempts = attempts + 1
		WHERE id IN (SELECT id FROM blob_deletions
			WHERE failed_at IS NULL AND not_before <= now() AND (claimed_until IS NULL OR claimed_until < now())
			ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING id, target, ref, account, size_bytes, attempts, share_link_id::text, guest`, limit, claimFor.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (BlobDeletion, error) {
		var d BlobDeletion
		err := r.Scan(&d.ID, &d.Target, &d.Ref, &d.Account, &d.SizeBytes, &d.Attempts, &d.ShareLinkID, &d.Guest)
		return d, err
	})
}

// CompleteBlobDeletion removes a finished job; an S3 job also releases its
// bytes from the storage counters: its link's (if the link still exists),
// the guests' total and the global one. Lock order L4b -> L6 -> L8a -> L8b.
// The job row's attribution is re-read under its lock (the caller's copy
// may predate nothing, but the row is the truth).
func (s *Store) CompleteBlobDeletion(ctx context.Context, d BlobDeletion) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var link *string
		var guest bool
		err := tx.QueryRow(ctx, "DELETE FROM blob_deletions WHERE id = $1 RETURNING share_link_id::text, guest", d.ID).Scan(&link, &guest)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Target != TargetS3 || d.SizeBytes <= 0 {
			return nil
		}
		if link != nil {
			if _, err := tx.Exec(ctx, "UPDATE share_links SET attach_bytes = greatest(0, attach_bytes - $2) WHERE id = $1", *link, d.SizeBytes); err != nil {
				return err
			}
		}
		if guest {
			if _, err := tx.Exec(ctx, "UPDATE share_storage_usage SET bytes = greatest(0, bytes - $1) WHERE id = 1", d.SizeBytes); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, "UPDATE storage_usage SET bytes = greatest(0, bytes - $1) WHERE id = 1", d.SizeBytes)
		return err
	})
}

// MaxBlobDeletionAttempts: after this many failures a job is kept with
// failed_at set (inspect, then retry with failed_at = NULL, attempts = 0).
const MaxBlobDeletionAttempts = 20

// RetryBlobDeletion reschedules a failed job with exponential backoff
// (2^attempts minutes, at most a day), or marks it failed when exhausted.
func (s *Store) RetryBlobDeletion(ctx context.Context, d BlobDeletion, cause string) error {
	cause = truncateBytes(cause, 1000)
	if d.Attempts >= MaxBlobDeletionAttempts {
		_, err := s.pool.Exec(ctx, "UPDATE blob_deletions SET failed_at = now(), claimed_until = NULL, last_error = $2 WHERE id = $1", d.ID, cause)
		return err
	}
	backoff := time.Duration(1<<min(d.Attempts, 11)) * time.Minute
	backoff = min(backoff, 24*time.Hour)
	_, err := s.pool.Exec(ctx, `UPDATE blob_deletions SET not_before = now() + make_interval(secs => $2), claimed_until = NULL, last_error = $3
		WHERE id = $1`, d.ID, backoff.Seconds(), cause)
	return err
}

// KnownObjectKeys reports which of keys have an attachment row or a queued
// deletion (reconcile: anything else is an orphan).
func (s *Store) KnownObjectKeys(ctx context.Context, keys []string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT object_key FROM attachments WHERE object_key = ANY($1)
		UNION SELECT ref FROM blob_deletions WHERE target = 's3' AND ref = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	known, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(known))
	for _, k := range known {
		out[k] = true
	}
	return out, nil
}

func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
