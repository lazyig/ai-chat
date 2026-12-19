package api

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"ai-chat/internal/db"
	"ai-chat/internal/mcp"
	"ai-chat/internal/provider"
)

// Connectors (remote MCP servers), owner only:
//
//	GET    /api/connectors                      {connectors, secrets}
//	POST   /api/connectors                      create
//	PATCH  /api/connectors/{id}                 edit
//	DELETE /api/connectors/{id}
//	POST   /api/connectors/{id}/refresh         contact the server, list its tools
//	POST   /api/connectors/{id}/authorize       {url}: start OAuth in the browser
//	DELETE /api/connectors/{id}/authorization   forget the OAuth tokens
//	POST   /api/tool-approvals/{id}             {decision: allow|deny, always}
//	GET    /connectors/callback                 OAuth redirect target
//
// The callback is not under /api because the CSRF guard there rejects
// navigations that come from another site, which this one always does; its
// state parameter protects it instead.

// Error codes of the connector endpoints.
const (
	CodeConnectorAuth   = "connector_auth_required" // 409: the server wants (new) credentials
	CodeConnectorFailed = "connector_failed"        // 502: the server cannot be used; message says why
	CodeConnectorNoKey  = "connector_no_key"        // 409: MCP_ENCRYPTION_KEY is not set
)

// maxConversationConnectors bounds settings.connectors.
const maxConversationConnectors = 50

func (s *Server) registerConnectors(mux *http.ServeMux) {
	if s.opts.MCP == nil {
		return
	}
	mux.HandleFunc("GET /api/connectors", s.handleListConnectors)
	mux.HandleFunc("POST /api/connectors", s.handleCreateConnector)
	mux.HandleFunc("PATCH /api/connectors/{id}", s.handlePatchConnector)
	mux.HandleFunc("DELETE /api/connectors/{id}", s.handleDeleteConnector)
	mux.HandleFunc("POST /api/connectors/{id}/refresh", s.handleRefreshConnector)
	mux.HandleFunc("POST /api/connectors/{id}/authorize", s.handleAuthorizeConnector)
	mux.HandleFunc("DELETE /api/connectors/{id}/authorization", s.handleDisconnectConnector)
	mux.HandleFunc("POST /api/tool-approvals/{id}", s.handleToolApproval)
	mux.HandleFunc("GET /connectors/callback", s.handleConnectorCallback)
}

type connectorInput struct {
	Name         *string           `json:"name"`
	URL          *string           `json:"url"`
	Description  *string           `json:"description"`
	AuthType     *string           `json:"auth_type"`
	DefaultMode  *string           `json:"default_mode"`
	Headers      map[string]string `json:"headers"`
	ClientID     *string           `json:"client_id"`
	ClientSecret *string           `json:"client_secret"`
	ToolModes    map[string]string `json:"tool_modes"`
}

func (in connectorInput) input() mcp.Input {
	return mcp.Input{Name: in.Name, URL: in.URL, Description: in.Description, AuthType: in.AuthType, DefaultMode: in.DefaultMode,
		Headers: in.Headers, ClientID: in.ClientID, ClientSecret: in.ClientSecret, ToolModes: in.ToolModes}
}

// connectorError writes the response for an error of package mcp.
func connectorError(w http.ResponseWriter, r *http.Request, err error) {
	var ie *mcp.InputError
	var se *mcp.ServerError
	switch {
	case errors.As(err, &ie):
		writeError(w, http.StatusBadRequest, CodeBadRequest, ie.Msg)
	case errors.Is(err, mcp.ErrNoKey):
		writeError(w, http.StatusConflict, CodeConnectorNoKey, err.Error())
	case errors.Is(err, mcp.ErrAuthRequired):
		writeError(w, http.StatusConflict, CodeConnectorAuth, err.Error())
	case errors.As(err, &se):
		writeError(w, http.StatusBadGateway, CodeConnectorFailed, se.Error())
	default:
		storeError(w, r, err)
	}
}

func (s *Server) writeConnector(w http.ResponseWriter, r *http.Request, status int, c db.Connector, err error) {
	if err != nil {
		connectorError(w, r, err)
		return
	}
	writeJSON(w, status, s.opts.MCP.View(c))
}

func (s *Server) handleListConnectors(w http.ResponseWriter, r *http.Request) {
	vs, err := s.opts.MCP.List(r.Context())
	if err != nil {
		connectorError(w, r, err)
		return
	}
	// secrets: connectors with credentials can be stored.
	writeJSON(w, http.StatusOK, map[string]any{"connectors": vs, "secrets": s.opts.MCP.HasKey()})
}

func (s *Server) handleCreateConnector(w http.ResponseWriter, r *http.Request) {
	var in connectorInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	c, err := s.opts.MCP.Create(r.Context(), in.input())
	s.writeConnector(w, r, http.StatusCreated, c, err)
}

func (s *Server) handlePatchConnector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in connectorInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	c, err := s.opts.MCP.Update(r.Context(), id, in.input())
	s.writeConnector(w, r, http.StatusOK, c, err)
}

func (s *Server) handleDeleteConnector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.opts.MCP.Delete(r.Context(), id); err != nil {
		connectorError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRefreshConnector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := s.opts.MCP.Refresh(r.Context(), id)
	s.writeConnector(w, r, http.StatusOK, c, err)
}

func (s *Server) handleAuthorizeConnector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	// The address the browser uses, which the authorization server must
	// send it back to. Origin is set by the browser (never by a script),
	// and the CSRF guard let only same-origin requests through.
	o, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || o.Host == "" || o.Scheme != "http" && o.Scheme != "https" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "the Origin header is required")
		return
	}
	u, err := s.opts.MCP.StartOAuth(r.Context(), id, o.Scheme+"://"+o.Host+"/connectors/callback")
	if err != nil {
		connectorError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": u})
}

func (s *Server) handleDisconnectConnector(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := s.opts.MCP.Disconnect(r.Context(), id)
	s.writeConnector(w, r, http.StatusOK, c, err)
}

func (s *Server) handleConnectorCallback(w http.ResponseWriter, r *http.Request) {
	id, err := s.opts.MCP.FinishOAuth(r.Context(), r.URL.Query())
	q := url.Values{}
	if id != "" {
		q.Set("connector", id)
	}
	if err != nil {
		msg := mcp.ErrorText(err)
		slog.WarnContext(r.Context(), "connector authorization failed", "connector", id, "err", msg)
		q.Set("error", msg)
	} else {
		q.Set("connected", "1")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/connectors?"+q.Encode(), http.StatusSeeOther)
}

func (s *Server) handleToolApproval(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Decision string `json:"decision"`
		Always   bool   `json:"always"`
	}
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	if in.Decision != "allow" && in.Decision != "deny" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "decision must be allow or deny")
		return
	}
	if err := s.opts.MCP.Decide(r.Context(), id, in.Decision == "allow", in.Always); err != nil {
		connectorError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// cleanConnectors validates settings.connectors ("" = fine) and puts the
// ids in canonical form.
func (in *settingsInput) cleanConnectors() string {
	if in == nil || in.Connectors == nil {
		return ""
	}
	ids := []string{}
	for _, id := range *in.Connectors {
		id = strings.ToLower(id)
		if !validID(id) {
			return "settings.connectors must be connector ids"
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > maxConversationConnectors {
		return "settings.connectors: too many"
	}
	in.Connectors = &ids
	return ""
}

// connectorsOff tells the UI that the model answers without connectors.
var connectorsOff = provider.Notice{Kind: provider.NoticeToolsEffective, Detail: map[string]any{"connectors": false}}
