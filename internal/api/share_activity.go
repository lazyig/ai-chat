package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/share"
)

// --- sessions, usage -----------------------------------------------------------------

type ownerSessionJSON struct {
	ID          string         `json:"id"`
	DisplayName string         `json:"display_name"`
	CreatedAt   time.Time      `json:"created_at"`
	LastSeenAt  time.Time      `json:"last_seen_at"`
	ExpiresAt   time.Time      `json:"expires_at"`
	RevokedAt   *time.Time     `json:"revoked_at"`
	Usage       map[string]any `json:"usage"`
}

func ownerSessionView(g db.GuestSession) ownerSessionJSON {
	c := g.Counters
	return ownerSessionJSON{ID: g.ID, DisplayName: g.DisplayName, CreatedAt: g.CreatedAt.UTC(), LastSeenAt: g.LastSeenAt.UTC(),
		ExpiresAt: g.ExpiresAt.UTC(), RevokedAt: utcp(g.RevokedAt), Usage: map[string]any{
			"turns": c.TurnsUsed + c.TurnsReserved, "input_tokens": c.InUsed + c.InReserved, "output_tokens": c.OutUsed + c.OutReserved,
			"web_searches": c.SearchesUsed + c.SearchesReserved, "web_fetches": c.FetchesUsed + c.FetchesReserved,
			"code_exec_turns": c.CodeUsed + c.CodeReserved, "conversations": c.Conversations,
			"credits": share.Credits(c.CreditsUsed + c.CreditsReserved),
		}}
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	if _, err := s.store.GetLink(r.Context(), id); err != nil {
		storeError(w, r, err)
		return
	}
	gs, err := s.store.ListSessions(r.Context(), id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	out := make([]ownerSessionJSON, 0, len(gs))
	for _, g := range gs {
		out = append(out, ownerSessionView(g))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (s *Server) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	sid, ok := pathUUID(w, r, "sid")
	if !ok || !s.decodeEmpty(w, r) {
		return
	}
	g, err := s.store.RevokeSession(r.Context(), id, sid, actor(r))
	if err != nil {
		storeError(w, r, err)
		return
	}
	s.cancelGuestStreams(func(a *activeStream) bool { return a.sessionID == sid }, errLinkRevoked)
	writeJSON(w, http.StatusOK, ownerSessionView(g))
}

// --- app devices -----------------------------------------------------------------

type ownerDeviceJSON struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSeenAt time.Time  `json:"last_seen_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func ownerDeviceView(d db.GuestDevice) ownerDeviceJSON {
	return ownerDeviceJSON{ID: d.ID, Label: d.Label, CreatedAt: d.CreatedAt.UTC(), LastSeenAt: d.LastSeenAt.UTC(),
		ExpiresAt: d.ExpiresAt.UTC(), RevokedAt: utcp(d.RevokedAt)}
}

// handleListDevices (O25): the signed-in devices of an app user's link.
func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	if _, err := s.store.GetLink(r.Context(), id); err != nil {
		storeError(w, r, err)
		return
	}
	ds, err := s.store.ListDevices(r.Context(), id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	out := make([]ownerDeviceJSON, 0, len(ds))
	for _, d := range ds {
		out = append(out, ownerDeviceView(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

// handleRevokeDevice (O26) signs one device out (it can sign in again while
// the person's session and link are live; to block the person, revoke the
// session or the link).
func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	did, ok := pathUUID(w, r, "did")
	if !ok || !s.decodeEmpty(w, r) {
		return
	}
	d, err := s.store.RevokeDevice(r.Context(), id, did, actor(r))
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ownerDeviceView(d))
}

type usageAmounts struct {
	InputTokens   int64         `json:"input_tokens"`
	OutputTokens  int64         `json:"output_tokens"`
	WebSearches   int64         `json:"web_searches"`
	WebFetches    int64         `json:"web_fetches"`
	CodeExecTurns int64         `json:"code_exec_turns"`
	Credits       share.Credits `json:"credits"`
}

type usageRowJSON struct {
	ID             string        `json:"id"`
	SessionID      string        `json:"session_id"`
	ConversationID *string       `json:"conversation_id"`
	Provider       string        `json:"provider"`
	Model          string        `json:"model"`
	Status         string        `json:"status"`
	Outcome        *string       `json:"outcome"`
	Dispatched     *bool         `json:"dispatched"`
	UsageFinal     *bool         `json:"usage_final"`
	Reserved       usageAmounts  `json:"reserved"`
	Charged        *usageAmounts `json:"charged"`
	CountsTurn     *bool         `json:"counts_turn"`
	Continuations  int           `json:"continuations"`
	CreatedAt      time.Time     `json:"created_at"`
	SettledAt      *time.Time    `json:"settled_at"`
	// Weights is the credit weight snapshot of the turn (null for turns
	// from before credits).
	Weights *share.TurnWeights `json:"weights"`
}

func val64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func usageRowView(u db.UsageRow) usageRowJSON {
	v := usageRowJSON{ID: u.ID, SessionID: u.SessionID, ConversationID: u.ConversationID, Provider: u.Provider, Model: u.Model,
		Status: u.Status, Outcome: u.Outcome, Dispatched: u.Dispatched, UsageFinal: u.UsageFinal,
		Reserved:   usageAmounts{u.ReservedIn, u.ReservedOut, u.ReservedS, u.ReservedF, u.ReservedC, share.Credits(u.ReservedCredits)},
		CountsTurn: u.CountsTurn, Continuations: u.Continuations, CreatedAt: u.CreatedAt.UTC(), SettledAt: utcp(u.SettledAt)}
	if u.Status == "settled" {
		v.Charged = &usageAmounts{val64(u.Input), val64(u.Output), val64(u.Searches), val64(u.Fetches), val64(u.Code), share.Credits(val64(u.Credits))}
	}
	if u.Weights != nil {
		if tw, err := share.ParseTurnWeights(u.Weights); err == nil {
			v.Weights = &tw
		}
	}
	return v
}

func (s *Server) handleLinkUsage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	var after *db.LinkCursor
	if v := r.URL.Query().Get("cursor"); v != "" {
		c, ok := decodeTimeCursor(v)
		if !ok {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid cursor")
			return
		}
		after = c
	}
	l, err := s.store.GetLink(r.Context(), id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	us, err := s.store.ListUsage(r.Context(), id, linkPage+1, after)
	if err != nil {
		storeError(w, r, err)
		return
	}
	var next *string
	if len(us) > linkPage {
		us = us[:linkPage]
		c := encodeTimeCursor(us[linkPage-1].CreatedAt, us[linkPage-1].ID)
		next = &c
	}
	rows := make([]usageRowJSON, 0, len(us))
	for _, u := range us {
		rows = append(rows, usageRowView(u))
	}
	writeJSON(w, http.StatusOK, map[string]any{"quota": s.linkView(r.Context(), l).Quota, "turns": rows, "next_cursor": next})
}

// --- guest data (read-only, LinkReadScope) ---------------------------------------------

func (s *Server) handleLinkConversations(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	q := r.URL.Query()
	sid := strings.ToLower(q.Get("session_id"))
	if sid != "" && !validID(sid) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid session_id")
		return
	}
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
	cs, err := s.store.ListGuestConversations(r.Context(), db.LinkReadScope(id), sid, limit+1, after)
	if err != nil {
		storeError(w, r, err)
		return
	}
	var next *string
	if len(cs) > limit {
		cs = cs[:limit]
		c := encodeCursor(cs[limit-1].ConversationSummary)
		next = &c
	}
	if cs == nil {
		cs = []db.GuestConversationSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": cs, "next_cursor": next})
}

func (s *Server) handleLinkConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	s.getConversation(w, r, db.LinkReadScope(id), func(c db.Conversation) any { return guestConversationView(c) })
}

func (s *Server) handleLinkAttachment(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	s.serveAttachment(w, r, db.LinkReadScope(id), true)
}

// --- audit, recalc -----------------------------------------------------------------------

func (s *Server) audit(w http.ResponseWriter, r *http.Request, linkID string) {
	var before int64
	if v := r.URL.Query().Get("cursor"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid cursor")
			return
		}
		before = n
	}
	es, err := s.store.ListAudit(r.Context(), linkID, before, linkPage+1)
	if err != nil {
		storeError(w, r, err)
		return
	}
	var next *string
	if len(es) > linkPage {
		es = es[:linkPage]
		c := strconv.FormatInt(es[linkPage-1].ID, 10)
		next = &c
	}
	if es == nil {
		es = []db.AuditEvent{}
	}
	for i := range es {
		es[i].At = es[i].At.UTC()
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": es, "next_cursor": next})
}

func (s *Server) handleLinkAudit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok {
		return
	}
	s.audit(w, r, id)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) { s.audit(w, r, "") }

func (s *Server) handleRecalcLink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "lid")
	if !ok || !s.decodeEmpty(w, r) {
		return
	}
	err := s.store.RecalcShareCounters(r.Context(), id)
	if errors.Is(err, db.ErrStorageBusy) {
		writeError(w, http.StatusConflict, CodeBusy, "an upload is in progress; try again shortly")
		return
	}
	if err != nil {
		storeError(w, r, err)
		return
	}
	l, err := s.store.GetLink(r.Context(), id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"quota": s.linkView(r.Context(), l).Quota})
}
