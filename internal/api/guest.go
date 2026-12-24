package api

// The guest chain (docs/share-links-design.md 1.3, 1.5, 7.3). Files named
// guest*.go must not import ai-chat/internal/auth: the guest chain never
// consults owner authentication (architecture test).

import (
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// guestCtx is a verified guest request: its session and link.
type guestCtx struct {
	db.GuestAuth
}

// scope is the guest's data scope.
func (g *guestCtx) scope() db.Scope { return db.SessionScope(g.SessionID, g.LinkID) }

// shareSPAPath: /s/{lid} and /s/{lid}/c/{conversation id} (design 8.1).
var shareSPAPath = regexp.MustCompile(`^/s/[a-z2-7]{12}(/c/[0-9a-f-]{36})?/?$`)

// GuestHandler is the public chain: identity headers removed, then the
// guest mux: the share pages, the public static files and the guest API
// (same-origin guard, IP limit, no-store; see guestAPI). Its catch-all is
// 404. Owner authentication is never consulted.
func (s *Server) GuestHandler(spa fs.FS) http.Handler {
	mux := http.NewServeMux()
	static := SPAHandler(spa)
	index := ShareIndexHandler(spa)
	mux.HandleFunc("GET /s/", func(w http.ResponseWriter, r *http.Request) {
		if !shareSPAPath.MatchString(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		index.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /s", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	})
	mux.Handle("GET /assets/", static)
	for _, f := range PublicStaticFiles {
		mux.Handle("GET "+f, static)
	}
	mux.HandleFunc("GET "+PrivacyPath, func(w http.ResponseWriter, r *http.Request) {
		if len(s.opts.PrivacyHTML) > 0 {
			servePrivacy(w, r, s.opts.PrivacyHTML)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/privacy.html"
		static.ServeHTTP(w, r2)
	})
	mux.Handle("/api/guest/", s.guestAPI())
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	})
	return stripIdentity(s.opts.Share.AuthHeader, mux)
}

// guestAPI serves /api/guest/{lid}/...: every response no-store; 404
// share_unavailable while SHARE_LINKS is off, 404 link_not_found for a
// malformed lid; the same-origin guard (uploads: X-AI-Chat-Upload); the
// per-IP request limit.
func (s *Server) guestAPI() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+appSessionPath, s.handleAppSession)
	const b = "/api/guest/{lid}"
	mux.HandleFunc("POST "+b+"/session", s.handleGuestExchange)
	mux.HandleFunc("DELETE "+b+"/session", s.handleGuestLogout)
	mux.HandleFunc("GET "+b+"/me", s.withGuest(s.handleGuestMe))
	mux.HandleFunc("PATCH "+b+"/me", s.withGuest(s.handleGuestPatchMe))
	mux.HandleFunc("GET "+b+"/models", s.withGuest(s.handleGuestModels))
	mux.HandleFunc("GET "+b+"/quota", s.withGuest(s.handleGuestQuota))
	mux.HandleFunc("GET "+b+"/conversations", s.withGuest(s.handleGuestListConversations))
	mux.HandleFunc("POST "+b+"/conversations", s.withGuest(s.handleGuestCreateConversation))
	mux.HandleFunc("GET "+b+"/conversations/{id}", s.withGuest(s.handleGuestGetConversation))
	mux.HandleFunc("PATCH "+b+"/conversations/{id}", s.withGuest(s.handleGuestPatchConversation))
	mux.HandleFunc("DELETE "+b+"/conversations/{id}", s.withGuest(s.handleGuestDeleteConversation))
	mux.HandleFunc("POST "+b+"/conversations/{id}/messages", s.withGuest(s.handleGuestSend))
	mux.HandleFunc("POST "+b+"/conversations/{id}/regenerate", s.withGuest(s.handleGuestRegenerate))
	mux.HandleFunc("POST "+b+"/conversations/{id}/edit", s.withGuest(s.handleGuestEdit))
	mux.HandleFunc("POST "+b+"/conversations/{id}/stop", s.withGuest(s.handleGuestStop))
	mux.HandleFunc("POST "+b+"/attachments", s.withGuest(s.handleGuestUpload))
	mux.HandleFunc("GET "+b+"/attachments/{id}", s.withGuest(s.handleGuestServeAttachment))
	mux.HandleFunc("GET "+b+"/messages/{id}/search-suggestion", s.withGuest(s.handleGuestSearchSuggestion))
	mux.HandleFunc("/api/guest/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, CodeNotFound, "not found")
	})
	isUpload := func(r *http.Request) bool {
		lid, rest, ok := splitGuestPath(r.URL.Path)
		return ok && share.ValidLID(lid) && rest == "/attachments"
	}
	guarded := sameOrigin(mux, "/api/guest/", isUpload)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.opts.Share.Enabled {
			writeError(w, http.StatusNotFound, CodeShareUnavailable, "공유를 사용할 수 없습니다")
			return
		}
		lid, _, ok := splitGuestPath(r.URL.Path)
		if (!ok || !share.ValidLID(lid)) && r.URL.Path != appSessionPath {
			writeError(w, http.StatusNotFound, CodeLinkNotFound, "링크를 찾을 수 없습니다")
			return
		}
		if ok, retry := s.limits.requests.allow(limitKey(r, s.opts.Share.TrustedProxies, s.opts.Share.IPv6PrefixBits)); !ok {
			rateLimited(w, "ip", retry)
			return
		}
		// Guest requests other than turn streams (their own slots) take a
		// guest database slot per database call (guest_slots.go).
		if !isTurnPath(r) {
			r = r.WithContext(withGuestSlots(r.Context()))
		}
		guarded.ServeHTTP(w, r)
	})
}

