package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/mcp"
	"ai-chat/internal/mcp/mcptest"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/mock"
	"ai-chat/internal/share"
)

// connectorEnv is an API server with connectors enabled and a notes MCP
// server.
func connectorEnv(t *testing.T, ps ...provider.Provider) (store *fakeStore, api, notes string) {
	t.Helper()
	sealer, err := mcp.NewSealer(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	n := httptest.NewServer(mcptest.Handler(mcptest.NewServer()))
	t.Cleanup(n.Close)
	store = newFakeStore()
	_, ts := newTestServer(t, store, Options{MCP: mcp.New(mcptest.NewStore(), mcp.Options{Sealer: sealer,
		PrivateCIDRs: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PollInterval: 20 * time.Millisecond})}, ps...)
	return store, ts.URL, n.URL
}

func TestConnectorEndpoints(t *testing.T) {
	_, api, notes := connectorEnv(t)
	var v mcp.View
	if code := doJSON(t, "POST", api+"/api/connectors", map[string]any{"name": "Notes", "url": notes, "auth_type": "headers", "headers": map[string]string{"X-Key": "topsecret"}}, &v); code != 201 || v.Slug != "notes" || !v.Authorized {
		t.Fatalf("%d %+v", code, v)
	}
	if code := doJSON(t, "POST", api+"/api/connectors/"+v.ID+"/refresh", map[string]any{}, &v); code != 200 || len(v.Tools) != 3 || v.Info.Title != "Notes" {
		t.Fatalf("%d %+v", code, v)
	}
	if code := doJSON(t, "PATCH", api+"/api/connectors/"+v.ID, map[string]any{"tool_modes": map[string]string{"create_note": "allow"}}, &v); code != 200 || v.ToolModes["create_note"] != "allow" {
		t.Fatalf("%d %+v", code, v)
	}
	resp, err := http.Get(api + "/api/connectors")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	if !strings.Contains(b.String(), `"secrets":true`) || !strings.Contains(b.String(), "X-Key") || strings.Contains(b.String(), "topsecret") {
		t.Fatalf("%s", b.String())
	}
	for _, c := range []struct {
		method, path string
		body         any
		status       int
		code         string
	}{
		{"POST", "/api/connectors", map[string]any{"name": "x", "url": "ftp://x"}, 400, CodeBadRequest},
		{"POST", "/api/connectors", map[string]any{"name": "x", "url": "https://x.example", "nope": 1}, 400, CodeBadRequest},
		{"POST", "/api/connectors/" + v.ID + "/authorize", map[string]any{}, 400, CodeBadRequest}, // no Origin
		{"PATCH", "/api/connectors/00000000-0000-4000-8000-000000000000", map[string]any{}, 404, CodeNotFound},
		{"POST", "/api/tool-approvals/00000000-0000-4000-8000-000000000000", map[string]any{"decision": "allow"}, 404, CodeNotFound},
		{"POST", "/api/tool-approvals/00000000-0000-4000-8000-000000000000", map[string]any{"decision": "maybe"}, 400, CodeBadRequest},
		{"POST", "/api/conversations", map[string]any{"settings": map[string]any{"connectors": []string{"x"}}}, 400, CodeBadRequest},
	} {
		if code, eb := errorBodyOf(t, c.method, api+c.path, c.body); code != c.status || eb.Code != c.code {
			t.Errorf("%s %s: %d %+v", c.method, c.path, code, eb)
		}
	}
	// A server that is down: an error naming it, kept on the connector.
	down := httptest.NewServer(nil)
	down.Close()
	doJSON(t, "POST", api+"/api/connectors", map[string]any{"name": "Down", "url": down.URL}, &v)
	if code, eb := errorBodyOf(t, "POST", api+"/api/connectors/"+v.ID+"/refresh", map[string]any{}); code != 502 || eb.Code != CodeConnectorFailed {
		t.Fatalf("%d %+v", code, eb)
	}
	if code := doJSON(t, "DELETE", api+"/api/connectors/"+v.ID, map[string]any{}, nil); code != 204 {
		t.Fatalf("%d", code)
	}
	// An unknown callback state goes back to the page with an error.
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := hc.Get(api + "/connectors/callback?state=x&code=y")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if l := res.Header.Get("Location"); res.StatusCode != 303 || !strings.HasPrefix(l, "/connectors?error=") {
		t.Fatalf("%d %s", res.StatusCode, l)
	}
}

// A whole turn: search, read, a call that waits for approval, the answer.
func TestConnectorTurn(t *testing.T) {
	store, api, notes := connectorEnv(t, &mock.Provider{})
	var v mcp.View
	doJSON(t, "POST", api+"/api/connectors", map[string]any{"name": "Notes", "url": notes}, &v)
	c := createConv(t, api, map[string]any{"settings": map[string]any{"connectors": []string{v.ID}}})
	turn := func(content string, onWaiting func(id string)) (names []string, done map[string]any) {
		resp := postStream(t, context.Background(), api+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": content})
		defer resp.Body.Close()
		readSSE(t, resp.Body, func(ev sseEvent) bool {
			switch ev.name {
			case "part_end":
				p := ev.data["part"].(map[string]any)
				names = append(names, p["type"].(string)+":"+p["status"].(string))
				if p["status"] == mcp.StatusWaiting {
					onWaiting(p["approval"].(string))
				}
			case "done":
				done = ev.data["assistant_message"].(map[string]any)
			case "error":
				t.Errorf("%v", ev.data)
			}
			return true
		})
		return names, done
	}
	answer := func(decision string) func(string) {
		return func(id string) {
			if code := doJSON(t, "POST", api+"/api/tool-approvals/"+id, map[string]any{"decision": decision}, nil); code != 204 {
				t.Errorf("decide: %d", code)
			}
		}
	}
	names, done := turn(`[short] [mcp:search note] [mcp:call notes list_notes] [mcp:call notes create_note {"text":"hi"}]`, answer("allow"))
	if got := strings.Join(names, " "); got != "mcp_call:running mcp_call:done mcp_call:running mcp_call:done mcp_call:running mcp_call:waiting mcp_call:running mcp_call:done" {
		t.Fatalf("%s", got)
	}
	b, _ := json.Marshal(done["parts"])
	for _, want := range []string{`"action":"search"`, `"found":`, `buy milk`, `"tool_title":"Create a note"`, `created note 2`, `\"text\":\"hi\"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("parts without %s: %s", want, b)
		}
	}
	if strings.Contains(string(b), "approval") {
		t.Errorf("a finished call keeps its approval id: %s", b)
	}
	if names, _ = turn(`[short] [mcp:call notes create_note {"text":"no"}]`, answer("deny")); names[len(names)-1] != "mcp_call:denied" {
		t.Fatalf("%v", names)
	}

	// The client disconnects while a call waits: the generation goes on and
	// the stored answer still offers the approval. Then the user stops it.
	resp := postStream(t, context.Background(), api+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": `[mcp:call notes create_note {"text":"no"}]`})
	readSSE(t, resp.Body, func(ev sseEvent) bool {
		return ev.name != "part_end" || ev.data["part"].(map[string]any)["status"] != mcp.StatusWaiting
	})
	resp.Body.Close()
	waitLast := func(status, parts string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			store.mu.Lock()
			ok := false
			for _, m := range store.msgs {
				ok = ok || m.Role == db.RoleAssistant && m.Status == status && strings.Contains(string(m.Parts), parts)
			}
			store.mu.Unlock()
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %s answer with %s", status, parts)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitLast(db.StatusStreaming, `"approval":`)
	if code := doJSON(t, "POST", api+"/api/conversations/"+c.ID+"/stop", nil, nil); code != 200 {
		t.Fatalf("stop: %d", code)
	}
	waitLast(db.StatusInterrupted, `"status":"incomplete"`)
}

func TestConnectorsAreOptIn(t *testing.T) {
	var got provider.ClientTools
	p := &capsProvider{&scriptProvider{id: "s", run: func(_ context.Context, r provider.Request, ch chan<- provider.Event) {
		got = r.ClientTools
		ch <- provider.Event{Type: provider.EventDelta, Text: "ok"}
		ch <- provider.Event{Type: provider.EventDone}
	}}, provider.Capabilities{ClientTools: true}}
	_, api, notes := connectorEnv(t, p)
	var v mcp.View
	doJSON(t, "POST", api+"/api/connectors", map[string]any{"name": "Notes", "url": notes}, &v)
	c := createConv(t, api, nil)
	send := func(settings any) (notice string) {
		resp := postStream(t, context.Background(), api+"/api/conversations/"+c.ID+"/messages", map[string]any{"content": "q", "settings": settings})
		defer resp.Body.Close()
		readSSE(t, resp.Body, func(ev sseEvent) bool {
			if ev.name == "notice" {
				b, _ := json.Marshal(ev.data)
				notice = string(b)
			}
			return true
		})
		return notice
	}
	if send(nil); got != nil {
		t.Fatal("connectors without the setting")
	}
	if send(map[string]any{"connectors": []string{v.ID}}); got == nil || len(got.Defs()) != 2 {
		t.Fatalf("%v", got)
	}
	p.caps.ClientTools, got = false, nil
	if n := send(nil); got != nil || n != `{"detail":{"connectors":false},"kind":"tools_effective"}` {
		t.Fatalf("%v %s", got, n)
	}
	p.caps.ClientTools = true
	if send(map[string]any{"connectors": []string{}}); got != nil {
		t.Fatal("connectors after turning them off")
	}
}

func TestGuestsHaveNoConnectors(t *testing.T) {
	pol := share.Policy{}
	pol.Features.WebSearch = true
	if share.GuestCaps(pol, "anthropic", provider.Capabilities{ClientTools: true}).ClientTools {
		t.Error("guest capabilities include client tools")
	}
	if s := guestSettings(pol, ConversationSettings{Connectors: []string{"x"}}); s.Connectors != nil {
		t.Error("guest settings keep connectors")
	}
	if checkGuestSettings(pol, &settingsInput{Connectors: &[]string{}}) == nil {
		t.Error("a guest may set connectors")
	}
}
