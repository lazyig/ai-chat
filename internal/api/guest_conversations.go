package api

import (
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ai-chat/internal/db"
	"ai-chat/internal/share"
)

// guestConversationJSON is GuestConversation (design 7.2): the owner's
// Conversation keys, but system_prompt is always "" — the value is never
// copied (the link's fixed prompt must not reach a guest), and settings are
// the full parsed object.
type guestConversationJSON struct {
	ID           string               `json:"id"`
	Title        string               `json:"title"`
	Provider     string               `json:"provider"`
	Model        string               `json:"model"`
	SystemPrompt string               `json:"system_prompt"`
	Settings     ConversationSettings `json:"settings"`
	CreatedAt    time.Time            `json:"created_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
}

// guestConversationView projects a conversation for a guest (or the
// owner's read-only view of guest data).
func guestConversationView(c db.Conversation) guestConversationJSON {
	return guestConversationJSON{ID: c.ID, Title: c.Title, Provider: c.Provider, Model: c.Model, SystemPrompt: "",
		Settings: parseSettings(c.Settings), CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

// guestConversationInput is the guest create/patch body: no system_prompt
// field (the strict decoder answers 400 for it).
type guestConversationInput struct {
	Title    *string        `json:"title"`
	Provider *string        `json:"provider"`
	Model    *string        `json:"model"`
	Settings *settingsInput `json:"settings"`
}

// checkGuestSettings refuses settings above the policy (forbidden_by_policy
// naming the field).
func checkGuestSettings(p share.Policy, in *settingsInput) error {
	if in == nil {
		return nil
	}
	f := p.Features
	switch {
	case in.WebSearch != nil && *in.WebSearch && !f.WebSearch:
		return &share.PolicyError{Field: "settings.web_search"}
	case in.WebFetch != nil && *in.WebFetch && !f.WebFetch:
		return &share.PolicyError{Field: "settings.web_fetch"}
	case in.CodeExecution != nil && *in.CodeExecution && !f.CodeExecution:
		return &share.PolicyError{Field: "settings.code_execution"}
	case in.ShowThinking != nil && *in.ShowThinking && !f.ShowThinking:
		return &share.PolicyError{Field: "settings.show_thinking"}
	case in.Effort != nil && (!validEffort(*in.Effort) || !share.EffortAllowed(f.MaxEffort, *in.Effort)):
		return &share.PolicyError{Field: "settings.effort"}
	case in.Fast != nil && *in.Fast && !f.Fast:
		return &share.PolicyError{Field: "settings.fast"}
	case in.Connectors != nil:
		return &share.PolicyError{Field: "settings.connectors"}
	}
	return nil
}

// guestSettings cuts stored settings to the policy (it may have changed
// since they were saved).
func guestSettings(p share.Policy, set ConversationSettings) ConversationSettings {
	f := p.Features
	set.WebSearch = set.WebSearch && f.WebSearch
	set.WebFetch = set.WebSearch && set.WebFetch && f.WebFetch
	set.CodeExecution = set.CodeExecution && f.CodeExecution
	set.ShowThinking = set.ShowThinking && f.ShowThinking
	set.Fast = set.Fast && f.Fast
	set.Connectors = nil // the owner's accounts: never for guests
	if !share.EffortAllowed(f.MaxEffort, set.Effort) {
		set.Effort = f.MaxEffort
	}
	return set
}

// checkGuestModel validates an explicitly requested model: allowed by the
// policy, and the guest may choose (or it is the model the conversation
// would use anyway).
func (s *Server) checkGuestModel(p share.Policy, provider, model string, current share.ModelRef) error {
	ref := share.ModelRef{Provider: provider, Model: model}
	if !p.Models.Allows(provider, model) || (!p.Models.GuestCanChoose && ref != current) {
		return &share.PolicyError{Field: "model"}
	}
	if !slices.Contains(s.usableModels(p), ref) {
		return noModelError{}
	}
	return nil
}

// handleGuestListConversations (G7).
func (s *Server) handleGuestListConversations(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	s.listConversations(w, r, g.scope())
}

// handleGuestCreateConversation (G8).
func (s *Server) handleGuestCreateConversation(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	var in guestConversationInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	if in.Title != nil && utf8.RuneCountInString(*in.Title) > maxTitleRunes {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "title too long")
		return
	}
	def, ok := s.guestDefaultModel(g.Policy)
	if !ok {
		shareError(w, noModelError{}, http.StatusBadRequest)
		return
	}
	ref := def
	if in.Provider != nil || in.Model != nil {
		ref = share.ModelRef{Provider: deref(in.Provider), Model: deref(in.Model)}
		if err := s.checkGuestModel(g.Policy, ref.Provider, ref.Model, def); err != nil {
			shareError(w, err, http.StatusBadRequest)
			return
		}
	}
	if err := checkGuestSettings(g.Policy, in.Settings); err != nil {
		shareError(w, err, http.StatusBadRequest)
		return
	}
	c, err := s.store.CreateConversation(r.Context(), g.scope(), db.Conversation{
		Title: strings.TrimSpace(deref(in.Title)), Provider: ref.Provider, Model: ref.Model, Settings: in.Settings.json(),
	})
	if err != nil {
		if !shareError(w, err, http.StatusForbidden) {
			storeError(w, r, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, guestConversationView(c))
}

// handleGuestGetConversation (G9).
func (s *Server) handleGuestGetConversation(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	s.getConversation(w, r, g.scope(), func(c db.Conversation) any { return guestConversationView(c) })
}

// handleGuestPatchConversation (G10).
func (s *Server) handleGuestPatchConversation(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in guestConversationInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	if in.Title != nil && utf8.RuneCountInString(*in.Title) > maxTitleRunes {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "title too long")
		return
	}
	cur, err := s.store.GetConversation(r.Context(), g.scope(), id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	if in.Provider != nil || in.Model != nil {
		p, m := cur.Provider, cur.Model
		if in.Provider != nil {
			p = *in.Provider
		}
		if in.Model != nil {
			m = *in.Model
		}
		if err := s.checkGuestModel(g.Policy, p, m, share.ModelRef{Provider: cur.Provider, Model: cur.Model}); err != nil {
			shareError(w, err, http.StatusBadRequest)
			return
		}
	}
	if err := checkGuestSettings(g.Policy, in.Settings); err != nil {
		shareError(w, err, http.StatusBadRequest)
		return
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		in.Title = &t
	}
	out, err := s.store.UpdateConversation(r.Context(), g.scope(), id, db.ConversationPatch{
		Title: in.Title, Provider: in.Provider, Model: in.Model, Settings: in.Settings.json(),
	})
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, guestConversationView(out))
}

// handleGuestDeleteConversation (G11).
func (s *Server) handleGuestDeleteConversation(w http.ResponseWriter, r *http.Request, g *guestCtx) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if !g.Policy.Features.DeleteConversations {
		shareError(w, &share.PolicyError{Field: "delete_conversations"}, http.StatusForbidden)
		return
	}
	if err := s.store.DeleteConversation(r.Context(), g.scope(), id); err != nil {
		storeError(w, r, err)
		return
	}
	s.cancelStream(id, errConversationDeleted)
	w.WriteHeader(http.StatusNoContent)
}
