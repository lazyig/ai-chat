package api

import (
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Guest turns (G12–G14): the owner's request bodies and SSE, within the
// policy; StartTurn reserves the quota in its transaction (design 3.2).

// guestResolve picks the turn's model (design 2.5): the requested one only
// if the guest may choose and it is allowed (or it is what would be used
// anyway), else the conversation's while allowed, else the default, else
// the first usable allowed model; none: 503 no_model_available.
func (s *Server) guestResolve(g *guestCtx, reqProvider, reqModel string) func(db.Conversation) (string, string, error) {
	return func(c db.Conversation) (string, string, error) {
		p := g.Policy
		usable := s.usableModels(p)
		current := share.ModelRef{Provider: c.Provider, Model: c.Model}
		pick := current
		if !slices.Contains(usable, pick) {
			var ok bool
			if pick, ok = s.guestDefaultModel(p); !ok {
				return "", "", noModelError{}
			}
		}
		if reqProvider != "" || reqModel != "" {
			if err := s.checkGuestModel(p, reqProvider, reqModel, pick); err != nil {
				return "", "", err
			}
			return reqProvider, reqModel, nil
		}
		return pick.Provider, pick.Model, nil
	}
}

// guestPlan is the guest reservation decided under the session and link
// locks: the locked policy is checked again (model, regenerate/edit,
// message length, attachment types and count), then share.Plan.
func (s *Server) guestPlan(content string) func(db.GuestPlanInput) (share.Reservation, error) {
	return func(in db.GuestPlanInput) (share.Reservation, error) {
		p := in.Policy
		if !p.Models.Allows(in.Provider, in.Model) {
			return share.Reservation{}, &share.PolicyError{Field: "model"}
		}
		switch {
		case in.Kind == db.TurnRegenerate && !p.Features.Regenerate:
			return share.Reservation{}, &share.PolicyError{Field: "regenerate"}
		case in.Kind == db.TurnEdit && !p.Features.Edit:
			return share.Reservation{}, &share.PolicyError{Field: "edit"}
		case int64(utf8.RuneCountInString(content)) > p.Limits.Turn.MaxMessageChars:
			return share.Reservation{}, &share.PolicyError{Field: "content"}
		case int64(len(in.NewAttachments)) > p.Features.MaxAttachmentsPerMessage:
			return share.Reservation{}, &share.PolicyError{Field: "attachments"}
		}
		hasOffice := false
		for _, a := range in.NewAttachments {
			k := blob.KindOf(a.MimeType)
			if a.Kind == db.AttachmentUpload && !p.Features.AllowsAttachment(share.GroupOfKind(k)) {
				return share.Reservation{}, &share.PolicyError{Field: "attachments"}
			}
			if share.GuestNeedsExactInput(in.Provider) && k != blob.KindText {
				return share.Reservation{}, &share.PolicyError{Field: "attachments"}
			}
			hasOffice = hasOffice || k == blob.KindFile
		}
		pr, ok := s.providers.Get(in.Provider)
		if !ok || !guestProviderUsable(pr) {
			return share.Reservation{}, noModelError{}
		}
		caps := share.GuestCaps(p, in.Provider, provider.CapsOf(pr, in.Model))
		set := guestSettings(p, parseSettings(in.Conversation.Settings))
		want := share.Tools{
			WebSearch:     set.WebSearch && caps.WebSearch,
			WebFetch:      set.WebSearch && set.WebFetch && caps.WebFetch,
			CodeExecution: set.CodeExecution && caps.CodeExecution,
		}
		_, counts := pr.(provider.InputCounter)
		var outLimit int64
		if ol, ok := pr.(provider.OutputLimiter); ok {
			outLimit = ol.OutputLimit(in.Model)
		}
		return share.Plan(share.PlanInput{
			Policy: p, Session: in.Session, Link: in.Link, Weights: in.Weights,
			Bound:            inputBound(in.History, p.SystemPrompt),
			ModelOutputLimit: outLimit, Want: want,
			ShowThinking: set.ShowThinking && caps.ThinkingDisplay,
			HasCounter:   counts, HasOffice: hasOffice,
			// Fast mode doubles the token weights (startProvider sends
			// exactly the reservation's Fast).
			Fast: set.Fast && caps.Fast,
		})
	}
}

// inputBound is the first input reservation's basis (design 3.2): the
// bytes of everything re-sent (content, parts, raw frames), the fixed
// system prompt, text attachments by size, images by a constant, a PDF
// without bound.
func inputBound(hist []db.HistoryMessage, system string) share.InputBound {
	b := share.InputBound{TextBytes: int64(len(system))}
	for _, m := range hist {
		b.TextBytes += int64(len(m.Content) + len(m.Parts) + len(m.ProviderRaw))
		if m.Role != db.RoleUser {
			continue
		}
		for _, a := range m.Attachments {
			switch blob.KindOf(a.MimeType) {
			case blob.KindImage:
				b.Images++
			case blob.KindPDF:
				b.PDF = true
			case blob.KindText:
				b.TextBytes += a.SizeBytes + int64(len(a.Filename)) + 64
			}
		}
	}
	return b
}

// guestTurnParams fills the common guest parts of a turn.
func (s *Server) guestTurnParams(g *guestCtx, p db.StartTurnParams, content, reqProvider, reqModel string) db.StartTurnParams {
	p.Scope = g.scope()
	p.Guest = &db.GuestTurnParams{Plan: s.guestPlan(content)}
	p.Resolve = s.guestResolve(g, reqProvider, reqModel)
	return p
}

// guestContentOK checks the message length against the policy (413).
func guestContentOK(w http.ResponseWriter, g *guestCtx, content string, hasAttachments bool) bool {
	if strings.TrimSpace(content) == "" && !hasAttachments {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "content is required")
		return false
	}
	if int64(utf8.RuneCountInString(content)) > g.Policy.Limits.Turn.MaxMessageChars {
		writeError(w, http.StatusRequestEntityTooLarge, CodeMessageTooLarge, "message too long")
		return false
	}
	return true
}

