package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	"ai-chat/internal/db"
)

const (
	maxTools        = 500
	maxToolText     = 4 << 10  // stored description of one tool
	maxToolSchema   = 32 << 10 // a larger schema is not stored
	maxEvent        = 8 << 20
	maxResponseBody = 32 << 20
	// maxResult is the tool output given to the model.
	maxResult = 100 << 10
)

// session is a live connection to a connector. It is also the connection's
// http.RoundTripper: it adds the credentials, to requests of the
// connector's own origin only, and renews an OAuth token once on a 401.
type session struct {
	m       *Manager
	c       db.Connector
	headers map[string]string

	mu         sync.Mutex
	tok        *oauth2.Token
	authFailed bool
	postStatus int // last status of a POST

	cs *sdk.ClientSession
}

func (s *session) RoundTrip(r *http.Request) (*http.Response, error) {
	own := origin(r.URL.String()) == origin(s.c.URL)
	s.mu.Lock()
	tok := s.tok
	s.mu.Unlock()
	if own && tok != nil && expiring(tok) {
		if t, err := s.renew(r.Context(), tok); err == nil {
			tok = t
		} else if errors.Is(err, ErrAuthRequired) {
			closeBody(r)
			return nil, err
		}
	}
	send := func(r *http.Request, tok *oauth2.Token) (*http.Response, error) {
		r = r.Clone(r.Context())
		if own {
			for k, v := range s.headers {
				r.Header.Set(k, v)
			}
			if tok != nil {
				r.Header.Set("Authorization", "Bearer "+tok.AccessToken)
			}
		}
		res, err := s.m.rt.RoundTrip(r)
		if res != nil && res.Body != nil {
			res.Body = &limitedBody{res.Body, maxResponseBody}
		}
		return res, err
	}
	res, err := send(r, tok)
	if err == nil && res.StatusCode == http.StatusUnauthorized && own && tok != nil && (r.Body == nil || r.GetBody != nil) {
		if t, rerr := s.renew(r.Context(), tok); rerr == nil {
			again := r.Clone(r.Context())
			if r.GetBody != nil {
				if again.Body, rerr = r.GetBody(); rerr != nil {
					return res, nil
				}
			}
			res.Body.Close()
			res, err = send(again, t)
		}
	}
	if err == nil {
		s.mu.Lock()
		if r.Method == http.MethodPost {
			s.postStatus = res.StatusCode
		}
		if own && res.StatusCode == http.StatusUnauthorized {
			s.authFailed = true
		}
		s.mu.Unlock()
	}
	return res, err
}

func closeBody(r *http.Request) {
	if r.Body != nil {
		r.Body.Close()
	}
}

func (s *session) renew(ctx context.Context, old *oauth2.Token) (*oauth2.Token, error) {
	t, err := s.m.token(ctx, s.c.ID, old.AccessToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.authFailed = s.authFailed || errors.Is(err, ErrAuthRequired)
		return nil, err
	}
	s.tok = t
	return t, nil
}

// wrap replaces an error caused by refused credentials.
func (s *session) wrap(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil && s.authFailed {
		return ErrAuthRequired
	}
	return err
}

func (s *session) close() {
	if s.cs != nil {
		_ = s.cs.Close()
	}
}

// connect performs the handshake with c.
func (m *Manager) connect(ctx context.Context, c db.Connector) (*session, error) {
	sec, err := m.openSecret(c)
	if err != nil {
		return nil, err
	}
	s := &session{m: m, c: c}
	switch c.AuthType {
	case db.ConnectorAuthHeaders:
		if s.headers = sec.Headers; len(s.headers) == 0 {
			return nil, ErrAuthRequired
		}
	case db.ConnectorAuthOAuth:
		if sec.OAuth == nil || sec.OAuth.Token == nil {
			return nil, ErrAuthRequired
		}
		s.tok = sec.OAuth.Token
	}
	ctx, cancel := context.WithTimeout(ctx, m.opts.ConnectTimeout)
	defer cancel()
	hc := &http.Client{Transport: s}
	client := sdk.NewClient(&sdk.Implementation{Name: "ai-chat", Title: "AI Chat", Version: "1.0.0"},
		&sdk.ClientOptions{Capabilities: &sdk.ClientCapabilities{}, Logger: slog.New(slog.DiscardHandler)})
	s.cs, err = client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: c.URL, HTTPClient: hc, DisableStandaloneSSE: true,
		MaxRetries: -1, MaxEventSize: maxEvent}, nil)
	if err == nil {
		return s, nil
	}
	// A server of the 2024-11-05 HTTP+SSE transport refuses the POST.
	if s.mu.Lock(); s.postStatus == http.StatusNotFound || s.postStatus == http.StatusMethodNotAllowed || s.postStatus == http.StatusBadRequest {
		s.mu.Unlock()
		cs, serr := client.Connect(ctx, &sdk.SSEClientTransport{Endpoint: c.URL, HTTPClient: hc, MaxEventSize: maxEvent}, nil)
		if serr == nil {
			s.cs = cs
			return s, nil
		}
	} else {
		s.mu.Unlock()
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return nil, s.wrap(err)
}