// isTurnPath reports the turn endpoints (G12–G14), admitted by the
// generation slots instead.
func isTurnPath(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	_, rest, _ := splitGuestPath(r.URL.Path)
	return strings.HasPrefix(rest, "/conversations/") &&
		(strings.HasSuffix(rest, "/messages") || strings.HasSuffix(rest, "/regenerate") || strings.HasSuffix(rest, "/edit"))
}

// splitGuestPath splits /api/guest/{lid}{rest}.
func splitGuestPath(p string) (lid, rest string, ok bool) {
	after, found := strings.CutPrefix(p, "/api/guest/")
	if !found {
		return "", "", false
	}
	lid, rest, _ = strings.Cut(after, "/")
	if rest != "" {
		rest = "/" + rest
	}
	return lid, rest, lid != ""
}

func rateLimited(w http.ResponseWriter, scope string, retry int) {
	w.Header().Set("Retry-After", strconv.Itoa(retry))
	writeErrorDetail(w, http.StatusTooManyRequests, CodeRateLimited, "요청이 너무 잦습니다. 잠시 후 다시 시도하세요",
		map[string]any{"scope": scope, "retry_after": retry})
}

// --- cookies (design 1.5) -----------------------------------------------------

// guestCookieName is the per-link cookie: __Host-aichat_g_{lid} (no Domain,
// Path=/, Secure), or aichat_g_{lid} only with SHARE_DEV on plain http.
func (s *Server) guestCookieName(r *http.Request, lid string) (name string, secure bool) {
	if s.opts.Share.Dev && r.TLS == nil {
		return "aichat_g_" + lid, false
	}
	return "__Host-aichat_g_" + lid, true
}

// guestCookies returns the values of this link's cookie in the request.
func (s *Server) guestCookies(r *http.Request, lid string) []string {
	name, _ := s.guestCookieName(r, lid)
	var out []string
	for _, c := range r.Cookies() {
		if c.Name == name {
			out = append(out, c.Value)
		}
	}
	return out
}

