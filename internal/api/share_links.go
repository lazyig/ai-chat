package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"ai-chat/internal/db"
	"ai-chat/internal/share"
)

// --- links ---------------------------------------------------------------------------

type linkJSON struct {
	ID            string          `json:"id"`
	PublicID      string          `json:"public_id"`
	Label         string          `json:"label"`
	Note          string          `json:"note"`
	State         string          `json:"state"`
	TemplateID    *string         `json:"template_id"`
	Policy        json.RawMessage `json:"policy"`
	PolicyVersion int             `json:"policy_version"`
	ExpiresAt     *time.Time      `json:"expires_at"`
	RevokedAt     *time.Time      `json:"revoked_at"`
	PurgeAfter    *time.Time      `json:"purge_after"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	LastUsedAt    *time.Time      `json:"last_used_at"`
	Quota         share.Quota     `json:"quota"`
	Warnings      []string        `json:"warnings"`
	// AppEmail: an app user's link (signed in with this Google account);
	// AppBound: the account signed in at least once.
	AppEmail *string `json:"app_email"`
	AppBound bool    `json:"app_bound"`
}

// linkView is the owner's Link; warnings re-check the stored policy against
// the server as it is now (e.g. a model that went away).
func (s *Server) linkView(ctx context.Context, l db.Link) linkJSON {
	return linkViewEnv(l, s.policyEnv(ctx))
}

func linkViewEnv(l db.Link, env share.Env) linkJSON {
	v := linkJSON{ID: l.ID, PublicID: l.PublicID, Label: l.Label, Note: l.Note, State: l.DisplayState(time.Now()), TemplateID: l.TemplateID,
		Policy: l.Policy, PolicyVersion: l.PolicyVersion, ExpiresAt: utcp(l.ExpiresAt), RevokedAt: utcp(l.RevokedAt), PurgeAfter: utcp(l.PurgeAfter),
		CreatedAt: l.CreatedAt.UTC(), UpdatedAt: l.UpdatedAt.UTC(), LastUsedAt: utcp(l.LastUsedAt), Warnings: []string{},
		AppEmail: l.AppEmail, AppBound: l.AppBound}
	pol, err := share.ParseStored(l.Policy)
	if err == nil {
		v.Quota = share.QuotaOf(pol, l.Counters, nil, l.ExpiresAt)
	}
	if _, warnings, err := share.Normalize(l.Policy, env, share.ForLink); err != nil {
		var ve *share.ValidationError
		if errors.As(err, &ve) {
			for _, e := range ve.Errors {
				v.Warnings = append(v.Warnings, e.Path+": "+e.Message)
			}
		}
	} else {
		v.Warnings = warnings
	}
	return v
}

func (s *Server) handleListLinks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	switch state {
	case "", "all", db.LinkActive, db.LinkExpired, db.LinkRevoked, db.LinkDeleting:
	default:
		writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid state")
		return
	}
	var after *db.LinkCursor
	if v := q.Get("cursor"); v != "" {
		c, ok := decodeTimeCursor(v)
		if !ok {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid cursor")
			return
		}
		after = c
	}
	ls, err := s.store.ListLinks(r.Context(), state, linkPage+1, after)
	if err != nil {
		storeError(w, r, err)
		return
	}
	var next *string
	if len(ls) > linkPage {
		ls = ls[:linkPage]
		c := encodeTimeCursor(ls[linkPage-1].CreatedAt, ls[linkPage-1].ID)
		next = &c
	}
	out := make([]linkJSON, 0, len(ls))
	env := s.policyEnv(r.Context())
	for _, l := range ls {
		out = append(out, linkViewEnv(l, env))
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": out, "next_cursor": next})
}

// parseExpiry reads expires_at: absent (set=false), null, or RFC 3339.
func parseExpiry(raw json.RawMessage) (t *time.Time, set bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, true, errors.New("expires_at must be an RFC 3339 time or null")
	}
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, true, errors.New("expires_at must be an RFC 3339 time or null")
	}
	v = v.UTC()
	return &v, true, nil
}

const maxLabel = 200
const maxNote = 2000

type linkInput struct {
	Label      *string         `json:"label"`
	Note       *string         `json:"note"`
	TemplateID *string         `json:"template_id"`
	Policy     json.RawMessage `json:"policy"`
	ExpiresAt  json.RawMessage `json:"expires_at"`
	// AppEmail (create only) makes the link an app user: the person signs
	// in to it with this Google account.
	AppEmail *string `json:"app_email"`
}

func sharePath(lid, secret string) string { return "/s/" + lid + "#" + secret }

func (s *Server) handleCreateLink(w http.ResponseWriter, r *http.Request) {
	var in linkInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	label, note := strings.TrimSpace(deref(in.Label)), strings.TrimSpace(deref(in.Note))
	if utf8.RuneCountInString(label) > maxLabel || utf8.RuneCountInString(note) > maxNote {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "label or note too long")
		return
	}
	if in.TemplateID != nil && *in.TemplateID != "" && !validID(strings.ToLower(*in.TemplateID)) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid template_id")
		return
	}
	var tmpl *string
	if in.TemplateID != nil && *in.TemplateID != "" {
		t := strings.ToLower(*in.TemplateID)
		tmpl = &t
	}
	exp, _, err := parseExpiry(in.ExpiresAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	var appEmail *string
	if in.AppEmail != nil && strings.TrimSpace(*in.AppEmail) != "" {
		e, ok := cleanAppEmail(*in.AppEmail)
		if !ok {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "app_email must be an email address")
			return
		}
		appEmail = &e
	}
	p, warnings, ok := s.normalizePolicy(w, r, in.Policy, share.ForLink)
	if !ok {
		return
	}
	secret := share.NewSecret()
	var l db.Link
	for attempt := 0; ; attempt++ {
		l, err = s.store.CreateLink(r.Context(), db.NewLink{PublicID: share.NewLID(), TokenHash: share.Hash(secret), Label: label, Note: note,
			TemplateID: tmpl, Policy: p.MustJSON(), ExpiresAt: exp, AppEmail: appEmail}, s.opts.Share.Retention, actor(r))
		if err == nil || attempt >= 3 || !strings.Contains(err.Error(), "23505") {
			break // a public id collision (60 random bits) is retried
		}
	}
	if errors.Is(err, db.ErrConflict) {
		writeError(w, http.StatusConflict, CodeConflict, "이 이메일의 앱 사용자가 이미 있습니다")
		return
	}
	if err != nil {
		storeError(w, r, err)
		return
	}
	// An app user's link is signed in to, not opened: no secret address.
	var path *string
	if appEmail == nil {
		p := sharePath(l.PublicID, secret)
		path = &p
	}
	writeJSON(w, http.StatusCreated, map[string]any{"link": s.linkView(r.Context(), l), "share_path": path, "warnings": warnings})
}

func (s *Server) handleGetLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	l, err := s.store.GetLink(r.Context(), id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.linkView(r.Context(), l))
}

func (s *Server) handlePatchLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	var in linkInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	if in.TemplateID != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "template_id cannot be changed")
		return
	}
	var p db.LinkPatch
	if in.Label != nil {
		v := strings.TrimSpace(*in.Label)
		if utf8.RuneCountInString(v) > maxLabel {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "label too long")
			return
		}
		p.Label = &v
	}
	if in.Note != nil {
		v := strings.TrimSpace(*in.Note)
		if utf8.RuneCountInString(v) > maxNote {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "note too long")
			return
		}
		p.Note = &v
	}
	var err error
	if p.ExpiresAt, p.SetExpiry, err = parseExpiry(in.ExpiresAt); err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	if in.Policy != nil {
		pol, _, ok := s.normalizePolicy(w, r, in.Policy, share.ForLink)
		if !ok {
			return
		}
		p.Policy = pol.MustJSON()
	}
	l, err := s.store.UpdateLink(r.Context(), id, p, s.opts.Share.Retention, actor(r))
	if err != nil {
		linkStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.linkView(r.Context(), l))
}

func (s *Server) handleRevokeLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok || !s.decodeEmpty(w, r) {
		return
	}
	l, err := s.store.RevokeLink(r.Context(), id, s.opts.Share.Retention, actor(r))
	if err != nil {
		linkStoreError(w, r, err)
		return
	}
	s.cancelGuestStreams(func(a *activeStream) bool { return a.linkID == id }, errLinkRevoked)
	writeJSON(w, http.StatusOK, s.linkView(r.Context(), l))
}

func (s *Server) handleRotateLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	var in struct {
		EndSessions bool `json:"end_sessions"`
	}
	if r.ContentLength != 0 && !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	secret := share.NewSecret()
	l, err := s.store.RotateLink(r.Context(), id, share.Hash(secret), in.EndSessions, actor(r))
	if err != nil {
		linkStoreError(w, r, err)
		return
	}
	if in.EndSessions {
		s.cancelGuestStreams(func(a *activeStream) bool { return a.linkID == id }, errLinkRevoked)
	}
	var path *string
	if l.AppEmail == nil {
		p := sharePath(l.PublicID, secret)
		path = &p
	}
	writeJSON(w, http.StatusOK, map[string]any{"link": s.linkView(r.Context(), l), "share_path": path})
}

func (s *Server) handleDeleteLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	l, err := s.store.DeleteLink(r.Context(), id, actor(r))
	if err != nil {
		linkStoreError(w, r, err)
		return
	}
	s.cancelGuestStreams(func(a *activeStream) bool { return a.linkID == id }, errLinkRevoked)
	writeJSON(w, http.StatusAccepted, s.linkView(r.Context(), l))
}

// cleanAppEmail normalizes an app user's email (trimmed, lower-case, a
// plain addr-spec); ok=false if it is not one.
func cleanAppEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) < 3 || len(s) > 254 || strings.ContainsAny(s, " \t\r\n<>\",;") {
		return "", false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || a.Name != "" {
		return "", false
	}
	local, domain, ok := strings.Cut(s, "@")
	return s, ok && local != "" && strings.Contains(domain, ".") && !strings.HasSuffix(domain, ".")
}
