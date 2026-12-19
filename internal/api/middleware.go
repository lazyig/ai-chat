package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// UploadPath is the attachment upload endpoint; UploadHeader is its CSRF
// header (see RequireSameOrigin).
const (
	UploadPath   = "/api/attachments"
	UploadHeader = "X-AI-Chat-Upload"
)

type requestIDKey struct{}

// withRequestID returns ctx carrying the request id ("" leaves ctx as is).
func withRequestID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

// requestIDFrom returns the request id stored by LogRequests, or "".
func requestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// LogHandler wraps a slog.Handler so records logged with a request context
// (slog.InfoContext etc.) carry "request_id".
type LogHandler struct{ slog.Handler }

func (h LogHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := requestIDFrom(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	return h.Handler.Handle(ctx, r)
}

func (h LogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return LogHandler{h.Handler.WithAttrs(as)}
}
func (h LogHandler) WithGroup(name string) slog.Handler { return LogHandler{h.Handler.WithGroup(name)} }

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// Unwrap lets http.ResponseController reach Flush etc. on the real writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// LogRequests assigns each request an id (context value, X-Request-Id
// response header, "request_id" in its log records) and logs one line per
// request.
func LogRequests(next http.Handler) http.Handler { return LogRequestsIP(nil, next) }

// LogRequestsIP is LogRequests that also logs the client IP of public
// (guest) paths, as ClientIP derives it from trusted.
func LogRequestsIP(trusted []netip.Prefix, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := newRequestID()
		w.Header().Set("X-Request-Id", id)
		r = r.WithContext(withRequestID(r.Context(), id))
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		attrs := []any{"method", r.Method, "path", r.URL.Path, "status", rec.status,
			"bytes", rec.bytes, "dur", time.Since(start).Round(time.Millisecond).String()}
		if trusted != nil && IsPublicPath(r.URL.Path) {
			attrs = append(attrs, "client_ip", ipKey(r, trusted))
		}
		slog.InfoContext(r.Context(), "http", attrs...)
	})
}

// RequireSameOrigin is a CSRF guard for /api/*:
//   - if the browser sends Sec-Fetch-Site, it must be "same-origin" or "none";
//   - state-changing methods must carry Content-Type: application/json,
//     which cross-site forms cannot send without a CORS preflight (415 otherwise);
//   - the one exception is exactly POST /api/attachments (a raw file body):
//     it must carry the custom header X-AI-Chat-Upload: 1 instead, which a
//     cross-site request cannot send without a preflight either (the server
//     answers no CORS preflight).
//
// Non-/api paths pass through untouched.
func RequireSameOrigin(next http.Handler) http.Handler {
	return sameOrigin(next, "/api/", func(r *http.Request) bool { return r.URL.Path == UploadPath })
}

// sameOrigin is the CSRF guard for the paths under prefix; isUpload
// selects the raw-body upload endpoints (the X-AI-Chat-Upload exception).
func sameOrigin(next http.Handler, prefix string, isUpload func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix) {
			next.ServeHTTP(w, r)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			writeError(w, http.StatusForbidden, CodeForbidden, "cross-site request rejected")
			return
		}
		switch {
		case r.Method == http.MethodGet, r.Method == http.MethodHead, r.Method == http.MethodOptions:
		case r.Method == http.MethodPost && isUpload(r):
			if r.Header.Get(UploadHeader) != "1" {
				writeError(w, http.StatusForbidden, CodeForbidden, UploadHeader+": 1 is required")
				return
			}
		default:
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				writeError(w, http.StatusUnsupportedMediaType, CodeUnsupportedMediaType, "Content-Type must be application/json")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