func (s *Server) setGuestCookie(w http.ResponseWriter, r *http.Request, lid, value string, maxAge time.Duration) {
	name, secure := s.guestCookieName(r, lid)
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: secure, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: max(1, int(maxAge/time.Second))})
}

// clearGuestCookie deletes the cookie (same name, Path=/, Secure, Max-Age=0).
func (s *Server) clearGuestCookie(w http.ResponseWriter, r *http.Request, lid string) {
	name, secure := s.guestCookieName(r, lid)
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", Secure: secure, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

// withGuest verifies the guest session cookie of the request's link and
// passes the session on. Missing, unknown, duplicated or another link's
// cookie: 401 guest_session_required.
func (s *Server) withGuest(h func(http.ResponseWriter, *http.Request, *guestCtx)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		lid := r.PathValue("lid")
		vals := s.guestCookies(r, lid)
		switch {
		case len(vals) > 1:
			s.clearGuestCookie(w, r, lid)
			fallthrough
		case len(vals) == 0, !share.ValidSecret(vals[0]):
			writeError(w, http.StatusUnauthorized, CodeGuestSessionRequired, "처음 받은 링크를 다시 열어 주세요")
			return
		}
		a, err := s.store.AuthenticateGuest(r.Context(), lid, share.Hash(vals[0]))
		if err != nil {
			if errors.Is(err, db.ErrGuestSessionRequired) {
				s.clearGuestCookie(w, r, lid)
			}
			if !shareError(w, err, http.StatusForbidden) {
				storeError(w, r, err)
			}
			return
		}
		s.renewDevice(w, r, a, vals[0])
		h(w, r, &guestCtx{GuestAuth: a})
	}
}

// --- G1, G2: token exchange ---------------------------------------------------

type guestLinkJSON struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	Welcome   string     `json:"welcome"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type guestSessionJSON struct {
	DisplayName string    `json:"display_name"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func guestLinkView(lid, label string, p share.Policy, exp *time.Time) guestLinkJSON {
	if exp != nil {
		t := exp.UTC()
		exp = &t
	}
	return guestLinkJSON{ID: lid, Label: label, Welcome: p.Welcome, ExpiresAt: exp}
}

func guestSessionView(g db.GuestSession) guestSessionJSON {
	return guestSessionJSON{DisplayName: g.DisplayName, CreatedAt: g.CreatedAt.UTC(), ExpiresAt: g.ExpiresAt.UTC()}
}

// maxDisplayNameRunes caps a guest display name.
const maxDisplayNameRunes = 40

