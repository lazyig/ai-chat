package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// ContentSecurityPolicy is sent with every SPA response. There are no inline
// scripts (the pre-paint theme script is /theme-init.js). Inline styles are
// allowed because KaTeX positions glyphs with style attributes. Images are
// limited to same-origin (attachments), data: URLs and blob: URLs (previews
// of pending uploads); remote images in model output are never loaded.
// Frames are same-origin only: the Gemini Search Suggestions document
// (/api/messages/{id}/search-suggestion, its own CSP).
const ContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; " +
	"frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

// BuildID reads the SPA build id (build-id.txt written by the Vite build),
// or "" when the bundle has none.
func BuildID(fsys fs.FS) string {
	b, err := fs.ReadFile(fsys, "build-id.txt")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// SPAHandler serves the built single-page app from fsys (rooted at the Vite
// output directory). Only ETags are computed up front; file contents are
// streamed from fsys on demand (embed.FS data lives in the binary's read-only
// segment, so this avoids copying the bundle onto the heap).
//
//   - existing files are served; anything under assets/ (Vite's hashed
//     output) is cached forever, everything else must revalidate (ETag);
//   - unknown paths without a file extension fall back to index.html so the
//     client router can handle /c/:id;
//   - unknown paths that look like files (have an extension) return 404.
//
// If the frontend has not been built (no index.html), a short placeholder
// page is served instead.
func SPAHandler(fsys fs.FS) http.Handler {
	etags := map[string]string{}
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		f, err := fsys.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return nil
		}
		etags[p] = `"` + hex.EncodeToString(h.Sum(nil)[:8]) + `"`
		return nil
	})
	_, built := etags["index.html"]
	if !built {
		etags["index.html"] = `"placeholder"`
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		etag, ok := etags[name]
		if !ok {
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
			name, etag = "index.html", etags["index.html"]
		}
		h := w.Header()
		h.Set("Content-Security-Policy", ContentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(name, "assets/") {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		if name == "index.html" {
			h.Set("X-Frame-Options", "DENY")
		}
		h.Set("ETag", etag)
		if name == "index.html" && !built {
			http.ServeContent(w, r, name, time.Time{}, strings.NewReader(placeholderHTML))
			return
		}
		f, err := fsys.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		rs, ok := f.(io.ReadSeeker)
		if !ok { // not the case for embed.FS; fall back to buffering
			b, err := io.ReadAll(f)
			if err != nil {
				http.Error(w, "read error", http.StatusInternalServerError)
				return
			}
			rs = bytes.NewReader(b)
		}
		http.ServeContent(w, r, name, time.Time{}, rs)
	})
}

const placeholderHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>ai-chat</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 16px">
<h1>ai-chat</h1><p>The frontend has not been built into this binary. Run <code>make web</code> and rebuild, or use the Vite dev server (<code>make dev</code>).</p>
</body></html>
`

// ShareIndexHandler serves index.html for the share pages /s/{lid}
// (design 1.2): never cached (no-store, no ETag), no referrer, not indexed,
// the SPA's CSP.
func ShareIndexHandler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", ContentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cache-Control", "no-store")
		b, err := fs.ReadFile(fsys, "index.html")
		if err != nil {
			b = []byte(placeholderHTML)
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
	})
}
