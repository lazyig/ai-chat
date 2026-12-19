package api

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

const (
	maxTitleRunes        = 200
	maxSystemPromptRunes = 100_000
	// maxMessageRunes caps one user message (maxBodyBytes derives from it).
	maxMessageRunes = 200_000
)

const (
	defaultPageSize = 50
	maxPageSize     = 200

	defaultMessagePage = 100
	maxMessagePage     = 500
)

type conversationPage struct {
	Conversations []db.ConversationSummary `json:"conversations"`
	// NextCursor fetches the next page (?cursor=...); null on the last page.
	NextCursor *string `json:"next_cursor"`
}

// encodeCursor makes an opaque cursor from a row's sort key.
func encodeCursor(c db.ConversationSummary) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.UpdatedAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID))
}

func decodeCursor(s string) (*db.ConversationCursor, bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, false
	}
	ts, id, ok := strings.Cut(string(b), "|")
	if !ok || !validID(id) {
		return nil, false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil, false
	}
	return &db.ConversationCursor{UpdatedAt: t, ID: strings.ToLower(id)}, true
}

// handleListConversations returns one page of conversations (a light
// projection without system_prompt), most recently
// updated first: ?limit=N (default 50, max 200) and ?cursor= from the
// previous page's next_cursor. Pages are keyset-based, so a conversation
// updated while paging moves to the top and may be seen twice or not at all
// in the older pages (the client de-duplicates and re-sorts).
func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	s.listConversations(w, r, db.OwnerScope())
}

// listConversations serves one page of the scope's conversations.
func (s *Server) listConversations(w http.ResponseWriter, r *http.Request, scope db.Scope) {
	q := r.URL.Query()
	limit := defaultPageSize
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid limit")
			return
		}
		limit = min(n, maxPageSize)
	}
	var after *db.ConversationCursor
	if v := q.Get("cursor"); v != "" {
		c, ok := decodeCursor(v)
		if !ok {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid cursor")
			return
		}
		after = c
	}
	cs, err := s.store.ListConversations(r.Context(), scope, limit+1, after)
	if err != nil {
		storeError(w, r, err)
		return
	}
	page := conversationPage{Conversations: cs}
	if len(cs) > limit {
		page.Conversations = cs[:limit]
		next := encodeCursor(cs[limit-1])
		page.NextCursor = &next
	}
	if page.Conversations == nil {
		page.Conversations = []db.ConversationSummary{}
	}
	writeJSON(w, http.StatusOK, page)
}

type conversationInput struct {
	Title        *string        `json:"title"`
	Provider     *string        `json:"provider"`
	Model        *string        `json:"model"`
	SystemPrompt *string        `json:"system_prompt"`
	Settings     *settingsInput `json:"settings"`
}

// settingsInput is a partial ConversationSettings: only the given keys
// change (unknown keys are rejected by the strict decoder).
type settingsInput struct {
	WebSearch     *bool   `json:"web_search,omitempty"`
	WebFetch      *bool   `json:"web_fetch,omitempty"`
	CodeExecution *bool   `json:"code_execution,omitempty"`
	ShowThinking  *bool   `json:"show_thinking,omitempty"`
	Effort        *string `json:"effort,omitempty"`
	Fast          *bool   `json:"fast,omitempty"`
	// Connectors replaces the list of connectors in use (owner only).
	Connectors *[]string `json:"connectors,omitempty"`
}

// ConversationSettings are the stored per-conversation settings. Effort is
// an app-level value; adapters map it per model (docs 4.6).
type ConversationSettings struct {
	WebSearch     bool   `json:"web_search"`
	WebFetch      bool   `json:"web_fetch"`
	CodeExecution bool   `json:"code_execution"`
	ShowThinking  bool   `json:"show_thinking"`
	Effort        string `json:"effort"`
	Fast          bool   `json:"fast"`
	// Connectors are the ids of the MCP connectors the model may use.
	// Deleted ones stay listed and are ignored.
	Connectors []string `json:"connectors,omitempty"`
}

// parseSettings reads stored settings; unknown/invalid values fall back to
// the defaults.
func parseSettings(raw []byte) ConversationSettings {
	var c ConversationSettings
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &c)
	}
	if !validEffort(c.Effort) {
		c.Effort = ""
	}
	return c
}

func validEffort(e string) bool {
	return e == "" || slices.Contains(provider.EffortLevels, e)
}

// json returns the partial settings as a JSON object to merge (nil when
// absent).
func (in *settingsInput) json() json.RawMessage {
	if in == nil {
		return nil
	}
	b, _ := json.Marshal(in)
	return b
}