// cleanDisplayName normalizes a display name (NFC, control characters
// removed, trimmed); ok=false if it is empty or too long.
func cleanDisplayName(s string) (string, bool) {
	s = norm.NFC.String(s)
	s = strings.Map(func(r rune) rune {
		// Control and format characters (bidi overrides, zero-width) are
		// dropped: the name is shown to the owner.
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	return s, n >= 1 && n <= maxDisplayNameRunes
}

type exchangeRequest struct {
	Secret      string  `json:"secret"`
	DisplayName *string `json:"display_name"`
}

// exchangeBodyMax bounds the exchange request body (a secret and a name).
const exchangeBodyMax = 4 << 10

// handleGuestExchange (G1) exchanges the link secret for a guest session
// cookie, or reuses the live session of a valid cookie (200).
func (s *Server) handleGuestExchange(w http.ResponseWriter, r *http.Request) {
	lid := r.PathValue("lid")
	ip := ipKey(r, s.opts.Share.TrustedProxies)
	key := limitKey(r, s.opts.Share.TrustedProxies, s.opts.Share.IPv6PrefixBits)
	if ok, retry := s.limits.exchanges.allow(key); !ok {
		slog.WarnContext(r.Context(), "guest exchange rate limited", "client_ip", ip)
		rateLimited(w, "ip", retry)
		return
	}
	var in exchangeRequest
	// A tiny body, read before any database work.
	r.Body = http.MaxBytesReader(w, r.Body, exchangeBodyMax)
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	name := ""
	if in.DisplayName != nil && strings.TrimSpace(*in.DisplayName) != "" {
		var ok bool
		if name, ok = cleanDisplayName(*in.DisplayName); !ok {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "display_name must be 1-40 characters")
			return
		}
	}
	if !share.ValidSecret(in.Secret) {
		// A malformed secret is a wrong one (same answer as an unknown link).
		writeError(w, http.StatusNotFound, CodeLinkNotFound, "링크를 찾을 수 없습니다")
		return
	}
	link, err := s.store.VerifyLinkSecret(r.Context(), lid, in.Secret)
	if err != nil {
		if !shareError(w, err, http.StatusForbidden) {
			storeError(w, r, err)
		}
		return
	}
	if link.App {
		// The person signs in with their Google account (one session for
		// all their devices); a secret exchange would start another.
		writeError(w, http.StatusForbidden, CodeAppOnly, "이 링크는 앱에서 Google 계정으로 로그인해 사용합니다")
		return
	}
	// A valid cookie of this link's live session is reused.
	if vals := s.guestCookies(r, lid); len(vals) == 1 && share.ValidSecret(vals[0]) {
		a, err := s.store.AuthenticateGuest(r.Context(), lid, share.Hash(vals[0]))
		if errors.Is(err, db.ErrSessionRevoked) {
			// A revoked session cannot rejoin with the same browser (fresh
			// session quotas); the owner evicts for good by rotating.
			shareError(w, err, http.StatusForbidden)
			return
		}
		if err == nil && a.LinkID == link.ID {
			sess := a.Session
			if name != "" && name != sess.DisplayName {
				if g, err := s.store.SetSessionDisplayName(r.Context(), a.SessionID, a.LinkID, name); err == nil {
					sess = g
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"link": guestLinkView(lid, link.Label, link.Policy, link.ExpiresAt), "session": guestSessionView(sess)})
			return
		}
	}
	if ok, retry := s.limits.sessions.allow(key); !ok {
		slog.WarnContext(r.Context(), "guest session creation rate limited", "client_ip", ip)
		rateLimited(w, "ip", retry)
		return
	}
	secret := share.NewSecret()
	sess, err := s.store.CreateGuestSession(r.Context(), link.ID, in.Secret, share.Hash(secret), name, s.opts.Share.SessionTTL, s.opts.Share.LinkSessionsPerHour)
	if err != nil {
		if !shareError(w, err, http.StatusForbidden) {
			storeError(w, r, err)
		}
		return
	}
	s.setGuestCookie(w, r, lid, secret, time.Until(sess.ExpiresAt))
	slog.InfoContext(r.Context(), "guest session created", "link", link.ID, "client_ip", ip)
	writeJSON(w, http.StatusCreated, map[string]any{"link": guestLinkView(lid, link.Label, link.Policy, link.ExpiresAt), "session": guestSessionView(sess)})
}

// handleGuestLogout (G2) deletes the cookie (204 even without one).
func (s *Server) handleGuestLogout(w http.ResponseWriter, r *http.Request) {
	lid := r.PathValue("lid")
	// An app device signs out for good (its credential is revoked); a
	// share link session only loses the cookie (the link opens it again).
	if vals := s.guestCookies(r, lid); len(vals) == 1 && share.ValidSecret(vals[0]) {
		if _, err := s.store.SignOutDevice(r.Context(), lid, share.Hash(vals[0])); err != nil {
			slog.WarnContext(r.Context(), "sign out app device", "err", err)
		}
	}
	s.clearGuestCookie(w, r, lid)
	w.WriteHeader(http.StatusNoContent)
}

// --- G3–G6 -----------------------------------------------------------------------

// guestPolicyView is GuestPolicyView (design 7.2): the policy cut by guest
// enforceability; per-model capabilities come with /models.
type guestPolicyView struct {
	GuestCanChooseModel      bool              `json:"guest_can_choose_model"`
	Regenerate               bool              `json:"regenerate"`
	Edit                     bool              `json:"edit"`
	DeleteConversations      bool              `json:"delete_conversations"`
	MaxMessageChars          int64             `json:"max_message_chars"`
	MaxAttachmentsPerMessage int64             `json:"max_attachments_per_message"`
	MaxOutputTokens          int64             `json:"max_output_tokens"`
	Features                 guestFeaturesView `json:"features"`
}

type guestFeaturesView struct {
	Attachments     bool     `json:"attachments"`
	AttachmentTypes []string `json:"attachment_types"`
	WebSearch       bool     `json:"web_search"`
	WebFetch        bool     `json:"web_fetch"`
	CodeExecution   bool     `json:"code_execution"`
	ShowThinking    bool     `json:"show_thinking"`
	MaxEffort       string   `json:"max_effort"`
	Fast            bool     `json:"fast"`
}

func (s *Server) guestPolicy(p share.Policy) guestPolicyView {
	// A tool is offered if some allowed model can enforce it for guests.
	var anyTools share.Tools
	for _, m := range p.Models.Allowed {
		if pr, ok := s.providers.Get(m.Provider); ok {
			t := share.EffectiveTools(p, m.Provider, provider.CapsOf(pr, m.Model))
			anyTools.WebSearch = anyTools.WebSearch || t.WebSearch
			anyTools.WebFetch = anyTools.WebFetch || t.WebFetch
			anyTools.CodeExecution = anyTools.CodeExecution || t.CodeExecution
		}
	}
	types := slices.Clone(p.Features.AttachmentTypes)
	if types == nil {
		types = []string{}
	}
	f := p.Features
	return guestPolicyView{
		GuestCanChooseModel: p.Models.GuestCanChoose, Regenerate: f.Regenerate, Edit: f.Edit, DeleteConversations: f.DeleteConversations,
		MaxMessageChars: p.Limits.Turn.MaxMessageChars, MaxAttachmentsPerMessage: min(f.MaxAttachmentsPerMessage, int64(s.opts.Attach.MaxPerMessage)),
		MaxOutputTokens: p.Limits.Turn.MaxOutputTokens,
		Features: guestFeaturesView{Attachments: f.Attachments && s.AttachmentsEnabled(), AttachmentTypes: types,
			WebSearch: anyTools.WebSearch, WebFetch: anyTools.WebFetch, CodeExecution: anyTools.CodeExecution,
			ShowThinking: f.ShowThinking, MaxEffort: f.MaxEffort, Fast: f.Fast},
	}
}

// guestQuota reads the guest's quota (nil if it cannot be read).
func (s *Server) guestQuota(r *http.Request, sessionID, linkID string) *share.Quota {
	q, err := s.store.GuestQuota(r.Context(), sessionID, linkID)
	if err != nil {
		slog.WarnContext(r.Context(), "read guest quota", "err", err)
		return nil
	}
	return &q
}

// handleGuestMe (G3).
func (s *Server) handleGuestMe(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	q, err := s.store.GuestQuota(r.Context(), g.SessionID, g.LinkID)
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"link":    guestLinkView(g.PublicID, g.Label, g.Policy, g.LinkExpiresAt),
		"session": guestSessionView(g.Session),
		"policy":  s.guestPolicy(g.Policy),
		"quota":   q,
		"build":   s.opts.BuildID,
	})
}

