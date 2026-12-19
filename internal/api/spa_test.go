package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAHandler(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html><title>app</title>")},
		"favicon.svg":          {Data: []byte("<svg/>")},
		"assets/index-abc1.js": {Data: []byte("console.log(1)")},
		".gitkeep":             {Data: nil},
	}
	h := SPAHandler(fsys)
	get := func(p string, hdr ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", p, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	tests := []struct {
		path, wantBody, wantCache string
		wantCode                  int
	}{
		{"/", "<!doctype html>", "no-cache", 200},
		{"/index.html", "<!doctype html>", "no-cache", 200},
		{"/c/123e4567-e89b-12d3-a456-426614174000", "<!doctype html>", "no-cache", 200},
		{"/assets/index-abc1.js", "console.log", "public, max-age=31536000, immutable", 200},
		{"/favicon.svg", "<svg/>", "no-cache", 200},
		{"/assets/missing.js", "", "", 404},
		{"/.gitkeep", "", "", 404},
		{"/../../etc/passwd", "<!doctype html>", "no-cache", 200}, // cleaned, never escapes fsys
	}
	for _, tt := range tests {
		rec := get(tt.path)
		if rec.Code != tt.wantCode {
			t.Errorf("%s: code %d want %d", tt.path, rec.Code, tt.wantCode)
			continue
		}
		if tt.wantCode != 200 {
			continue
		}
		if !strings.Contains(rec.Body.String(), tt.wantBody) {
			t.Errorf("%s: body %q", tt.path, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != tt.wantCache {
			t.Errorf("%s: cache %q want %q", tt.path, got, tt.wantCache)
		}
	}

	for _, p := range []string{"/", "/c/x", "/assets/index-abc1.js"} {
		h := get(p).Header()
		if h.Get("Content-Security-Policy") != ContentSecurityPolicy || h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing security headers: %v", p, h)
		}
	}
	if !strings.Contains(ContentSecurityPolicy, "script-src 'self';") || strings.Contains(ContentSecurityPolicy, "unsafe-eval") {
		t.Errorf("unexpected CSP: %s", ContentSecurityPolicy)
	}

	if ct := get("/assets/index-abc1.js").Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("js content-type = %q", ct)
	}
	etag := get("/").Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	if rec := get("/", "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Errorf("conditional GET = %d", rec.Code)
	}

	req := httptest.NewRequest("POST", "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", rec.Code)
	}
}

func TestSPAHandlerPlaceholder(t *testing.T) {
	h := SPAHandler(fstest.MapFS{".gitkeep": {}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/c/x", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "make web") {
		t.Fatalf("placeholder: %d %q", rec.Code, rec.Body.String())
	}
}