// guestAttachmentsOK checks attachment ids (format, the policy's count).
func (s *Server) guestAttachmentsOK(w http.ResponseWriter, g *guestCtx, ids []string) bool {
	if len(ids) == 0 {
		return true
	}
	if !g.Policy.Features.Attachments {
		shareError(w, &share.PolicyError{Field: "attachments"}, http.StatusBadRequest)
		return false
	}
	if int64(len(ids)) > g.Policy.Features.MaxAttachmentsPerMessage {
		writeError(w, http.StatusRequestEntityTooLarge, CodeTooManyAttachments, "too many attachments for this link")
		return false
	}
	return s.validAttachments(w, ids)
}

// handleGuestSend (G12).
func (s *Server) handleGuestSend(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in sendRequest
	if !s.decodeJSON(w, r, &in, CodeMessageTooLarge) {
		return
	}
	if !s.guestAttachmentsOK(w, g, in.AttachmentIDs) || !guestContentOK(w, g, in.Content, len(in.AttachmentIDs) > 0) ||
		!validExpected(w, in.ExpectedLastMessageID) || !validSettings(w, in.Settings) {
		return
	}
	if err := checkGuestSettings(g.Policy, in.Settings); err != nil {
		shareError(w, err, http.StatusBadRequest)
		return
	}
	s.startTurn(w, r, turnSend, s.guestTurnParams(g, db.StartTurnParams{
		ConversationID:        id,
		Kind:                  db.TurnSend,
		Settings:              in.Settings.json(),
		UserContent:           in.Content,
		AttachmentIDs:         in.AttachmentIDs,
		ProvisionalTitle:      titleFrom(in.Content),
		ExpectedLastMessageID: in.ExpectedLastMessageID,
		CheckAttachments:      s.checkAttachments(in.Settings),
	}, in.Content, in.Provider, in.Model), g)
}

// handleGuestRegenerate (G13).
func (s *Server) handleGuestRegenerate(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if !g.Policy.Features.Regenerate {
		shareError(w, &share.PolicyError{Field: "regenerate"}, http.StatusForbidden)
		return
	}
	var in regenerateRequest
	if r.ContentLength != 0 {
		if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
			return
		}
	}
	if !validExpected(w, in.ExpectedLastMessageID) || !validSettings(w, in.Settings) {
		return
	}
	if err := checkGuestSettings(g.Policy, in.Settings); err != nil {
		shareError(w, err, http.StatusBadRequest)
		return
	}
	s.startTurn(w, r, turnRegenerate, s.guestTurnParams(g, db.StartTurnParams{
		ConversationID:        id,
		Kind:                  db.TurnRegenerate,
		Settings:              in.Settings.json(),
		ExpectedLastMessageID: in.ExpectedLastMessageID,
	}, "", in.Provider, in.Model), g)
}

// handleGuestEdit (G14).
func (s *Server) handleGuestEdit(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if !g.Policy.Features.Edit {
		shareError(w, &share.PolicyError{Field: "edit"}, http.StatusForbidden)
		return
	}
	var in editRequest
	if !s.decodeJSON(w, r, &in, CodeMessageTooLarge) {
		return
	}
	in.MessageID = strings.ToLower(in.MessageID)
	if !validID(in.MessageID) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "message_id is required")
		return
	}
	if !s.guestAttachmentsOK(w, g, in.AttachmentIDs) || !guestContentOK(w, g, in.Content, len(in.AttachmentIDs) > 0) ||
		!validExpected(w, in.ExpectedLastMessageID) || !validSettings(w, in.Settings) {
		return
	}
	if err := checkGuestSettings(g.Policy, in.Settings); err != nil {
		shareError(w, err, http.StatusBadRequest)
		return
	}
	s.startTurn(w, r, turnEdit, s.guestTurnParams(g, db.StartTurnParams{
		ConversationID:        id,
		Kind:                  db.TurnEdit,
		Settings:              in.Settings.json(),
		EditMessageID:         in.MessageID,
		UserContent:           in.Content,
		AttachmentIDs:         in.AttachmentIDs,
		ProvisionalTitle:      titleFrom(in.Content),
		ExpectedLastMessageID: in.ExpectedLastMessageID,
		CheckAttachments:      s.checkAttachments(in.Settings),
	}, in.Content, in.Provider, in.Model), g)
}

// --- G15–G17 ---------------------------------------------------------------------

// handleGuestUpload (G15).
func (s *Server) handleGuestUpload(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	s.upload(w, r, g)
}

// handleGuestServeAttachment (G16): no-store, no ETag.
func (s *Server) handleGuestServeAttachment(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	s.serveAttachment(w, r, g.scope(), true)
}

// handleGuestSearchSuggestion (G17): no-store.
func (s *Server) handleGuestSearchSuggestion(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	s.searchSuggestion(w, r, g.scope(), true)
}

// handleGuestStop (G18) stops the guest's own answer being generated
// (handleStop; streams of other sessions are never matched).
func (s *Server) handleGuestStop(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	in, ok := s.readStop(w, r)
	if !ok {
		return
	}
	stopped := s.stopStream(r.Context(), id, in.MessageID, func(a *activeStream) bool {
		return a.sessionID == g.SessionID && a.linkID == g.LinkID
	})
	writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped})
}
