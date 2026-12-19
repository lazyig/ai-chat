// Package auth trusts an identity header injected by a front OAuth proxy
// (e.g. oauth2-proxy) and checks it against an allow-list.
package auth

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
)

// DevEmail is reported as the user when auth is disabled and no header is set.
const DevEmail = "dev@localhost"

type ctxKey struct{}

// EmailFromContext returns the authenticated email stored by Middleware.
func EmailFromContext(ctx context.Context) string {
	s, _ := ctx.Value(ctxKey{}).(string)
	return s
}

// WithEmail returns a context carrying email (useful in tests).
func WithEmail(ctx context.Context, email string) context.Context {
	return context.WithValue(ctx, ctxKey{}, email)
}

// Options configures Middleware.
type Options struct {
	Header        string   // header carrying the email, e.g. X-Auth-Request-Email
	AllowedEmails []string // compared case-insensitively
	Disabled      bool     // dev mode: allow everyone
}

// Middleware rejects requests whose identity header is missing or present
// more than once (401), or not in the allow-list (403). Health endpoints
// should be mounted outside of it.
//
// The proxy in front MUST overwrite (not append to) this header; a client-
// supplied copy plus the proxy's copy is rejected as ambiguous.
func Middleware(opts Options) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(opts.AllowedEmails))
	for _, e := range opts.AllowedEmails {
		if e = normalize(e); e != "" {
			allowed[e] = struct{}{}
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			email := normalize(r.Header.Get(opts.Header))
			if opts.Disabled {
				if email == "" {
					email = DevEmail
				}
				next.ServeHTTP(w, r.WithContext(WithEmail(r.Context(), email)))
				return
			}
			if n := len(r.Header.Values(opts.Header)); n > 1 {
				slog.WarnContext(r.Context(), "auth: identity header present multiple times", "header", opts.Header, "count", n)
				deny(w, http.StatusUnauthorized, "unauthorized", "ambiguous identity header")
				return
			}
			if email == "" {
				deny(w, http.StatusUnauthorized, "unauthorized", "unauthenticated")
				return
			}
			if _, ok := allowed[email]; !ok {
				slog.WarnContext(r.Context(), "auth: email not allowed", "email", email, "path", r.URL.Path)
				deny(w, http.StatusForbidden, "forbidden", "forbidden")
				return
			}
			next.ServeHTTP(w, r.WithContext(WithEmail(r.Context(), email)))
		})
	}
}

func normalize(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// deny writes {"error": msg, "code": code} (constant strings, no escaping needed).
func deny(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + msg + `","code":"` + code + `"}`))
}