// loadTools lists the tools of a live session.
func (s *session) loadTools(ctx context.Context) ([]ToolInfo, *ServerInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, s.m.opts.ConnectTimeout)
	defer cancel()
	info := &ServerInfo{}
	if r := s.cs.InitializeResult(); r != nil {
		info.Instructions = clip(strings.TrimSpace(r.Instructions), 2000)
		if i := r.ServerInfo; i != nil {
			info.Name, info.Title, info.Version = clip(i.Name, 200), clip(i.Title, 200), clip(i.Version, 100)
		}
	}
	tools := []ToolInfo{}
	for t, err := range s.cs.Tools(ctx, nil) {
		if err != nil {
			return nil, info, s.wrap(err)
		}
		if t.Name == "" || len(t.Name) > 200 {
			continue
		}
		ti := ToolInfo{Name: t.Name, Title: clip(t.Title, 200), Description: clip(strings.TrimSpace(t.Description), maxToolText)}
		if a := t.Annotations; a != nil {
			ti.ReadOnly = a.ReadOnlyHint
			if ti.Title == "" {
				ti.Title = clip(a.Title, 200)
			}
		}
		if b, err := json.Marshal(t.InputSchema); err == nil && len(b) <= maxToolSchema {
			ti.Schema = b
		}
		if tools = append(tools, ti); len(tools) == maxTools {
			break
		}
	}
	return tools, info, nil
}

// call runs a tool and returns its output as text.
func (s *session) call(ctx context.Context, tool string, args map[string]any) (text string, isErr bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.m.opts.CallTimeout)
	defer cancel()
	r, err := s.cs.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", true, s.wrap(err)
	}
	if r.NeedsInput() {
		return "", true, errors.New("the tool asked for interactive input, which this app does not support")
	}
	return resultText(r), r.IsError, nil
}

// resultText flattens a tool result. Binary content is only named.
func resultText(r *sdk.CallToolResult) string {
	var parts []string
	for _, c := range r.Content {
		switch c := c.(type) {
		case *sdk.TextContent:
			parts = append(parts, c.Text)
		case *sdk.ImageContent:
			parts = append(parts, fmt.Sprintf("[image omitted: %s, %d bytes]", c.MIMEType, len(c.Data)))
		case *sdk.AudioContent:
			parts = append(parts, fmt.Sprintf("[audio omitted: %s, %d bytes]", c.MIMEType, len(c.Data)))
		case *sdk.ResourceLink:
			parts = append(parts, strings.TrimSpace(fmt.Sprintf("[resource: %s %s] %s", c.Name, c.URI, c.Description)))
		case *sdk.EmbeddedResource:
			switch res := c.Resource; {
			case res == nil:
			case res.Text != "":
				parts = append(parts, res.Text)
			default:
				parts = append(parts, fmt.Sprintf("[resource omitted: %s %s, %d bytes]", res.URI, res.MIMEType, len(res.Blob)))
			}
		}
	}
	text := strings.Join(parts, "\n\n")
	if strings.TrimSpace(text) == "" && r.StructuredContent != nil {
		if b, err := json.Marshal(r.StructuredContent); err == nil {
			text = string(b)
		}
	}
	if len(text) > maxResult {
		text = clip(text, maxResult) + fmt.Sprintf("\n[output cut: %d of %d bytes shown; ask for less data]", maxResult, len(text))
	}
	if strings.TrimSpace(text) == "" {
		text = "(no output)"
	}
	return text
}

// Refresh contacts the server and stores its tool list.
func (m *Manager) Refresh(ctx context.Context, id string) (db.Connector, error) {
	c, err := m.store.GetConnector(ctx, id)
	if err != nil {
		return c, err
	}
	s, c, err := m.load(ctx, c)
	if s != nil {
		s.close()
	}
	return c, remote(err)
}

// load connects to c, lists its tools and caches them. The session stays
// open for the caller (nil on failure); the failure is stored as the
// connector's last error.
func (m *Manager) load(ctx context.Context, c db.Connector) (*session, db.Connector, error) {
	var tools []ToolInfo
	var info *ServerInfo
	s, err := m.connect(ctx, c)
	if err == nil {
		if tools, info, err = s.loadTools(ctx); err != nil {
			s.close()
			s = nil
		}
	}
	if err != nil && errors.Is(err, context.Canceled) {
		return nil, c, err // stopped by the user: says nothing about the server
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	out, serr := m.store.UpdateConnector(sctx, c.ID, func(cur *db.Connector) error {
		if cur.URL != c.URL {
			return errors.New("the connector was changed meanwhile")
		}
		if err != nil {
			cur.LastError = cleanErr(err)
			return nil
		}
		now := time.Now()
		cur.LastError, cur.ToolsAt = "", &now
		cur.Tools, _ = json.Marshal(tools)
		cur.ServerInfo, _ = json.Marshal(info)
		return nil
	})
	if serr != nil {
		if s != nil {
			s.close()
		}
		if err == nil {
			err = serr
		}
		return nil, c, err
	}
	return s, out, err
}

// fresh reports whether the cached tool list can be used.
func (m *Manager) fresh(c db.Connector) bool {
	return c.ToolsAt != nil && time.Since(*c.ToolsAt) < m.opts.ToolsTTL
}

func findTool(ts []ToolInfo, name string) (ToolInfo, bool) {
	i := slices.IndexFunc(ts, func(t ToolInfo) bool { return t.Name == name })
	if i < 0 {
		return ToolInfo{}, false
	}
	return ts[i], true
}
