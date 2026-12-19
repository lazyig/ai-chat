package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// SuggestionCSP is the policy of the Search Suggestions document: Google's
// rendered HTML must be shown as is (inline styles, inline SVG, gstatic
// images), sandboxed without scripts or same-origin access; links open in a
// new tab (allow-popups, <base target=_blank>). Only this app may frame it.
const SuggestionCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src https://www.gstatic.com https://*.gstatic.com; " +
	"frame-ancestors 'self'; sandbox allow-popups allow-popups-to-escape-sandbox"

// handleSearchSuggestion serves the Google Search Suggestions of a grounded
// Gemini answer (design 5.3):
//
//	GET /api/messages/{id}/search-suggestion -> text/html
//
// The SPA shows it in a sandboxed iframe under the message's sources. It
// is a separate document because srcdoc would inherit the SPA's CSP.
func (s *Server) handleSearchSuggestion(w http.ResponseWriter, r *http.Request) {
	s.searchSuggestion(w, r, db.OwnerScope(), false)
}

// searchSuggestion serves the suggestions of a message of the scope;
// guest responses are never cached.
func (s *Server) searchSuggestion(w http.ResponseWriter, r *http.Request, scope db.Scope, guest bool) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	parts, err := s.store.GetMessageParts(r.Context(), scope, id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such message")
		return
	}
	if err != nil {
		storeError(w, r, err)
		return
	}
	var html string
	if raw := db.PrivatePartField(parts, db.PartSources, provider.SearchEntryPointKey); raw != nil {
		_ = json.Unmarshal(raw, &html)
	}
	if strings.TrimSpace(html) == "" {
		writeError(w, http.StatusNotFound, CodeNotFound, "this message has no search suggestions")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", SuggestionCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, max-age=3600")
	if guest {
		h.Set("Cache-Control", "no-store")
	}
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><meta name="color-scheme" content="light dark"><base target="_blank">` +
		`<style>html,body{margin:0;padding:0;background:transparent;overflow:hidden}</style></head><body>` +
		html + `</body></html>`))
}
