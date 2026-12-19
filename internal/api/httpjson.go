package api

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"ai-chat/internal/db"
)

// Error codes: every JSON error body is {"error": "<message>", "code": "<code>"}.
const (
	CodeBadRequest           = "bad_request"
	CodeNotFound             = "not_found"
	CodeBusy                 = "busy"  // 409 lease held, or 429 too many generations
	CodeStale                = "stale" // 409 the client's view of the conversation is outdated
	CodeConversationTooLarge = "conversation_too_large"
	CodeMessageTooLarge      = "message_too_large"
	CodeRequestTooLarge      = "request_too_large"
	CodeUnsupportedMediaType = "unsupported_media_type"
	// CodeNeedsCodeExecution: office/data files attached without code
	// execution (400; the turn did not start).
	CodeNeedsCodeExecution = "attachment_needs_code_execution"
	CodeForbidden          = "forbidden"
	CodeInternal           = "internal"
	// Attachments.
	CodeAttachmentExpired   = "attachment_expired"   // 409: an attachment to bind is gone
	CodeTooManyAttachments  = "too_many_attachments" // 413: per-message count/bytes
	CodeAttachmentTooLarge  = "attachment_too_large" // 413: one file over its type's limit
	CodeBadImage            = "bad_image"            // 422: unreadable header or pixel limits
	CodeStorageFull         = "storage_full"         // 507: quota
	CodeAttachmentsDisabled = "attachments_disabled" // 503: no storage configured
	CodeLengthRequired      = "length_required"      // 411
	CodeGone                = "gone"                 // 410: the stored object is missing
)

// guestBodyReadTimeout bounds reading a guest JSON body (they are small).
const guestBodyReadTimeout = 10 * time.Second

// maxBodyBytes bounds JSON request bodies: the longest allowed message in
// UTF-8 (at most 4 bytes per rune) plus room for the other fields and
// escaping.
const maxBodyBytes = 4*maxMessageRunes + 64<<10

// decodeJSON reads the whole request body into v under a read deadline
// (BodyReadTimeout: a client trickling or withholding bytes must not hold a
// handler, its buffers or an admission slot). On failure it writes the
// error response (tooLargeCode for an oversized body) and returns false.
func (s *Server) decodeJSON(w http.ResponseWriter, r *http.Request, v any, tooLargeCode string) bool {
	rc := http.NewResponseController(w)
	wait := s.opts.BodyReadTimeout
	if usesGuestSlots(r.Context()) {
		wait = min(wait, guestBodyReadTimeout) // guest bodies are small
	}
	deadline := rc.SetReadDeadline(time.Now().Add(wait)) == nil
	ok := s.decodeBody(w, r, v, tooLargeCode)
	switch {
	case !deadline:
	case ok:
		// Clear it: a deadline left on the connection would end a following
		// SSE response (the server's background read fails).
		_ = rc.SetReadDeadline(time.Time{})
	default:
		// The body may be incomplete: don't let the server wait for the rest
		// after the handler (it drains a small unread body before reusing
		// the connection). Fail those reads now and close the connection.
		_ = rc.SetReadDeadline(time.Now())
	}
	return ok
}

func (s *Server) decodeBody(w http.ResponseWriter, r *http.Request, v any, tooLargeCode string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		// Read the body to its end while the deadline still applies: a
		// client that sends a complete object but withholds the rest of the
		// declared body would otherwise stall the response (the server
		// drains the body before the first flush) and hold its slot.
		var rest []byte
		rest, err = io.ReadAll(io.MultiReader(dec.Buffered(), r.Body))
		if err == nil && len(bytes.TrimSpace(rest)) > 0 {
			err = errors.New("unexpected data after the JSON object")
		}
	}
	if err != nil {
		w.Header().Set("Connection", "close")
		var mbe *http.MaxBytesError
		var ne net.Error
		switch {
		case errors.As(err, &mbe):
			writeError(w, http.StatusRequestEntityTooLarge, tooLargeCode, "request body too large")
		case errors.As(err, &ne) && ne.Timeout():
			writeError(w, http.StatusBadRequest, CodeBadRequest, "request body incomplete (read timed out)")
		default:
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid JSON: "+err.Error())
		}
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("write json", "err", err)
	}
}

type errorBody struct {
	Error  string         `json:"error"`
	Code   string         `json:"code"`
	Detail map[string]any `json:"detail,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorBody{Error: msg, Code: code})
}

// writeErrorDetail is writeError with a detail object.
func writeErrorDetail(w http.ResponseWriter, status int, code, msg string, detail map[string]any) {
	writeJSON(w, status, errorBody{Error: msg, Code: code, Detail: detail})
}

// storeError maps repository errors to HTTP responses.
func storeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errGuestDBBusy) {
		writeError(w, http.StatusTooManyRequests, CodeBusy, err.Error())
		return
	}
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, "not found")
		return
	}
	slog.ErrorContext(r.Context(), "store error", "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, CodeInternal, "internal error")
}

// validID reports whether s looks like a canonical UUID.
func validID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// pathID returns the canonical (lower-case) conversation id from the path.
func pathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	return pathUUID(w, r, "id")
}

// pathUUID reads a uuid path value (404 if malformed).
func pathUUID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id := strings.ToLower(r.PathValue(name))
	if !validID(id) {
		writeError(w, http.StatusNotFound, CodeNotFound, "not found")
		return "", false
	}
	return id, true
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