// handleGuestPatchMe (G4) sets or clears the display name.
func (s *Server) handleGuestPatchMe(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	var in struct {
		DisplayName string `json:"display_name"`
	}
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	// An empty (or blank) name clears it, like leaving it out at exchange.
	name := ""
	if strings.TrimSpace(in.DisplayName) != "" {
		var ok bool
		if name, ok = cleanDisplayName(in.DisplayName); !ok {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "display_name must be at most 40 characters (empty clears it)")
			return
		}
	}
	sess, err := s.store.SetSessionDisplayName(r.Context(), g.SessionID, g.LinkID, name)
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, guestSessionView(sess))
}

// handleGuestQuota (G6).
func (s *Server) handleGuestQuota(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	q, err := s.store.GuestQuota(r.Context(), g.SessionID, g.LinkID)
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

// guestProviderUsable requires an exact counter for providers without a safe
// guest input bound. Other providers retain the existing quota checks.
func guestProviderUsable(p provider.Provider) bool {
	if !share.GuestNeedsExactInput(p.ID()) {
		return true
	}
	_, ok := p.(provider.InputCounter)
	return ok
}

// usableModels are the policy's allowed models whose provider is enabled
// (a model missing from the live listing stays usable, like the owner's).
func (s *Server) usableModels(p share.Policy) []share.ModelRef {
	var out []share.ModelRef
	for _, m := range p.Models.Allowed {
		if pr, ok := s.providers.Get(m.Provider); ok && guestProviderUsable(pr) {
			out = append(out, m)
		}
	}
	return out
}

// guestDefaultModel is the model of a new guest conversation: the policy
// default if usable, else the first usable allowed model.
func (s *Server) guestDefaultModel(p share.Policy) (share.ModelRef, bool) {
	usable := s.usableModels(p)
	if slices.Contains(usable, p.Models.Default) {
		return p.Models.Default, true
	}
	if len(usable) > 0 {
		return usable[0], true
	}
	return share.ModelRef{}, false
}

// handleGuestModels (G5): /api/models' shape, providers and models cut to
// the policy, capabilities cut to the policy and guest enforcement.
func (s *Server) handleGuestModels(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	p := g.Policy
	ps := []providerJSON{}
	for _, pr := range s.providers.List() {
		if !guestProviderUsable(pr) {
			continue
		}
		var ms []provider.Model
		listed := map[string]provider.Model{}
		for _, m := range pr.Models() {
			listed[m.ID] = m
		}
		for _, a := range p.Models.Allowed {
			if a.Provider != pr.ID() {
				continue
			}
			m, ok := listed[a.Model]
			if !ok {
				m = provider.Model{ID: a.Model, Name: a.Model}
			}
			c := share.GuestCaps(p, pr.ID(), provider.CapsOf(pr, a.Model))
			if c.Efforts == nil {
				c.Efforts = []string{}
			}
			m.Caps = &c
			ms = append(ms, m)
		}
		if len(ms) == 0 {
			continue
		}
		pj := providerJSON{ID: pr.ID(), Name: pr.Name(), Models: ms}
		if fn, ok := pr.(provider.FullNamer); ok {
			pj.FullName = fn.FullName()
		}
		ps = append(ps, pj)
	}
	def, _ := s.guestDefaultModel(p)
	a := s.opts.Attach
	mimes := []string{}
	for _, m := range blob.MIMETypes {
		if p.Features.AllowsAttachment(share.GroupOfKind(blob.KindOf(m))) {
			mimes = append(mimes, m)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": ps,
		"default":   map[string]string{"provider": def.Provider, "model": def.Model},
		"build":     s.opts.BuildID,
		"limits": map[string]any{
			"attachments":       s.AttachmentsEnabled() && p.Features.Attachments && len(mimes) > 0,
			"image_max_bytes":   a.ImageMaxBytes,
			"pdf_max_bytes":     a.PDFMaxBytes,
			"text_max_bytes":    a.TextMaxBytes,
			"file_max_bytes":    a.FileMaxBytes,
			"max_per_message":   min(int64(a.MaxPerMessage), p.Features.MaxAttachmentsPerMessage),
			"message_max_bytes": a.MessageMaxBytes,
			"mime_types":        mimes,
		},
	})
}
