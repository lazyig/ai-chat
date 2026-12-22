package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"ai-chat/internal/auth"
)

// Root routing (docs/share-links-design.md 1.3): the root handler splits by
// path only — never by a header. The public chain serves /s/..., the guest
// API /api/guest/... and the static files; everything else goes through
// the owner chain: route marker -> owner auth -> CSRF guard -> owner mux.
// The guest chain (GuestHandler) never consults owner auth.

// RouteOwner / RoutePublic are the values of the route marker header the
// gateway rules set.
const (
	RouteOwner  = "owner"
	RoutePublic = "public"
)

// RootConfig assembles the root handler.
type RootConfig struct {
	// Owner is the owner mux (/api/*, /api/share/*, the SPA).
	Owner http.Handler
	// Public is the public chain (GuestHandler).
	Public http.Handler
	// Auth configures the owner chain's identity check.
	Auth auth.Options
	// RouteHeader (X-AI-Chat-Route) and RouteHeaderRequired: see
	// RouteMarker.
	RouteHeader         string
	RouteHeaderRequired bool
}

// NewRoot returns the root handler. Before branching it rejects encoded
// separators (%2F, %5C: 400) and cleans the path; the cleaned path is what
// both the branch and the muxes match.
func NewRoot(c RootConfig) http.Handler {
	owner := RouteMarker(c.RouteHeader, c.RouteHeaderRequired)(auth.Middleware(c.Auth)(RequireSameOrigin(c.Owner)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		esc := strings.ToLower(r.URL.EscapedPath())
		if strings.Contains(esc, "%2f") || strings.Contains(esc, "%5c") || strings.ContainsRune(r.URL.Path, '\\') {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid path")
			return
		}
		r.URL.Path = cleanPath(r.URL.Path)
		r.URL.RawPath = ""
		if IsPublicPath(r.URL.Path) {
			c.Public.ServeHTTP(w, r)
			return
		}
		owner.ServeHTTP(w, r)
	})
}

// cleanPath is path.Clean of p (rooted), keeping a trailing slash.
func cleanPath(p string) string {
	if p == "" {
		return "/"
	}
	c := path.Clean("/" + p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c
}

// PrivacyPath is the privacy policy (web/public/privacy.html): public, so
// the app's sign-in screen and the Play listing can link to it.
const PrivacyPath = "/privacy"

// servePrivacy serves the operator's own policy (PRIVACY_FILE) with the
// headers of the static files.
func servePrivacy(w http.ResponseWriter, r *http.Request, html []byte) {
	sum := sha256.Sum256(html)
	h := w.Header()
	h.Set("Content-Security-Policy", ContentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(html))
}

// PublicStaticFiles are the static files served without owner auth (the
// bundle holds no secrets).
var PublicStaticFiles = []string{"/share-init.js", "/theme-init.js", "/favicon.svg"}

// IsPublicPath reports the paths of the public chain (case-sensitive,
// whole path elements).
func IsPublicPath(p string) bool {
	switch {
	case p == "/s", strings.HasPrefix(p, "/s/"):
		return true
	case p == "/api/guest", strings.HasPrefix(p, "/api/guest/"):
		return true
	case strings.HasPrefix(p, "/assets/"):
		return true
	case p == PrivacyPath:
		return true
	}
	for _, f := range PublicStaticFiles {
		if p == f {
			return true
		}
	}
	return false
}

// RouteMarker is the owner chain's route assertion (design 1.3): if any
// value of the header says public, the request came in through the public
// gateway rule and is answered 404 (always). With required, only exactly
// one header value "owner" passes (403 otherwise). It is a configuration
// assertion (every gateway rule overwrites the header), not
// authentication.
func RouteMarker(header string, required bool) func(http.Handler) http.Handler {
	if header == "" {
		header = "X-AI-Chat-Route"
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			vals := r.Header.Values(header)
			var parts []string
			for _, v := range vals {
				for _, p := range strings.Split(v, ",") {
					parts = append(parts, p)
					if strings.EqualFold(strings.TrimSpace(p), RoutePublic) {
						slog.WarnContext(r.Context(), "route marker: public request on an owner path", "path", r.URL.Path)
						writeError(w, http.StatusNotFound, CodeNotFound, "not found")
						return
					}
				}
			}
			if required && (len(parts) != 1 || parts[0] != RouteOwner) {
				slog.WarnContext(r.Context(), "route marker: owner marker missing or malformed", "path", r.URL.Path, "values", len(parts))
				writeError(w, http.StatusForbidden, CodeForbidden, "forbidden")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// identityHeaders are the proxy identity headers a guest request never
// carries (removed by the gateway's public rule, and again here).
var identityHeaders = []string{
	"X-Auth-Request-Email", "X-Auth-Request-User", "X-Auth-Request-Preferred-Username", "X-Auth-Request-Groups",
	"X-Forwarded-Email", "X-Forwarded-User", "Authorization",
}

// stripIdentity removes every identity header (and the configured owner
// header) before the guest chain sees the request.
func stripIdentity(authHeader string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range identityHeaders {
			r.Header.Del(h)
		}
		if authHeader != "" {
			r.Header.Del(authHeader)
		}
		next.ServeHTTP(w, r)
	})
}
