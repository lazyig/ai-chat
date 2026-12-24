package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Attachments (docs/multimodal-design.md 3):
//
//	POST /api/attachments?name=<file name>&conversation_id=<uuid, optional>
//	  Content-Type: an accepted type (blob.MIMETypes: images, PDF, text and
//	  source code, xlsx/xls/docx/pptx, audio and MP4 video)
//	  Content-Length: <required>, X-AI-Chat-Upload: 1, body = the raw file
//	  -> 201 {"id","filename","mime_type","size_bytes","width","height"}
//	GET|HEAD /api/attachments/{id}[?download=1]   (Range supported)
//
// Uploads stream into a single S3 PUT of the declared length (no temp file,
// no multipart). The server never decodes pixels: it checks the magic bytes
// against the declared type and reads image dimensions from the first
// 256 KiB (JPEG metadata can precede the frame header by more than 64 KiB).
// Recording containers are checked by signature.

// uploadBaseWait is the read deadline's fixed part (a var for tests).
var uploadBaseWait = 30 * time.Second

const (
	sniffBytes    = 256 << 10 // JPEG EXIF/ICC/XMP can push SOF past 64 KiB
	minUploadRate = 256 << 10 // bytes/s the read deadline assumes
	uploadMaxWait = 10 * time.Minute
)

// uploadDeadline is how long an upload of size bytes may take.
func uploadDeadline(size int64) time.Duration {
	return min(uploadBaseWait+time.Duration(size/minUploadRate)*time.Second, uploadMaxWait)
}

func (s *Server) maxBytesFor(mimeType string) int64 {
	switch blob.KindOf(mimeType) {
	case blob.KindPDF:
		return s.opts.Attach.PDFMaxBytes
	case blob.KindText:
		return s.opts.Attach.TextMaxBytes
	case blob.KindFile:
		return s.opts.Attach.FileMaxBytes
	case blob.KindAudio:
		return s.audioMaxBytes()
	case blob.KindVideo:
		return s.videoMaxBytes()
	}
	return s.opts.Attach.ImageMaxBytes
}

// Media uploads use the smaller of the app limit and the upstream limit.
func (s *Server) audioMaxBytes() int64 { return min(s.opts.Attach.FileMaxBytes, 100<<20) }
func (s *Server) videoMaxBytes() int64 { return min(s.opts.Attach.FileMaxBytes, 512_000_000) }

// sizeText formats an upload limit for messages.
func sizeText(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

// countingReader counts bytes and hashes them, and remembers the first
// read error that is not EOF (a client problem, not a storage one).
type countingReader struct {
	r    io.Reader
	n    int64
	h    io.Writer
	rerr error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		_, _ = c.h.Write(p[:n])
	}
	if err != nil && err != io.EOF && c.rerr == nil {
		c.rerr = err
	}
	return n, err
}

// closeOnError marks every error response "Connection: close": a failed
// upload may leave its body unread, and the handler cuts the connection
// (past read deadline), so the client must not reuse it.
type closeOnError struct{ http.ResponseWriter }

