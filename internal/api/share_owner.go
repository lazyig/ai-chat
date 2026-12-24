package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"ai-chat/internal/auth"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Owner share API (docs/share-links-design.md 7.4): /api/share/*, behind
// the owner chain; 404 while SHARE_LINKS is off.

func (s *Server) registerShareOwner(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.opts.Share.Enabled {
				writeError(w, http.StatusNotFound, CodeNotFound, "not found")
				return
			}
			fn(w, r)
		})
	}
	const b = "/api/share"
	h("GET "+b+"/settings", s.handleShareSettings)
	h("PUT "+b+"/settings", s.handlePutShareSettings)
	h("GET "+b+"/defaults", s.handleShareDefaults)
	h("POST "+b+"/policy/validate", s.handleValidatePolicy)
	h("GET "+b+"/templates", s.handleListTemplates)
	h("POST "+b+"/templates", s.handleCreateTemplate)
	h("PATCH "+b+"/templates/{tid}", s.handlePatchTemplate)
	h("DELETE "+b+"/templates/{tid}", s.handleDeleteTemplate)
	h("GET "+b+"/links", s.handleListLinks)
	h("POST "+b+"/links", s.handleCreateLink)
	h("GET "+b+"/links/{lid}", s.handleGetLink)
	h("PATCH "+b+"/links/{lid}", s.handlePatchLink)
	h("POST "+b+"/links/{lid}/revoke", s.handleRevokeLink)
	h("POST "+b+"/links/{lid}/rotate", s.handleRotateLink)
	h("DELETE "+b+"/links/{lid}", s.handleDeleteLink)
	h("GET "+b+"/links/{lid}/sessions", s.handleListSessions)
	h("POST "+b+"/links/{lid}/sessions/{sid}/revoke", s.handleRevokeSession)
	h("GET "+b+"/links/{lid}/devices", s.handleListDevices)
	h("POST "+b+"/links/{lid}/devices/{did}/revoke", s.handleRevokeDevice)
	h("GET "+b+"/links/{lid}/usage", s.handleLinkUsage)
	h("GET "+b+"/links/{lid}/conversations", s.handleLinkConversations)
	h("GET "+b+"/links/{lid}/conversations/{id}", s.handleLinkConversation)
	h("GET "+b+"/links/{lid}/attachments/{id}", s.handleLinkAttachment)
	h("GET "+b+"/links/{lid}/audit", s.handleLinkAudit)
	h("GET "+b+"/audit", s.handleAudit)
	h("POST "+b+"/links/{lid}/recalc", s.handleRecalcLink)
	h("GET "+b+"/credit-weights", s.handleCreditWeights)
	h("PUT "+b+"/credit-weights", s.handlePutCreditWeights)
	h("DELETE "+b+"/credit-weights", s.handleResetCreditWeights)
	h(b+"/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, CodeNotFound, "not found")
	})
}

// actor names the owner in the audit log.
func actor(r *http.Request) string { return "owner:" + auth.EmailFromContext(r.Context()) }

// policyEnv is the validation environment of the running server, with the
// current credit weight table (none if it cannot be read: no credit
// warnings).
func (s *Server) policyEnv(ctx context.Context) share.Env {
	o := s.opts.Share
	var weights *share.WeightTable
	if cw, err := s.store.GetCreditWeights(ctx); err == nil {
		weights = &cw.Table
	} else {
		slog.WarnContext(ctx, "read credit weights", "err", err)
	}
	return share.Env{
		Weights: weights,
		HasCounter: func(id string) bool {
			p, ok := s.providers.Get(id)
			if !ok {
				return false
			}
			_, c := p.(provider.InputCounter)
			return c
		},
		ProviderEnabled: func(id string) bool { _, ok := s.providers.Get(id); return ok },
		HasModel:        s.providers.HasModel,
		Caps: func(pid, model string) provider.Capabilities {
			if p, ok := s.providers.Get(pid); ok {
				return provider.CapsOf(p, model)
			}
			return provider.Capabilities{}
		},
		OutputLimit: func(pid, model string) int64 {
			if p, ok := s.providers.Get(pid); ok {
				if ol, ok := p.(provider.OutputLimiter); ok {
					return ol.OutputLimit(model)
				}
			}
			return 0
		},
		AttachmentsEnabled: s.AttachmentsEnabled(),
		ShareAttachQuota:   o.AttachQuotaBytes,
		WebSearchMaxUses:   int64(o.WebSearchMaxUses),
		WebFetchMaxUses:    int64(o.WebFetchMaxUses),
		PauseTurnMax:       int64(o.PauseTurnMax),
		MaxStreams:         int64(o.MaxStreams),
		MaxPerMessage:      int64(s.opts.Attach.MaxPerMessage),
	}
}

// normalizePolicy validates a policy; it writes the 400 invalid_policy.
func (s *Server) normalizePolicy(w http.ResponseWriter, r *http.Request, raw json.RawMessage, purpose string) (share.Policy, []string, bool) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		writeErrorDetail(w, http.StatusBadRequest, CodeInvalidPolicy, "policy is required",
			map[string]any{"errors": []share.FieldError{{Path: "", Message: "required"}}})
		return share.Policy{}, nil, false
	}
	p, warnings, err := share.Normalize(raw, s.policyEnv(r.Context()), purpose)
	if err != nil {
		var ve *share.ValidationError
		if errors.As(err, &ve) {
			writeErrorDetail(w, http.StatusBadRequest, CodeInvalidPolicy, ve.Error(), map[string]any{"errors": ve.Errors})
		} else {
			writeError(w, http.StatusBadRequest, CodeInvalidPolicy, err.Error())
		}
		return share.Policy{}, nil, false
	}
	return p, warnings, true
}

// --- O1–O4 -----------------------------------------------------------------------

func (s *Server) handleShareSettings(w http.ResponseWriter, r *http.Request) {
	on, err := s.store.ShareEnabled(r.Context())
	if err != nil {
		storeError(w, r, err)
		return
	}
	// app_login: the app sign-in is configured (APP_GOOGLE_CLIENT_IDS).
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": on, "app_login": s.opts.Share.AppVerifier != nil})
}

func (s *Server) handlePutShareSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	if in.Enabled == nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "enabled is required")
		return
	}
	if err := s.store.SetShareEnabled(r.Context(), *in.Enabled, actor(r)); err != nil {
		storeError(w, r, err)
		return
	}
	if !*in.Enabled {
		// Kill switch: this process's guest streams stop at once (others'
		// watchers notice within seconds).
		s.cancelGuestStreams(func(*activeStream) bool { return true }, errLinkRevoked)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": *in.Enabled})
}

func (s *Server) handleShareDefaults(w http.ResponseWriter, r *http.Request) {
	pid, model := s.providers.Default()
	if p, ok := s.providers.Get(pid); ok && !guestProviderUsable(p) {
		eligible := provider.NewRegistry()
		for _, p := range s.providers.List() {
			if guestProviderUsable(p) {
				eligible.Register(p)
			}
		}
		pid, model = eligible.Default()
	}
	policy := share.DefaultPolicy(pid, model)
	if pid == "" || model == "" {
		policy.Models.Allowed = []share.ModelRef{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"policy": policy})
}

func (s *Server) handleValidatePolicy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Policy json.RawMessage `json:"policy"`
		For    string          `json:"for"`
	}
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	purpose := share.ForLink
	switch in.For {
	case "", share.ForLink:
	case share.ForTemplate:
		purpose = share.ForTemplate
	default:
		writeError(w, http.StatusBadRequest, CodeBadRequest, `for must be "link" or "template"`)
		return
	}
	p, warnings, ok := s.normalizePolicy(w, r, in.Policy, purpose)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policy": p, "warnings": warnings})
}

// --- helpers shared by share_templates.go, share_links.go, share_activity.go ---

func utcp(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// encodeTimeCursor / decodeTimeCursor: opaque keyset cursors (time|id).
func encodeTimeCursor(t time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeTimeCursor(s string) (*db.LinkCursor, bool) {
	c, ok := decodeCursor(s)
	if !ok {
		return nil, false
	}
	return &db.LinkCursor{CreatedAt: c.UpdatedAt, ID: c.ID}, true
}

const linkPage = 50

func linkStoreError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, db.ErrLinkNotActive) {
		writeError(w, http.StatusConflict, CodeLinkNotActive, "the link is not active")
		return
	}
	storeError(w, r, err)
}

// decodeEmpty reads an optional {} body.
func (s *Server) decodeEmpty(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength == 0 {
		return true
	}
	var in struct{}
	return s.decodeJSON(w, r, &in, CodeRequestTooLarge)
}