// validate checks lengths and that a provider/model pair (merged with the
// current values cur) is available. It returns an error message or "".
func (s *Server) validate(in conversationInput, cur db.Conversation) string {
	if in.Title != nil && utf8.RuneCountInString(*in.Title) > maxTitleRunes {
		return "title too long"
	}
	if in.SystemPrompt != nil && utf8.RuneCountInString(*in.SystemPrompt) > maxSystemPromptRunes {
		return "system_prompt too long"
	}
	if in.Settings != nil && in.Settings.Effort != nil && !validEffort(*in.Settings.Effort) {
		return "settings.effort must be one of \"\", low, medium, high, max"
	}
	if msg := in.Settings.cleanConnectors(); msg != "" {
		return msg
	}
	if in.Provider != nil || in.Model != nil {
		p, m := cur.Provider, cur.Model
		if in.Provider != nil {
			p = *in.Provider
		}
		if in.Model != nil {
			m = *in.Model
		}
		unchanged := p == cur.Provider && m == cur.Model
		if (p != "" || m != "") && !unchanged && !s.providers.HasModel(p, m) {
			return "unknown provider/model: " + p + "/" + m
		}
	}
	return ""
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Server) handleCreateConversation(w http.ResponseWriter, r *http.Request) {
	var in conversationInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	if msg := s.validate(in, db.Conversation{}); msg != "" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	c := db.Conversation{
		Title:        strings.TrimSpace(deref(in.Title)),
		Provider:     deref(in.Provider),
		Model:        deref(in.Model),
		SystemPrompt: deref(in.SystemPrompt),
		Settings:     in.Settings.json(),
	}
	if c.Provider == "" && c.Model == "" {
		c.Provider, c.Model = s.providers.Default()
	}
	out, err := s.store.CreateConversation(r.Context(), db.OwnerScope(), c)
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// handleGetConversation returns the conversation (with system_prompt) and
// one page of its messages in chronological order:
//
//	GET /api/conversations/{id}?limit=N&before=<message id>
//	-> {"conversation": {...}, "messages": [...], "has_more_before": bool}
//
// Without before it returns the latest page; with before the messages
// directly preceding that message. limit defaults to 100 (max 500). The
// body is encoded message by message, so the response is never held twice
// in memory.
func (s *Server) handleGetConversation(w http.ResponseWriter, r *http.Request) {
	s.getConversation(w, r, db.OwnerScope(), func(c db.Conversation) any { return c })
}

// getConversation serves a conversation of the scope and a page of its
// messages; project is the conversation's JSON form (guests: no system
// prompt).
func (s *Server) getConversation(w http.ResponseWriter, r *http.Request, scope db.Scope, project func(db.Conversation) any) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit := defaultMessagePage
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid limit")
			return
		}
		limit = min(n, maxMessagePage)
	}
	before := strings.ToLower(q.Get("before"))
	if before != "" && !validID(before) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid before")
		return
	}
	c, err := s.store.GetConversation(r.Context(), scope, id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	// Expire dead streams (crashed server) so the client sees "interrupted"
	// (the conversation was scoped just above).
	if _, err := s.store.MarkStaleStreaming(r.Context(), s.opts.StaleAfter, id); err != nil {
		slog.WarnContext(r.Context(), "sweep stale streams", "conversation", id, "err", err)
	}
	ms, more, err := s.store.ListMessagesPage(r.Context(), scope, id, limit, before)
	if errors.Is(err, db.ErrUnknownCursor) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "unknown before message")
		return
	}
	if err != nil {
		storeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	bw := bufio.NewWriterSize(w, 32<<10)
	enc := json.NewEncoder(bw)
	_, _ = bw.WriteString(`{"conversation":`)
	err = enc.Encode(project(c))
	_, _ = bw.WriteString(`,"messages":[`)
	for i := range ms {
		if err != nil {
			break
		}
		if i > 0 {
			_ = bw.WriteByte(',')
		}
		err = enc.Encode(&ms[i])
		ms[i] = db.Message{} // let the content go as soon as it is written
	}
	_, _ = bw.WriteString(`],"has_more_before":` + strconv.FormatBool(more) + "}\n")
	if err == nil {
		err = bw.Flush()
	}
	if err != nil {
		slog.DebugContext(r.Context(), "write conversation", "err", err)
	}
}

func (s *Server) handlePatchConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in conversationInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	cur, err := s.store.GetConversation(r.Context(), db.OwnerScope(), id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	if msg := s.validate(in, cur); msg != "" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		in.Title = &t
	}
	out, err := s.store.UpdateConversation(r.Context(), db.OwnerScope(), id, db.ConversationPatch{
		Title: in.Title, Provider: in.Provider, Model: in.Model, SystemPrompt: in.SystemPrompt, Settings: in.Settings.json(),
	})
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDeleteConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteConversation(r.Context(), db.OwnerScope(), id); err != nil {
		storeError(w, r, err)
		return
	}
	// Stop a stream running in this process (others notice via their lease).
	s.cancelStream(id, errConversationDeleted)
	w.WriteHeader(http.StatusNoContent)
}