func (c closeOnError) WriteHeader(code int) {
	if code >= 400 {
		c.Header().Set("Connection", "close")
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c closeOnError) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (s *Server) handleUpload(rw http.ResponseWriter, r *http.Request) {
	s.upload(rw, r, nil)
}

// upload stores one attachment for the owner (g nil) or a guest. A guest
// upload also takes a guest upload slot, must be a type the policy allows
// and reserves the link's and the guests' quota before the global one
// (design 3.7).
func (s *Server) upload(rw http.ResponseWriter, r *http.Request, g *guestCtx) {
	w := closeOnError{rw}
	fail := func(status int, code, msg string) {
		w.Header().Set("Connection", "close") // don't drain a large unread body
		writeError(w, status, code, msg)
	}
	// busy: the upload slots are taken; the client retries a moment later.
	busy := func() {
		w.Header().Set("Retry-After", "1")
		fail(http.StatusTooManyRequests, CodeBusy, "too many uploads at once; try again shortly")
	}
	// reject is fail for a rejection of the file itself: detail.reason
	// (Reason*) tells the client why, independent of the English message.
	reject := func(status int, code, msg string, detail map[string]any) {
		w.Header().Set("Connection", "close")
		writeErrorDetail(w, status, code, msg, detail)
	}
	tooLarge := func(msg string, limit int64) {
		reject(http.StatusRequestEntityTooLarge, CodeAttachmentTooLarge, msg, map[string]any{"reason": ReasonTooLarge, "max": limit})
	}
	if !s.AttachmentsEnabled() {
		fail(http.StatusServiceUnavailable, CodeAttachmentsDisabled, "attachments are not available on this server")
		return
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		busy()
		return
	}
	scope := db.OwnerScope()
	if g != nil {
		select {
		case s.guestUploads <- struct{}{}:
			defer func() { <-s.guestUploads }()
		default:
			busy()
			return
		}
		scope = g.scope()
	}

	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !blob.Accepted(mt) {
		fail(http.StatusUnsupportedMediaType, CodeUnsupportedMediaType,
			"this file type cannot be attached (images, PDF, text and code files, xlsx/xls/docx/pptx, audio and MP4 video)")
		return
	}
	if group := share.GroupOfKind(blob.KindOf(mt)); g != nil && (group == "" || !g.Policy.Features.AllowsAttachment(group)) {
		fail(http.StatusUnsupportedMediaType, CodeUnsupportedMediaType, "이 공유 링크에서는 이 형식의 파일을 첨부할 수 없습니다")
		return
	}
	kind := blob.KindOf(mt)
	size := r.ContentLength
	if size < 0 {
		fail(http.StatusLengthRequired, CodeLengthRequired, "Content-Length is required")
		return
	}
	if size == 0 {
		reject(http.StatusBadRequest, CodeBadRequest, "the file is empty", map[string]any{"reason": ReasonEmptyFile})
		return
	}
	if limit := s.maxBytesFor(mt); size > limit {
		tooLarge("the file is too large (max "+sizeText(limit)+")", limit)
		return
	}
	q := r.URL.Query()
	convID := strings.ToLower(q.Get("conversation_id"))
	if convID != "" && !validID(convID) {
		fail(http.StatusBadRequest, CodeBadRequest, "invalid conversation_id")
		return
	}
	name := blob.SanitizeFilename(q.Get("name"), mt)
	if k := blob.KindOf(mt); k == blob.KindText || k == blob.KindFile || k == blob.KindAudio || k == blob.KindVideo {
		// The extension follows the declared type: the models and their
		// code execution sandboxes see the file under this name.
		name = downloadName(name, mt)
	}

	// A client trickling bytes must not hold an upload slot forever: the
	// read deadline (and the S3 request) are bounded by the declared size.
	wait := uploadDeadline(size)
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(wait))
	ok := false
	defer func() {
		if ok {
			_ = rc.SetReadDeadline(time.Time{})
		} else {
			_ = rc.SetReadDeadline(time.Now()) // the body may be incomplete: close the connection
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()

	// Text files are read whole (they are small), checked and normalized
	// (UTF-8 without BOM; UTF-16 converted) before anything is reserved:
	// the stored size is the normalized one.
	var text []byte
	if kind == blob.KindText {
		release, err := s.acquireBig(ctx, 2*size+(size>>1)) // raw + converted (UTF-16 → UTF-8 grows up to 1.5×)
		if err != nil {
			fail(http.StatusServiceUnavailable, CodeBusy, "the server is busy; try again shortly")
			return
		}
		defer release()
		raw := make([]byte, size)
		if _, err := io.ReadFull(http.MaxBytesReader(w, r.Body, size), raw); err != nil {
			uploadReadError(w, err)
			return
		}
		if text, err = blob.NormalizeText(raw); err != nil {
			reject(http.StatusUnsupportedMediaType, CodeUnsupportedMediaType, err.Error(), map[string]any{"reason": textReason(err)})
			return
		}
		if limit := s.maxBytesFor(mt); int64(len(text)) > limit {
			tooLarge("the file is too large as UTF-8 (max "+sizeText(limit)+")", limit)
			return
		}
		size = int64(len(text))
	}

	// Shared storage lock until the reservation is a row (or released), so
	// the storage recount never drops an in-flight reservation.
	unlock, err := s.store.UploadGuard(ctx)
	if err != nil {
		storeError(w, r, err)
		return
	}
	defer unlock()
	// Guests: the link's quota, then the guests' total (L6 -> L8a), then
	// the global one (L8b); each released again if a later one fails.
	if g != nil {
		if err := s.store.ReserveShareStorage(ctx, g.LinkID, size, s.opts.Share.AttachQuotaBytes); err != nil {
			var sfe *db.StorageFullError
			if errors.As(err, &sfe) {
				w.Header().Set("Connection", "close")
				shareError(w, err, http.StatusForbidden)
			} else {
				storeError(w, r, err)
			}
			return
		}
	}
	releaseShare := func(cctx context.Context) {
		if g == nil {
			return
		}
		if err := s.store.ReleaseShareStorage(cctx, g.LinkID, size); err != nil {
			slog.WarnContext(cctx, "release guest storage reservation", "bytes", size, "err", err)
		}
	}
	if err := s.store.ReserveStorage(ctx, size, s.opts.Attach.QuotaBytes); err != nil {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		releaseShare(cctx)
		ccancel()
		switch {
		case errors.Is(err, db.ErrQuotaExceeded) && g != nil:
			w.Header().Set("Connection", "close")
			shareError(w, &db.StorageFullError{Scope: db.StorageGlobal}, http.StatusForbidden)
		case errors.Is(err, db.ErrQuotaExceeded):
			reject(http.StatusInsufficientStorage, CodeStorageFull, "attachment storage is full; delete old conversations",
				map[string]any{"reason": ReasonStorageFull})
		default:
			storeError(w, r, err)
		}
		return
	}
	committed := false
	key := ""
	defer func() {
		if committed {
			return
		}
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer ccancel()
		if key != "" {
			if err := s.objects().Remove(cctx, key); err != nil {
				// The object stays: keep its bytes reserved and queue its
				// deletion; the worker releases them once it is gone.
				slog.WarnContext(cctx, "remove failed upload; queued for deletion", "key", key, "err", provider.StripURLQuery(err.Error()))
				var qerr error
				if g != nil {
					qerr = s.store.EnqueueGuestS3Deletion(cctx, key, size, g.LinkID)
				} else {
					qerr = s.store.EnqueueS3Deletion(cctx, key, size)
				}
				if qerr != nil {
					slog.WarnContext(cctx, "queue deletion of a failed upload (reconcile will remove it)", "key", key, "err", qerr)
				}
				return
			}
		}
		if err := s.store.ReleaseStorage(cctx, size); err != nil {
			slog.WarnContext(cctx, "release storage reservation", "bytes", size, "err", err)
		}
		releaseShare(cctx)
	}()

	var body io.Reader
	var head []byte
	if text != nil {
		body = bytes.NewReader(text)
	} else {
		// Peek does not consume: the upload body is br itself afterwards.
		br := bufio.NewReaderSize(http.MaxBytesReader(w, r.Body, size), sniffBytes)
		if head, err = br.Peek(int(min(size, sniffBytes))); err != nil {
			uploadReadError(w, err)
			return
		}
		body = br
	}
	mismatch := func() {
		reject(http.StatusUnsupportedMediaType, CodeUnsupportedMediaType, "the file content does not match its type "+mt,
			map[string]any{"reason": ReasonTypeMismatch})
	}
	switch kind {
	case blob.KindImage, blob.KindPDF:
		if blob.SniffType(head) != mt {
			mismatch()
			return
		}
	case blob.KindAudio, blob.KindVideo:
		if !blob.MatchesMedia(head, mt) {
			mismatch()
			return
		}
	case blob.KindFile:
		if blob.SniffFile(head, mt) != nil {
			mismatch()
			return
		}
	}
	var width, height *int
	if blob.IsImage(mt) {
		iw, ih, err := blob.ImageSize(head)
		if errors.Is(err, blob.ErrImageTooLarge) {
			reject(http.StatusUnprocessableEntity, CodeBadImage, err.Error(),
				map[string]any{"reason": ReasonImageDimensions, "max": blob.MaxImageSide, "max_pixels": blob.MaxImagePixels})
			return
		}
		if err != nil {
			reject(http.StatusUnprocessableEntity, CodeBadImage, err.Error(), map[string]any{"reason": ReasonBadImage})
			return
		}
		width, height = &iw, &ih
	}

	now := time.Now().UTC()
	key = fmt.Sprintf("att/%04d/%02d/%s", now.Year(), int(now.Month()), newUUID())
	hash := sha256.New()
	cr := &countingReader{r: body, h: hash}
	if err := s.objects().Put(ctx, key, cr, size, mt); err != nil {
		if cr.rerr != nil {
			uploadReadError(w, cr.rerr)
		} else {
			slog.ErrorContext(ctx, "store attachment", "key", key, "err", provider.StripURLQuery(err.Error()))
			fail(http.StatusBadGateway, CodeInternal, "could not store the file; try again")
		}
		return
	}
	if cr.n != size {
		fail(http.StatusBadRequest, CodeBadRequest, "the file is shorter than its declared length")
		return
	}
	// An OOXML file's structure is checked once stored (the central
	// directory is at its end): bounded ranged reads, no extraction.
	switch mt {
	case blob.MIMEXLSX, blob.MIMEDOCX, blob.MIMEPPTX:
		got, err := s.validateStoredOOXML(ctx, key, size)
		if provider.KindOf(err) == provider.KindOverloaded {
			fail(http.StatusServiceUnavailable, CodeBusy, "the server is busy; try again shortly")
			return
		}
		if err != nil && !errors.Is(err, blob.ErrBadOffice) {
			slog.ErrorContext(ctx, "validate stored office file", "key", key, "err", provider.StripURLQuery(err.Error()))
			fail(http.StatusBadGateway, CodeInternal, "could not check the file; try again")
			return
		}
		if got != mt {
			mismatch()
			return
		}
	}
	// The insert has its own short deadline: the upload deadline may be
	// nearly used up by a slow client, and the object is already stored.
	ictx, icancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer icancel()
	meta, err := s.store.CreateAttachment(ictx, scope, db.NewAttachment{
		ConversationID: convID, Kind: db.AttachmentUpload, ObjectKey: key, MimeType: mt, Filename: name,
		SizeBytes: size, SHA256: hex.EncodeToString(hash.Sum(nil)), Width: width, Height: height,
	})
	if err != nil {
		// The commit may have happened although the call failed (lost
		// reply): then keep the object and the reservation (the GC deletes
		// the unbound row later).
		// Verify with a fresh context (ictx may have expired); if the
		// outcome stays unknown, keep both too (reconcile and the weekly
		// recount settle it).
		vctx, vcancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		known, kerr := s.store.KnownObjectKeys(vctx, []string{key})
		vcancel()
		if kerr != nil || known[key] {
			committed = true
		}
		storeError(w, r, err)
		return
	}
	committed, ok = true, true
	writeJSON(w, http.StatusCreated, meta)
}

// Upload rejection reasons (detail.reason of an upload's error response):
// why the file itself was refused, so the client can explain it and knows
// that retrying the same file cannot help (except storage_full, which
// clears once space is freed).
const (
	ReasonTextEncoding    = "text_encoding"    // text file that is not UTF-8 (or UTF-16 with a BOM)
	ReasonTextBinary      = "text_binary"      // "text" file with NUL bytes
	ReasonEmptyFile       = "empty_file"       // 0 bytes (or nothing left after removing a BOM)
	ReasonTypeMismatch    = "type_mismatch"    // the content does not match the declared type
	ReasonImageDimensions = "image_dimensions" // over blob.MaxImageSide px per side (detail.max) or blob.MaxImagePixels (detail.max_pixels)
	ReasonBadImage        = "bad_image"        // the image header could not be read
	ReasonTooLarge        = "too_large"        // over the type's byte limit (detail.max, bytes)
	ReasonStorageFull     = "storage_full"     // attachment storage (global, the link's or the guests') is full
)

// textReason is the rejection reason of a blob.NormalizeText error.
func textReason(err error) string {
	switch {
	case errors.Is(err, blob.ErrTextBinary):
		return ReasonTextBinary
	case errors.Is(err, blob.ErrTextEmpty):
		return ReasonEmptyFile
	}
	return ReasonTextEncoding
}

// validateStoredOOXML checks a stored OOXML upload (blob.ValidateOOXML).
func (s *Server) validateStoredOOXML(ctx context.Context, key string, size int64) (string, error) {
	// The check holds a few MiB at most (directory, read-ahead,
	// decompression): charge it to the big-buffer budget.
	release, err := s.acquireBig(ctx, blob.ValidateMemory)
	if err != nil {
		return "", err
	}
	defer release()
	obj, err := s.objects().Get(ctx, key)
	if err != nil {
		return "", err
	}
	defer obj.Close()
	return blob.ValidateOOXML(blob.ReaderAt(obj), size)
}

// uploadReadError answers a failed read of the upload body.
func uploadReadError(w http.ResponseWriter, err error) {
	w.Header().Set("Connection", "close")
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		writeError(w, http.StatusBadRequest, CodeBadRequest, "upload incomplete (read timed out)")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		writeError(w, http.StatusBadRequest, CodeBadRequest, "the file is shorter than its declared length")
	default:
		writeError(w, http.StatusBadRequest, CodeBadRequest, "upload failed: "+err.Error())
	}
}

// AttachmentCSP is sent with served attachments: nothing in them can run.
const AttachmentCSP = "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; sandbox"

func (s *Server) handleServeAttachment(w http.ResponseWriter, r *http.Request) {
	s.serveAttachment(w, r, db.OwnerScope(), false)
}

// serveAttachment serves an attachment of the scope. Guest and owner-view
// responses of guest data (noStore) are never cached and carry no ETag.
func (s *Server) serveAttachment(w http.ResponseWriter, r *http.Request, scope db.Scope, noStore bool) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if !s.AttachmentsEnabled() {
		writeError(w, http.StatusServiceUnavailable, CodeAttachmentsDisabled, "attachments are not available on this server")
		return
	}
	a, err := s.store.GetAttachment(r.Context(), scope, id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	obj, err := s.objects().Get(r.Context(), a.ObjectKey)
	if errors.Is(err, blob.ErrNotFound) {
		writeError(w, http.StatusGone, CodeGone, "file not found")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "open attachment", "id", id, "err", provider.StripURLQuery(err.Error()))
		writeError(w, http.StatusBadGateway, CodeInternal, "could not read the file")
		return
	}
	defer obj.Close()
	if noStore {
		// Guest data: the transfer is bounded like an upload of this size
		// (a slow reader cannot hold the handler; no database slot is held).
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(uploadDeadline(a.SizeBytes)))
	}
	h := w.Header()
	// The type was sniffed at upload; only raster images are shown inline.
	disp := "attachment"
	if blob.IsImage(a.MimeType) && r.URL.Query().Get("download") != "1" {
		disp = "inline"
	}
	h.Set("Content-Type", serveType(a.MimeType))
	h.Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": downloadName(a.Filename, a.MimeType)}))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", AttachmentCSP)
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	if noStore {
		h.Set("Cache-Control", "no-store")
	} else {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
		h.Set("ETag", `"`+a.SHA256[:min(16, len(a.SHA256))]+`"`)
	}
	// Many ranges cost one S3 request each: serve the whole file instead.
	if strings.Count(r.Header.Get("Range"), ",") >= maxRanges {
		r.Header.Del("Range")
	}
	// ServeContent answers Range (206) and conditional requests; seeking the
	// object issues a ranged GET, so bytes stream from S3.
	http.ServeContent(w, r, "", time.Time{}, obj)
}

// maxRanges: a Range header with more ranges is ignored (200, whole file).
const maxRanges = 8

// downloadName gives a saved file an extension of its checked type (a PDF
// uploaded as "x.html" is saved as "x.pdf", text declared text/plain as
// "x.txt").
func downloadName(name, mimeType string) string {
	want := blob.Extension(mimeType)
	if want == "" || blob.HasExtension(name, mimeType) {
		return name
	}
	return strings.TrimSuffix(name, path.Ext(name)) + want
}

// serveType is the Content-Type an attachment is served with: text files
// always as text/plain (UTF-8; never as HTML or XML a browser could
// render, although they are downloads anyway).
func serveType(mimeType string) string {
	if blob.IsText(mimeType) {
		return "text/plain; charset=utf-8"
	}
	return mimeType
}
