//go:build integration

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
	"ai-chat/internal/share"
)

// Share link HTTP integration tests (docs/share-links-design.md 10 S2):
// the production root handler (owner chain + public chain) over TLS on a
// real PostgreSQL. Run: go test -race -tags integration -run '^TestShare' ./internal/api/

// --- tests -----------------------------------------------------------------------------

func TestShareGuestFlowAndContract(t *testing.T) {
	e := newShareEnv(t, envConfig{opts: func(o *Options) { o.TitleModel = "mock:m1" }})
	// O3, O4: defaults and validation.
	r := e.owner("GET", "/api/share/defaults", nil)
	if r.code != 200 {
		t.Fatalf("defaults %d", r.code)
	}
	r = e.owner("POST", "/api/share/policy/validate", map[string]any{"policy": json.RawMessage(guestPolicy().MustJSON()), "for": "link"})
	if r.code != 200 {
		t.Fatalf("validate %d %s", r.code, r.body)
	}
	bad := guestPolicy()
	bad.Limits.Link.Turns = 0
	r = e.owner("POST", "/api/share/policy/validate", map[string]any{"policy": json.RawMessage(bad.MustJSON())})
	var ve struct {
		Code   string `json:"code"`
		Detail struct {
			Errors []share.FieldError `json:"errors"`
		} `json:"detail"`
	}
	r.json(t, &ve)
	if r.code != 400 || ve.Code != CodeInvalidPolicy || len(ve.Detail.Errors) == 0 || ve.Detail.Errors[0].Path != "limits.link.turns" {
		t.Fatalf("invalid: %d %s", r.code, r.body)
	}
	// O6 template, O10 link.
	r = e.owner("POST", "/api/share/templates", map[string]any{"name": "basic", "policy": json.RawMessage(guestPolicy().MustJSON()), "default_duration_seconds": 3600})
	if r.code != 201 {
		t.Fatalf("template %d %s", r.code, r.body)
	}
	if r2 := e.owner("POST", "/api/share/templates", map[string]any{"name": "basic", "policy": json.RawMessage(guestPolicy().MustJSON())}); r2.code != 409 || r2.errCode() != CodeConflict {
		t.Fatalf("dup template %d %s", r2.code, r2.body)
	}
	var tmpl struct {
		ID string `json:"id"`
	}
	r.json(t, &tmpl)
	linkID, lid, secret := e.createLink(guestPolicy(), map[string]any{"template_id": tmpl.ID})

	// G1: cookie attributes.
	g := e.newGuest(lid)
	r = g.exchange(secret)
	if r.code != 201 {
		t.Fatalf("exchange %d %s", r.code, r.body)
	}
	sc := r.hdr.Get("Set-Cookie")
	for _, want := range []string{"__Host-aichat_g_" + lid + "=", "Path=/", "Secure", "HttpOnly", "SameSite=Strict", "Max-Age="} {
		if !strings.Contains(sc, want) {
			t.Fatalf("Set-Cookie %q lacks %q", sc, want)
		}
	}
	if strings.Contains(strings.ToLower(sc), "domain=") {
		t.Fatalf("Set-Cookie has a Domain: %q", sc)
	}
	var ex struct {
		Link    guestLinkJSON    `json:"link"`
		Session guestSessionJSON `json:"session"`
	}
	r.json(t, &ex)
	if ex.Link.ID != lid || ex.Link.Label != "test" || ex.Session.ExpiresAt.IsZero() {
		t.Fatalf("%+v", ex)
	}
	// A live cookie is reused (200).
	if r := g.exchange(secret); r.code != 200 {
		t.Fatalf("reuse %d %s", r.code, r.body)
	}
	// G3–G6.
	r = g.do("GET", "/me", nil)
	var me struct {
		Link    guestLinkJSON    `json:"link"`
		Session guestSessionJSON `json:"session"`
		Policy  guestPolicyView  `json:"policy"`
		Quota   share.Quota      `json:"quota"`
		Build   string           `json:"build"`
	}
	r.json(t, &me)
	if r.code != 200 || me.Quota.Session == nil || me.Policy.MaxMessageChars != 20000 || me.Policy.Features.WebSearch {
		t.Fatalf("me %d %s", r.code, r.body)
	}
	if r := g.do("PATCH", "/me", map[string]any{"display_name": "  Alex\u0007 "}); r.code != 200 || !strings.Contains(string(r.body), `"display_name":"Alex"`) {
		t.Fatalf("patch me %d %s", r.code, r.body)
	}
	// An empty or blank name clears it; one over 40 characters is refused.
	if r := g.do("PATCH", "/me", map[string]any{"display_name": "  "}); r.code != 200 || !strings.Contains(string(r.body), `"display_name":""`) {
		t.Fatalf("clear name %d %s", r.code, r.body)
	}
	if r := g.do("PATCH", "/me", map[string]any{"display_name": strings.Repeat("가", 41)}); r.code != 400 {
		t.Fatalf("long name %d %s", r.code, r.body)
	}
	if r := g.do("PATCH", "/me", map[string]any{"display_name": "\u200b"}); r.code != 400 {
		t.Fatalf("invisible-only name %d %s", r.code, r.body)
	}
	if r := g.do("PATCH", "/me", map[string]any{"display_name": "Alex"}); r.code != 200 {
		t.Fatalf("patch me again %d %s", r.code, r.body)
	}
	r = g.do("GET", "/models", nil)
	var models struct {
		Providers []providerJSON    `json:"providers"`
		Default   map[string]string `json:"default"`
		Limits    map[string]any    `json:"limits"`
	}
	r.json(t, &models)
	if len(models.Providers) != 1 || len(models.Providers[0].Models) != 2 || models.Default["model"] != "m1" || models.Limits["attachments"] != true {
		t.Fatalf("models %s", r.body)
	}
	// G8 + G12: a turn.
	cid := g.newConversation()
	code, evs, _ := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "hi"})
	if code != 200 {
		t.Fatalf("send %d", code)
	}
	done := lastEvent(evs, "done")
	if done == nil || done["quota"] == nil || done["title_pending"] != false {
		t.Fatalf("done %v (events %v)", done, evs)
	}
	if conv := lastEvent(evs, "message")["conversation"].(map[string]any); conv["system_prompt"] != "" {
		t.Fatalf("message conversation %v", conv)
	}
	e.waitStreams()
	// G9 shows the messages; the ledger row is settled with actual values.
	r = g.do("GET", "/conversations/"+cid, nil)
	var gc struct {
		Conversation guestConversationJSON `json:"conversation"`
		Messages     []map[string]any      `json:"messages"`
	}
	r.json(t, &gc)
	if len(gc.Messages) != 2 || gc.Messages[1]["content"] != "hello guest" {
		t.Fatalf("conversation %s", r.body)
	}
	u := e.lastUsage(linkID)
	if u.Status != "settled" || u.Charged == nil || u.Charged.InputTokens != 30 || u.Charged.OutputTokens != 7 || !*u.UsageFinal || !*u.CountsTurn {
		t.Fatalf("usage %+v %+v", u, u.Charged)
	}
	// Owner views (O16, O19, O20, O22).
	if r := e.owner("GET", "/api/share/links/"+linkID+"/sessions", nil); r.code != 200 || !strings.Contains(string(r.body), `"turns":1`) {
		t.Fatalf("sessions %d %s", r.code, r.body)
	}
	if r := e.owner("GET", "/api/share/links/"+linkID+"/conversations", nil); r.code != 200 || !strings.Contains(string(r.body), cid) {
		t.Fatalf("O19 %d %s", r.code, r.body)
	}
	if r := e.owner("GET", "/api/share/links/"+linkID+"/conversations/"+cid, nil); r.code != 200 || !strings.Contains(string(r.body), "hello guest") {
		t.Fatalf("O20 %d %s", r.code, r.body)
	}
	if r := e.owner("GET", "/api/share/links/"+linkID+"/audit", nil); r.code != 200 || !strings.Contains(string(r.body), "link.create") {
		t.Fatalf("O22 %d %s", r.code, r.body)
	}
	if r := e.owner("POST", "/api/share/links/"+linkID+"/recalc", map[string]any{}); r.code != 200 {
		t.Fatalf("O23 %d %s", r.code, r.body)
	}
	// Guest auto titles are off; the owner's work.
	oc := createConvOwner(t, e)
	b, _ := json.Marshal(map[string]any{"content": "owner hi"})
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/conversations/"+oc+"/messages", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Auth-Request-Email", testOwner)
	req.Header.Set("X-AI-Chat-Route", "owner")
	res, err := e.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(raw), `"title_pending":true`) {
		t.Fatalf("owner title job not started: %s", raw)
	}
	// Every guest response was no-store.
	for _, s := range g.seen {
		if !strings.HasSuffix(s, "no-store") && !strings.HasSuffix(s, "no-store, no-transform") {
			t.Errorf("not no-store: %s", s)
		}
	}
}

func createConvOwner(t *testing.T, e *shareEnv) string {
	r := e.owner("POST", "/api/conversations", map[string]any{"provider": "mock", "model": "m1"})
	if r.code != 201 {
		t.Fatalf("owner conversation %d %s", r.code, r.body)
	}
	var c struct {
		ID string `json:"id"`
	}
	r.json(t, &c)
	return c.ID
}

func TestShareCookieRules(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	l1, lid1, s1 := e.createLink(guestPolicy(), nil)
	_, lid2, s2 := e.createLink(guestPolicy(), nil)
	a := e.joined(lid1, s1)
	// No cookie.
	if r := e.newGuest(lid1).do("GET", "/me", nil); r.code != 401 || r.errCode() != CodeGuestSessionRequired {
		t.Fatalf("no cookie %d %s", r.code, r.body)
	}
	// Link 1's cookie on link 2's paths: 401.
	cross := &guest{c: a.c, lid: lid2, e: e}
	if r := cross.do("GET", "/me", nil); r.code != 401 {
		t.Fatalf("cross-link cookie %d", r.code)
	}
	_ = s2
	// Duplicate cookies: 401 and a deletion cookie.
	u, _ := url.Parse(e.ts.URL)
	var val string
	for _, c := range a.c.Jar.Cookies(u) {
		if c.Name == "__Host-aichat_g_"+lid1 {
			val = c.Value
		}
	}
	req, _ := http.NewRequest("GET", e.ts.URL+"/api/guest/"+lid1+"/me", nil)
	req.Header.Add("Cookie", "__Host-aichat_g_"+lid1+"="+val)
	req.Header.Add("Cookie", "__Host-aichat_g_"+lid1+"="+share.NewSecret())
	res, err := e.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 || !strings.Contains(res.Header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("duplicate: %d %q", res.StatusCode, res.Header.Get("Set-Cookie"))
	}
	// Revoked session: 403 session_revoked.
	var sess struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
	}
	e.owner("GET", "/api/share/links/"+l1+"/sessions", nil).json(t, &sess)
	if r := e.owner("POST", "/api/share/links/"+l1+"/sessions/"+sess.Sessions[0].ID+"/revoke", map[string]any{}); r.code != 200 {
		t.Fatalf("revoke session %d %s", r.code, r.body)
	}
	if r := a.do("GET", "/me", nil); r.code != 403 || r.errCode() != CodeSessionRevoked {
		t.Fatalf("revoked session %d %s", r.code, r.body)
	}
	// G2 deletes the cookie.
	if r := a.do("DELETE", "/session", nil); r.code != 204 || !strings.Contains(r.hdr.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("logout %d %q", r.code, r.hdr.Get("Set-Cookie"))
	}
}

func TestShareDevCookieOnPlainHTTP(t *testing.T) {
	e := newShareEnv(t, envConfig{opts: func(o *Options) { o.Share.Dev = true }})
	_, lid, secret := e.createLink(guestPolicy(), nil)
	plain := httptest.NewServer(e.root(e.srv))
	defer plain.Close()
	r := do(t, plain.Client(), "POST", plain.URL+"/api/guest/"+lid+"/session", map[string]any{"secret": secret}, nil)
	sc := r.hdr.Get("Set-Cookie")
	if r.code != 201 || !strings.HasPrefix(sc, "aichat_g_"+lid+"=") || strings.Contains(sc, "Secure") {
		t.Fatalf("dev cookie %d %q", r.code, sc)
	}
}

func TestShareTokenGuessing(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	e := newShareEnv(t, envConfig{opts: func(o *Options) {
		o.Share.IPRequestsPerMinute, o.Share.ExchangesPerMinute, o.Share.SessionsPerHour = 120, 10, 5
	}})
	_, lid, secret := e.createLink(guestPolicy(), nil)
	g := e.newGuest(lid)
	unknown := e.newGuest(share.NewLID())
	var first resp
	for i := 0; i < 9; i++ {
		r := g.exchange(share.NewSecret())
		if r.code != 404 || r.errCode() != CodeLinkNotFound {
			t.Fatalf("wrong secret %d: %d %s", i, r.code, r.body)
		}
		if i == 0 {
			first = r
		}
	}
	// Unknown link and wrong secret: the same answer.
	r := unknown.exchange(share.NewSecret())
	if r.code != first.code || string(r.body) != string(first.body) {
		t.Fatalf("unknown link %d %s vs %s", r.code, r.body, first.body)
	}
	// 11th exchange from this IP: 429 with Retry-After.
	r = g.exchange(secret)
	if r.code != 429 || r.errCode() != CodeRateLimited || r.hdr.Get("Retry-After") == "" {
		t.Fatalf("11th: %d %s", r.code, r.body)
	}
	// Secrets and cookie values never reach the logs.
	e2 := newShareEnv(t, envConfig{})
	_, lid2, secret2 := e2.createLink(guestPolicy(), nil)
	g2 := e2.joined(lid2, secret2)
	g2.do("GET", "/me", nil)
	u, _ := url.Parse(e2.ts.URL)
	for _, c := range g2.c.Jar.Cookies(u) {
		if strings.Contains(logs.String(), c.Value) {
			t.Fatal("a cookie value was logged")
		}
	}
	if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), secret2) {
		t.Fatal("a link secret was logged")
	}
}

func TestShareCrossAccess(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	link1, lid1, s1 := e.createLink(guestPolicy(), nil)
	link2, lid2, s2 := e.createLink(guestPolicy(), nil)
	a, b := e.joined(lid1, s1), e.joined(lid1, s1)
	c := e.joined(lid2, s2)
	img := providertest.LabelPNG("A", 2)
	upload := func(g *guest, conv string) string {
		req, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+g.lid+"/attachments?name=a.png&conversation_id="+conv, bytes.NewReader(img))
		req.Header.Set("Content-Type", "image/png")
		req.Header.Set("X-AI-Chat-Upload", "1")
		res, err := g.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(res.Body).Decode(&m)
		if res.StatusCode != 201 {
			t.Fatalf("upload %d %v", res.StatusCode, m)
		}
		return m["id"].(string)
	}
	aConv := a.newConversation()
	aAtt := upload(a, aConv)
	aDraft := upload(a, "")
	code, evs, _ := a.sse("/conversations/"+aConv+"/messages", map[string]any{"content": "mine", "attachment_ids": []string{aAtt}})
	if code != 200 || lastEvent(evs, "done") == nil {
		t.Fatalf("a's turn %d %v", code, evs)
	}
	aMsg := lastEvent(evs, "done")["assistant_message"].(map[string]any)["id"].(string)
	e.waitStreams()
	ownerConv := createConvOwner(t, e)

	notFound := func(who string, r resp) {
		t.Helper()
		if r.code != 404 {
			t.Errorf("%s: %d %s", who, r.code, r.body)
		}
	}
	for name, g := range map[string]*guest{"same-link guest": b, "other-link guest": c} {
		notFound(name+" G9", g.do("GET", "/conversations/"+aConv, nil))
		notFound(name+" G10", g.do("PATCH", "/conversations/"+aConv, map[string]any{"title": "x"}))
		notFound(name+" G11", g.do("DELETE", "/conversations/"+aConv, nil))
		notFound(name+" G16", g.do("GET", "/attachments/"+aAtt, nil))
		notFound(name+" G16 draft", g.do("GET", "/attachments/"+aDraft, nil))
		notFound(name+" G17", g.do("GET", "/messages/"+aMsg+"/search-suggestion", nil))
		for p, body := range map[string]map[string]any{"/messages": {"content": "x"}, "/regenerate": {}, "/edit": {"message_id": aMsg, "content": "x"}} {
			if code, _, raw := g.sse("/conversations/"+aConv+p, body); code != 404 {
				t.Errorf("%s %s: %d %s", name, p, code, raw)
			}
		}
		if r := g.do("GET", "/conversations", nil); strings.Contains(string(r.body), aConv) {
			t.Errorf("%s lists a's conversation", name)
		}
	}
	// b cannot bind a's draft (atomic binding): attachment_expired.
	bConv := b.newConversation()
	if code, _, raw := b.sse("/conversations/"+bConv+"/messages", map[string]any{"content": "x", "attachment_ids": []string{aDraft}}); code != 409 || !strings.Contains(raw, CodeAttachmentExpired) {
		t.Errorf("bind another guest's draft: %d %s", code, raw)
	}
	// Guests cannot reach owner data.
	notFound("guest -> owner conversation", a.do("GET", "/conversations/"+ownerConv, nil))
	if r := a.do("GET", "/conversations", nil); strings.Contains(string(r.body), ownerConv) {
		t.Error("guest lists the owner's conversation")
	}
	// The owner API does not show guest data; O19–O21 only for the right link.
	notFound("owner G-conv via owner API", e.owner("GET", "/api/conversations/"+aConv, nil))
	notFound("owner G-att via owner API", e.owner("GET", "/api/attachments/"+aAtt, nil))
	notFound("owner suggestion", e.owner("GET", "/api/messages/"+aMsg+"/search-suggestion", nil))
	if r := e.owner("GET", "/api/conversations", nil); strings.Contains(string(r.body), aConv) {
		t.Error("owner list shows a guest conversation")
	}
	notFound("O20 wrong link", e.owner("GET", "/api/share/links/"+link2+"/conversations/"+aConv, nil))
	notFound("O21 wrong link", e.owner("GET", "/api/share/links/"+link2+"/attachments/"+aAtt, nil))
	r := e.owner("GET", "/api/share/links/"+link1+"/attachments/"+aAtt, nil)
	if r.code != 200 || r.hdr.Get("Cache-Control") != "no-store" || r.hdr.Get("ETag") != "" {
		t.Errorf("O21: %d %v", r.code, r.hdr)
	}
	// The guest's own attachment: no-store, no ETag.
	r = a.do("GET", "/attachments/"+aAtt, nil)
	if r.code != 200 || r.hdr.Get("Cache-Control") != "no-store" || r.hdr.Get("ETag") != "" {
		t.Errorf("G16: %d %v", r.code, r.hdr)
	}
	// An owner's draft cannot be bound by a guest; a guest's by the owner.
	if code, _, raw := a.sse("/conversations/"+aConv+"/messages", map[string]any{"content": "x", "attachment_ids": []string{ownerDraft(t, e)}}); code != 409 {
		t.Errorf("guest binds owner draft: %d %s", code, raw)
	}
	r = e.owner("POST", "/api/conversations/"+ownerConv+"/messages", map[string]any{"content": "x", "attachment_ids": []string{aDraft}})
	if r.code != 409 || r.errCode() != CodeAttachmentExpired {
		t.Errorf("owner binds guest draft: %d %s", r.code, r.body)
	}
}

func ownerDraft(t *testing.T, e *shareEnv) string {
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/attachments?name=o.png", bytes.NewReader(providertest.LabelPNG("O", 2)))
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set("X-AI-Chat-Upload", "1")
	req.Header.Set("X-Auth-Request-Email", testOwner)
	req.Header.Set("X-AI-Chat-Route", "owner")
	res, err := e.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(res.Body).Decode(&m)
	if res.StatusCode != 201 {
		t.Fatalf("owner upload %d %v", res.StatusCode, m)
	}
	return m["id"].(string)
}

func TestSharePromptNeverExposed(t *testing.T) {
	const sentinel = "SENTINEL-7f3a-secret-prompt"
	e := newShareEnv(t, envConfig{})
	p := guestPolicy()
	p.SystemPrompt = sentinel
	linkID, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	var bodies []string
	add := func(r resp) { bodies = append(bodies, string(r.body)) }
	add(g.do("GET", "/me", nil))
	add(g.do("GET", "/models", nil))
	r := g.do("POST", "/conversations", map[string]any{"title": "t"})
	add(r)
	var c struct {
		ID string `json:"id"`
	}
	r.json(t, &c)
	add(g.do("GET", "/conversations", nil))
	add(g.do("PATCH", "/conversations/"+c.ID, map[string]any{"title": "u"}))
	_, evs, raw := g.sse("/conversations/"+c.ID+"/messages", map[string]any{"content": "hi"})
	bodies = append(bodies, raw)
	e.waitStreams()
	if got := e.prov.last().System; got != sentinel {
		t.Fatalf("the provider did not get the fixed prompt: %q", got)
	}
	_, _, raw = g.sse("/conversations/"+c.ID+"/regenerate", map[string]any{})
	bodies = append(bodies, raw)
	e.waitStreams()
	var conv struct {
		Messages []struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"messages"`
	}
	r = g.do("GET", "/conversations/"+c.ID, nil)
	add(r)
	r.json(t, &conv)
	_, _, raw = g.sse("/conversations/"+c.ID+"/edit", map[string]any{"message_id": conv.Messages[0].ID, "content": "edited"})
	bodies = append(bodies, raw)
	e.waitStreams()
	add(g.do("GET", "/conversations/"+c.ID, nil))
	add(g.do("GET", "/quota", nil))
	add(e.owner("GET", "/api/share/links/"+linkID+"/conversations/"+c.ID, nil))
	for i, b := range bodies {
		if strings.Contains(b, sentinel) {
			t.Fatalf("response %d exposes the fixed prompt: %s", i, b)
		}
	}
	if len(evs) == 0 {
		t.Fatal("no events")
	}
	// The guest request types have no system_prompt field.
	if r := g.do("PATCH", "/conversations/"+c.ID, map[string]any{"system_prompt": "x"}); r.code != 400 {
		t.Fatalf("patch system_prompt: %d", r.code)
	}
	if r := g.do("POST", "/conversations", map[string]any{"system_prompt": "x"}); r.code != 400 {
		t.Fatalf("create with system_prompt: %d", r.code)
	}
}

func TestShareCapReachedAndPolicyChecks(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	p := guestPolicy()
	p.Limits.Link.Turns = 3
	p.Models.GuestCanChoose = false
	p.Features.Regenerate = false
	p.Features.WebSearch, p.Features.WebFetch = false, false
	_, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	for i := 0; i < 3; i++ {
		if code, evs, raw := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": fmt.Sprint("turn ", i)}); code != 200 || lastEvent(evs, "done") == nil {
			t.Fatalf("turn %d: %d %s", i, code, raw)
		}
		e.waitStreams()
	}
	code, _, raw := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "one more"})
	if code != 403 || !strings.Contains(raw, `"metric":"turns"`) || !strings.Contains(raw, CodeQuotaExhausted) {
		t.Fatalf("over the cap: %d %s", code, raw)
	}
	var q share.Quota
	g.do("GET", "/quota", nil).json(t, &q)
	if q.Exhausted == nil || q.Exhausted.Scope != "link" || q.Exhausted.Metric != "turns" {
		t.Fatalf("quota %+v", q.Exhausted)
	}
	// Policy refusals.
	if code, _, raw := g.sse("/conversations/"+cid+"/regenerate", map[string]any{}); code != 403 || !strings.Contains(raw, CodeForbiddenByPolicy) {
		t.Fatalf("regenerate off: %d %s", code, raw)
	}
	if r := g.do("PATCH", "/conversations/"+cid, map[string]any{"provider": "mock", "model": "m2"}); r.code != 400 || r.errCode() != CodeForbiddenByPolicy {
		t.Fatalf("model choice off: %d %s", r.code, r.body)
	}
	if r := g.do("PATCH", "/conversations/"+cid, map[string]any{"settings": map[string]any{"web_search": true}}); r.code != 400 || r.errCode() != CodeForbiddenByPolicy {
		t.Fatalf("setting above the policy: %d %s", r.code, r.body)
	}
	if r := g.do("PATCH", "/conversations/"+cid, map[string]any{"settings": map[string]any{"effort": "max"}}); r.code != 400 {
		t.Fatalf("effort above the policy: %d %s", r.code, r.body)
	}
}

// meter runs one turn with the given provider stream and returns the
// ledger row and the stream events.
func meter(t *testing.T, e *shareEnv, linkID string, g *guest, content string) (usageRow, []sseEvent) {
	t.Helper()
	cid := g.newConversation()
	_, evs, _ := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": content})
	e.waitStreams()
	return e.lastUsage(linkID), evs
}

func TestShareMissingUsageChargedOnEveryPath(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	p := guestPolicy()
	p.Limits.Session = share.SessionLimits{}
	linkID, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	full := func(name string, u usageRow) {
		t.Helper()
		if u.Status != "settled" || u.Charged == nil || u.Charged.OutputTokens != u.Reserved.OutputTokens ||
			u.Charged.InputTokens < u.Reserved.InputTokens || *u.UsageFinal || !*u.CountsTurn {
			t.Errorf("%s: %+v charged %+v", name, u, u.Charged)
		}
	}
	// Normal end without any usage.
	e.prov.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventDelta, Text: "no usage"}
		ch <- provider.Event{Type: provider.EventDone, StopReason: "end_turn"}
	}
	u, _ := meter(t, e, linkID, g, "a")
	full("no usage", u)
	// Usage that never became final, then an error.
	e.prov.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: 5, InputFinal: true}}
		ch <- provider.Event{Type: provider.EventDelta, Text: "part"}
		ch <- provider.Event{Type: provider.EventError, Err: errors.New("boom")}
	}
	u, _ = meter(t, e, linkID, g, "b")
	full("error after partial usage", u)
	// Client stop mid-stream (the stop endpoint; a disconnect alone no
	// longer stops the generation).
	cancelled := make(chan struct{})
	e.prov.run = trickle(cancelled)
	cid := g.newConversation()
	ctx, cancel := context.WithCancel(context.Background())
	b, _ := json.Marshal(map[string]any{"content": "c"})
	req, _ := http.NewRequestWithContext(ctx, "POST", e.ts.URL+"/api/guest/"+lid+"/conversations/"+cid+"/messages", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	res, err := g.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// Stop once output arrived (the turn was dispatched).
	br := bufio.NewReader(res.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before output: %v", err)
		}
		if strings.HasPrefix(line, "event: delta") {
			break
		}
	}
	sreq, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+lid+"/conversations/"+cid+"/stop", strings.NewReader(`{}`))
	sreq.Header.Set("Content-Type", "application/json")
	sres, err := g.c.Do(sreq)
	if err != nil {
		t.Fatal(err)
	}
	sbody, _ := io.ReadAll(sres.Body)
	sres.Body.Close()
	if sres.StatusCode != 200 || !strings.Contains(string(sbody), `"stopped":true`) {
		t.Fatalf("client stop: %d %s", sres.StatusCode, sbody)
	}
	cancel()
	res.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("client stop: the provider was not cancelled")
	}
	e.waitStreams()
	full("client stop", e.lastUsage(linkID))
	// The provider refused the request (429, no usage): a turn, no tokens.
	e.prov.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventError, Err: provider.NewError(provider.KindRateLimit, "X", 429, "rate limited")}
	}
	u, _ = meter(t, e, linkID, g, "d")
	if *u.Outcome != share.OutcomeRejected || !*u.CountsTurn || u.Charged.InputTokens != 0 || u.Charged.OutputTokens != 0 || !*u.Dispatched {
		t.Errorf("rejected: %+v %+v", u, u.Charged)
	}
	// Final usage: the actual values.
	e.prov.run = answer("ok", 11, 3)
	u, _ = meter(t, e, linkID, g, "e")
	if u.Charged.InputTokens != 11 || u.Charged.OutputTokens != 3 || !*u.UsageFinal {
		t.Errorf("final: %+v", u.Charged)
	}
	// Pre-dispatch failures are refunded: the exact count exceeds the
	// remaining input (true-up) -> quota_exhausted.
	e.prov.count = func(provider.Request) (int, error) { return 3_000_000, nil }
	u, evs := meter(t, e, linkID, g, "f")
	if k := lastEvent(evs, "error"); k == nil || k["kind"] != KindContextBudgetExceeded {
		t.Errorf("true-up over the turn cap: %v", k)
	}
	if *u.Dispatched || *u.CountsTurn || u.Charged.InputTokens != 0 || u.Charged.OutputTokens != 0 {
		t.Errorf("pre-dispatch refund: %+v %+v", u, u.Charged)
	}
	e.prov.count = func(provider.Request) (int, error) { return 40_000, nil } // under the turn cap (50k)
	pp := guestPolicy()
	pp.Limits.Session = share.SessionLimits{}
	pp.Limits.Link.InputTokens = 30_000
	link2, lid2, s2 := e.createLink(pp, nil)
	g2 := e.joined(lid2, s2)
	u, evs = meter(t, e, link2, g2, "g")
	if k := lastEvent(evs, "error"); k == nil || k["kind"] != KindQuotaExhausted || k["quota"] == nil {
		t.Errorf("true-up over the link quota: %v", k)
	}
	if *u.Dispatched || *u.CountsTurn || u.Charged.InputTokens != 0 {
		t.Errorf("pre-dispatch refund: %+v %+v", u, u.Charged)
	}
	// Counting failed and the byte bound is not exact (long message): retryable.
	e.prov.count = func(provider.Request) (int, error) { return 0, errors.New("count down") }
	pp.Limits.Link.InputTokens = 2_000_000
	pp.Limits.Turn.MaxInputTokens = 1000
	link3, lid3, s3 := e.createLink(pp, nil)
	g3 := e.joined(lid3, s3)
	u, evs = meter(t, e, link3, g3, strings.Repeat("x", 3000))
	if k := lastEvent(evs, "error"); k == nil || k["kind"] != KindInputCountFailed {
		t.Errorf("count failure: %v", k)
	}
	if *u.Dispatched || u.Charged.InputTokens != 0 {
		t.Errorf("count failure refund: %+v", u)
	}
	// Counting failed but the bound is exact: dispatched on the bound.
	e.prov.run = answer("ok", 4, 2)
	u, evs = meter(t, e, link3, g3, "short")
	if lastEvent(evs, "done") == nil || !*u.Dispatched {
		t.Errorf("exact bound without a count: %v %+v", evs, u)
	}
	e.prov.count = nil
	// Every reservation is back to zero and the recount agrees.
	for _, id := range []string{linkID, link2, link3} {
		l, _ := e.store.GetLink(context.Background(), id)
		c := l.Counters
		if c.TurnsReserved != 0 || c.InReserved != 0 || c.OutReserved != 0 {
			t.Errorf("link %s reserved left: %+v", id, c)
		}
		if err := e.store.RecalcShareCounters(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		l2, _ := e.store.GetLink(context.Background(), id)
		if l2.Counters != c {
			t.Errorf("recount differs: %+v vs %+v", l2.Counters, c)
		}
	}
}

func TestShareMissingAttachmentIsPreDispatch(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	linkID, lid, secret := e.createLink(guestPolicy(), nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+lid+"/attachments?name=a.png&conversation_id="+cid, bytes.NewReader(providertest.LabelPNG("M", 2)))
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set("X-AI-Chat-Upload", "1")
	res, err := g.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.NewDecoder(res.Body).Decode(&m)
	res.Body.Close()
	st, err := e.store.GetAttachment(context.Background(), db.LinkReadScope(linkID), m["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	_ = e.blob.Remove(context.Background(), st.ObjectKey)
	_, evs, _ := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "x", "attachment_ids": []string{st.ID}})
	e.waitStreams()
	u := e.lastUsage(linkID)
	if k := lastEvent(evs, "error"); k == nil || k["kind"] != provider.KindAttachment || *u.Dispatched || *u.CountsTurn {
		t.Fatalf("%v %+v", k, u)
	}
}

func TestShareRevocationCancelsStream(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	// A second server on the same database (another pod): only its
	// watcher can see the revocation.
	srv2 := New(e.store, provider.NewRegistry(e.prov), Options{Blob: e.blob, Share: ShareOptions{Enabled: true,
		WatchInterval: 50 * time.Millisecond, WatchTimeout: time.Second, WatchFailClosed: 2 * time.Second}})
	ts2 := httptest.NewTLSServer(e.root(srv2))
	defer ts2.Close()

	run := func(name string, base string, act func(linkID string)) {
		t.Helper()
		linkID, lid, secret := e.createLink(guestPolicy(), nil)
		g := e.joined(lid, secret)
		cid := g.newConversation()
		cancelled := make(chan struct{})
		e.prov.run = trickle(cancelled)
		b, _ := json.Marshal(map[string]any{"content": "stream"})
		req, _ := http.NewRequest("POST", base+"/api/guest/"+lid+"/conversations/"+cid+"/messages", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		res, err := g.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		evs := make(chan sseEvent, 1000)
		go func() {
			readSSE(t, res.Body, func(ev sseEvent) bool { evs <- ev; return true })
			close(evs)
		}()
		// Wait for output, then act.
		for ev := range evs {
			if ev.name == "delta" {
				break
			}
		}
		start := time.Now()
		act(linkID)
		var last sseEvent
		for ev := range evs {
			last = ev
		}
		took := time.Since(start)
		select {
		case <-cancelled:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the provider was not cancelled", name)
		}
		if last.name != "error" || last.data["kind"] != KindLinkRevoked {
			t.Fatalf("%s: last event %v", name, last)
		}
		if took > 3*time.Second {
			t.Fatalf("%s: took %s", name, took)
		}
		e.waitStreams()
		u := e.lastUsage(linkID)
		if u.Status != "settled" || *u.Outcome != share.OutcomeRevoked {
			t.Fatalf("%s: usage %+v", name, u)
		}
	}
	// Same process: the owner action cancels at once.
	run("revoke (same pod)", e.ts.URL, func(id string) { e.owner("POST", "/api/share/links/"+id+"/revoke", map[string]any{}) })
	run("delete (same pod)", e.ts.URL, func(id string) { e.owner("DELETE", "/api/share/links/"+id, nil) })
	// Another process: its watcher notices (here within ~50ms; 5s+2s in production).
	run("revoke (other pod)", ts2.URL, func(id string) { e.owner("POST", "/api/share/links/"+id+"/revoke", map[string]any{}) })
	run("kill switch (other pod)", ts2.URL, func(string) {
		e.owner("PUT", "/api/share/settings", map[string]any{"enabled": false})
	})
	e.owner("PUT", "/api/share/settings", map[string]any{"enabled": true})
	run("session revoke (other pod)", ts2.URL, func(id string) {
		var s struct {
			Sessions []struct {
				ID string `json:"id"`
			} `json:"sessions"`
		}
		e.owner("GET", "/api/share/links/"+id+"/sessions", nil).json(t, &s)
		e.owner("POST", "/api/share/links/"+id+"/sessions/"+s.Sessions[0].ID+"/revoke", map[string]any{})
	})
}

// failingWatch makes the watcher's check fail (an unreachable database).
type failingWatch struct{ *db.Store }

func (failingWatch) GuestStreamAllowed(context.Context, string) (bool, error) {
	return false, errors.New("db unreachable")
}

func TestShareWatcherFailsClosed(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	srv := New(failingWatch{e.store}, provider.NewRegistry(e.prov), Options{Blob: e.blob, Share: ShareOptions{Enabled: true,
		WatchInterval: 50 * time.Millisecond, WatchTimeout: 100 * time.Millisecond, WatchFailClosed: 400 * time.Millisecond}})
	ts := httptest.NewTLSServer(e.root(srv))
	defer ts.Close()
	_, lid, secret := e.createLink(guestPolicy(), nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	e.prov.run = trickle(nil)
	start := time.Now()
	g2 := &guest{c: g.c, lid: lid, e: &shareEnv{t: t, ts: ts}}
	_, evs, _ := g2.sse("/conversations/"+cid+"/messages", map[string]any{"content": "x"})
	if k := lastEvent(evs, "error"); k == nil || k["kind"] != KindLinkCheckFailed {
		t.Fatalf("%v", k)
	}
	if took := time.Since(start); took < 400*time.Millisecond || took > 3*time.Second {
		t.Fatalf("fail-closed after %s", took)
	}
}

func TestShareRevocationCancelsFileSaver(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	fetchStarted, fetchCancelled := make(chan struct{}), make(chan struct{})
	e.prov.fetch = func(ctx context.Context, id string) (io.ReadCloser, provider.FileMetadata, error) {
		close(fetchStarted)
		<-ctx.Done()
		close(fetchCancelled)
		return nil, provider.FileMetadata{}, ctx.Err()
	}
	e.prov.run = func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		ch <- provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: 3, InputFinal: true}}
		ch <- provider.Event{Type: provider.EventDelta, Text: "made a file"}
		ch <- provider.Event{Type: provider.EventFile, Index: 1, File: &provider.GeneratedFile{ProviderFile: "file_x", Account: "acct"}}
		ch <- provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: 3, OutputTokens: 2, InputFinal: true, Final: true}}
		ch <- provider.Event{Type: provider.EventDone, StopReason: "end_turn"}
	}
	linkID, lid, secret := e.createLink(guestPolicy(), nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	// Revoke once the stream is finalizing (the saver is fetching the file),
	// not after a fixed delay: on a slow runner the stream may not have
	// reached the file yet, and a revocation before it means no saver at all.
	revokedAt, revokeDone := make(chan time.Time, 1), make(chan struct{})
	go func() {
		defer close(revokeDone)
		select {
		case <-fetchStarted:
		case <-time.After(30 * time.Second):
			close(revokedAt)
			return
		}
		revokedAt <- time.Now()
		e.owner("POST", "/api/share/links/"+linkID+"/revoke", map[string]any{})
	}()
	g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "x"})
	at, ok := <-revokedAt
	if !ok {
		t.Fatal("the file saver never fetched the file")
	}
	select {
	case <-fetchCancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the file saver was not cancelled")
	}
	if took := time.Since(at); took > 5*time.Second {
		t.Fatalf("finalizing took %s after the revocation (FinalizeTimeout 30s)", took)
	}
	<-revokeDone
}

func TestShareDeletingAndExpiry(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	linkID, lid, secret := e.createLink(guestPolicy(), nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	if r := e.owner("DELETE", "/api/share/links/"+linkID, nil); r.code != 202 || !strings.Contains(string(r.body), `"state":"deleting"`) {
		t.Fatalf("delete %d %s", r.code, r.body)
	}
	if r := e.newGuest(lid).exchange(secret); r.code != 403 || r.errCode() != CodeLinkRevoked {
		t.Fatalf("exchange %d %s", r.code, r.body)
	}
	if r := g.do("GET", "/me", nil); r.code != 403 || r.errCode() != CodeLinkRevoked {
		t.Fatalf("me %d %s", r.code, r.body)
	}
	if code, _, raw := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "x"}); code != 403 {
		t.Fatalf("turn %d %s", code, raw)
	}
	if r := e.owner("PATCH", "/api/share/links/"+linkID, map[string]any{"label": "x"}); r.code != 409 || r.errCode() != CodeLinkNotActive {
		t.Fatalf("patch %d %s", r.code, r.body)
	}
	e.srv.purgeShares(context.Background())
	if r := e.owner("GET", "/api/share/links/"+linkID, nil); r.code != 404 {
		t.Fatalf("after purge %d", r.code)
	}
	// An expired link: 410 with the expiry; purge 30 days later.
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	id2, lid2, s2 := e.createLink(guestPolicy(), map[string]any{"expires_at": past})
	r := e.newGuest(lid2).exchange(s2)
	if r.code != 410 || r.errCode() != CodeLinkExpired || !strings.Contains(string(r.body), "expired_at") {
		t.Fatalf("expired %d %s", r.code, r.body)
	}
	if r := e.owner("GET", "/api/share/links?state=expired", nil); !strings.Contains(string(r.body), id2) {
		t.Fatalf("expired filter %s", r.body)
	}
	e.srv.purgeShares(context.Background())
	if r := e.owner("GET", "/api/share/links/"+id2, nil); r.code != 200 {
		t.Fatalf("purged before the retention: %d", r.code)
	}
	if _, err := e.pool.Exec(context.Background(), "UPDATE share_links SET purge_after = now() - interval '1 second' WHERE id = $1", id2); err != nil {
		t.Fatal(err)
	}
	e.srv.purgeShares(context.Background())
	if r := e.owner("GET", "/api/share/links/"+id2, nil); r.code != 404 {
		t.Fatalf("not purged after the retention: %d", r.code)
	}
}

func TestShareStorageQuotaAndRelease(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	fb := &flakyBlob{Store: e.blob}
	e.srv.SetBlob(fb)
	p := guestPolicy()
	img := providertest.LabelPNG("S", 2)
	p.Limits.Link.AttachBytes = int64(len(img)) + 10
	linkID, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	upAs := func(mt string) resp {
		req, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+lid+"/attachments?name=a.png&conversation_id="+cid, bytes.NewReader(img))
		req.Header.Set("Content-Type", mt)
		req.Header.Set("X-AI-Chat-Upload", "1")
		res, err := g.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return resp{res.StatusCode, res.Header, b}
	}
	up := func() resp { return upAs("image/png") }
	detail := func(r resp) map[string]any {
		var body struct {
			Detail map[string]any `json:"detail"`
		}
		_ = json.Unmarshal(r.body, &body)
		return body.Detail
	}
	// The guest path tells the client why a file was refused (detail.reason),
	// like the owner's, and releases the reservation again.
	if r := upAs("image/jpeg"); r.code != 415 || r.errCode() != CodeUnsupportedMediaType || detail(r)["reason"] != ReasonTypeMismatch {
		t.Fatalf("type mismatch %d %s", r.code, r.body)
	}
	if r := up(); r.code != 201 {
		t.Fatalf("upload %d %s", r.code, r.body)
	}
	if r := up(); r.code != 507 || r.errCode() != CodeStorageFull || detail(r)["scope"] != "link" || detail(r)["reason"] != ReasonStorageFull {
		t.Fatalf("over the link quota %d %s", r.code, r.body)
	}
	attach := func() int64 { l, _ := e.store.GetLink(context.Background(), linkID); return l.Counters.AttachBytes }
	if attach() != int64(len(img)) {
		t.Fatalf("counted %d", attach())
	}
	if r := g.do("DELETE", "/conversations/"+cid, nil); r.code != 204 {
		t.Fatalf("delete %d", r.code)
	}
	fb.set(errors.New("s3 down"), false)
	e.srv.deleteBatch(context.Background())
	if attach() != int64(len(img)) {
		t.Fatalf("released although the object was not deleted: %d", attach())
	}
	fb.set(nil, false)
	if _, err := e.pool.Exec(context.Background(), "UPDATE blob_deletions SET not_before = now()"); err != nil {
		t.Fatal(err)
	}
	e.srv.deleteBatch(context.Background())
	if attach() != 0 {
		t.Fatalf("not released after deletion: %d", attach())
	}
	// Guest types: a type the policy does not allow is 415.
	p.Features.AttachmentTypes = []string{share.AttachText}
	_, lid2, s2 := e.createLink(p, nil)
	g2 := e.joined(lid2, s2)
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+lid2+"/attachments?name=a.png", bytes.NewReader(img))
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set("X-AI-Chat-Upload", "1")
	res, _ := g2.c.Do(req)
	res.Body.Close()
	if res.StatusCode != 415 {
		t.Fatalf("type not allowed: %d", res.StatusCode)
	}
}

func TestShareOwnerPriority(t *testing.T) {
	block := make(chan struct{})
	gp := &guestProv{id: "mock", caps: provider.Capabilities{}, run: func(ctx context.Context, req provider.Request, ch chan<- provider.Event) {
		if req.System == "" && len(req.Messages) > 0 && strings.Contains(req.Messages[len(req.Messages)-1].Content, "owner") {
			answer("owner ok", 1, 1)(ctx, req, ch)
			return
		}
		select {
		case ch <- provider.Event{Type: provider.EventDelta, Text: "guest"}:
		case <-ctx.Done():
			return
		}
		select {
		case <-block:
		case <-ctx.Done():
		}
	}}
	e := newShareEnv(t, envConfig{providers: []provider.Provider{gp}, opts: func(o *Options) {
		o.MaxConcurrentStreams = 4
		o.Share.MaxStreams = 2
	}})
	e.prov = gp
	p := guestPolicy()
	p.SystemPrompt = "g"
	_, lid, secret := e.createLink(p, nil)
	var wg sync.WaitGroup
	started := make(chan struct{}, 3)
	codes := make([]int, 3)
	for i := 0; i < 3; i++ {
		g := e.joined(lid, secret)
		cid := g.newConversation()
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, _ := json.Marshal(map[string]any{"content": "guest"})
			req, _ := http.NewRequest("POST", e.ts.URL+"/api/guest/"+lid+"/conversations/"+cid+"/messages", bytes.NewReader(b))
			req.Header.Set("Content-Type", "application/json")
			res, err := g.c.Do(req)
			if err != nil {
				return
			}
			codes[i] = res.StatusCode
			started <- struct{}{}
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
		}()
	}
	for i := 0; i < 3; i++ {
		<-started
	}
	busy := 0
	for _, c := range codes {
		if c == 429 {
			busy++
		}
	}
	if busy != 1 {
		t.Fatalf("guest codes %v: want exactly one 429 beyond SHARE_MAX_CONCURRENT_STREAMS", codes)
	}
	// Two guest streams run; the owner still gets a slot.
	oc := createConvOwner(t, e)
	r := e.owner("POST", "/api/conversations/"+oc+"/messages", map[string]any{"content": "owner turn"})
	if r.code != 200 || !strings.Contains(string(r.body), "owner ok") {
		t.Fatalf("owner turn: %d %s", r.code, r.body)
	}
	close(block)
	wg.Wait()
}

func TestShareGeminiToolsOffForGuests(t *testing.T) {
	gem := &guestProv{id: "google-aistudio", caps: provider.Capabilities{WebSearch: true, CodeExecution: true, Images: true},
		run: answer("gemini", 2, 2)}
	e := newShareEnv(t, envConfig{providers: []provider.Provider{gem}})
	e.prov = gem
	p := share.DefaultPolicy("google-aistudio", "m1")
	p.Features.AttachmentTypes = []string{share.AttachImage, share.AttachText}
	p.Features.CodeExecution = true
	p.Limits.Rate = share.RateLimits{}
	_, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	r := g.do("GET", "/models", nil)
	if strings.Contains(string(r.body), `"web_search":true`) || strings.Contains(string(r.body), `"code_execution":true`) {
		t.Fatalf("gemini tools offered to guests: %s", r.body)
	}
	cid := g.newConversation()
	_, evs, _ := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "x", "settings": map[string]any{"web_search": true, "code_execution": true}})
	e.waitStreams()
	req := gem.last()
	if req.Tools.WebSearch || req.Tools.CodeExecution {
		t.Fatalf("gemini tools declared for a guest: %+v", req.Tools)
	}
	var limited map[string]any
	for _, n := range eventsNamed(evs, "notice") {
		if n["kind"] == NoticeToolsLimited {
			limited = n["detail"].(map[string]any)
		}
	}
	if limited == nil || limited["reason"] != "provider" {
		t.Fatalf("tools_limited notice: %v", evs)
	}
}

func TestShareOwnerLinkManagement(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	linkID, lid, secret := e.createLink(guestPolicy(), nil)
	// O14 rotate: a new share path, the old secret is dead.
	r := e.owner("POST", "/api/share/links/"+linkID+"/rotate", map[string]any{"end_sessions": true})
	var rot struct {
		SharePath string `json:"share_path"`
	}
	r.json(t, &rot)
	_, newSecret, _ := strings.Cut(rot.SharePath, "#")
	if r.code != 200 || newSecret == secret {
		t.Fatalf("rotate %d %s", r.code, r.body)
	}
	if r := e.newGuest(lid).exchange(secret); r.code != 404 {
		t.Fatalf("old secret %d", r.code)
	}
	if r := e.newGuest(lid).exchange(newSecret); r.code != 201 {
		t.Fatalf("new secret %d", r.code)
	}
	// O12 policy change bumps the version; O9 filters and pages.
	p := guestPolicy()
	p.Limits.Link.Turns = 7
	r = e.owner("PATCH", "/api/share/links/"+linkID, map[string]any{"policy": json.RawMessage(p.MustJSON()), "label": "renamed"})
	if r.code != 200 || !strings.Contains(string(r.body), `"policy_version":2`) || !strings.Contains(string(r.body), `"renamed"`) {
		t.Fatalf("patch %d %s", r.code, r.body)
	}
	for i := 0; i < 3; i++ {
		e.createLink(guestPolicy(), nil)
	}
	r = e.owner("GET", "/api/share/links?state=active", nil)
	var list struct {
		Links []map[string]any `json:"links"`
	}
	r.json(t, &list)
	if len(list.Links) != 4 {
		t.Fatalf("list %d", len(list.Links))
	}
	if r := e.owner("GET", "/api/share/links?state=bogus", nil); r.code != 400 {
		t.Fatalf("bad state %d", r.code)
	}
	// O13 revoke; then policy changes are refused.
	if r := e.owner("POST", "/api/share/links/"+linkID+"/revoke", map[string]any{}); r.code != 200 || !strings.Contains(string(r.body), `"state":"revoked"`) {
		t.Fatalf("revoke %d %s", r.code, r.body)
	}
	if r := e.owner("PATCH", "/api/share/links/"+linkID, map[string]any{"policy": json.RawMessage(p.MustJSON())}); r.code != 409 {
		t.Fatalf("policy of a revoked link %d", r.code)
	}
	// O1/O2 kill switch.
	if r := e.owner("PUT", "/api/share/settings", map[string]any{"enabled": false}); r.code != 200 {
		t.Fatalf("settings %d", r.code)
	}
	_, lid3, s3 := e.createLink(guestPolicy(), nil)
	if r := e.newGuest(lid3).exchange(s3); r.code != 403 || r.errCode() != CodeShareDisabled {
		t.Fatalf("exchange with sharing off: %d %s", r.code, r.body)
	}
	e.owner("PUT", "/api/share/settings", map[string]any{"enabled": true})
	// O5, O7, O8 templates.
	r = e.owner("POST", "/api/share/templates", map[string]any{"name": "t1", "policy": json.RawMessage(guestPolicy().MustJSON())})
	var tm struct {
		ID string `json:"id"`
	}
	r.json(t, &tm)
	if r := e.owner("PATCH", "/api/share/templates/"+tm.ID, map[string]any{"description": "d", "default_duration_seconds": nil}); r.code != 200 {
		t.Fatalf("patch template %d %s", r.code, r.body)
	}
	if r := e.owner("GET", "/api/share/templates", nil); !strings.Contains(string(r.body), `"description":"d"`) {
		t.Fatalf("templates %s", r.body)
	}
	if r := e.owner("DELETE", "/api/share/templates/"+tm.ID, nil); r.code != 204 {
		t.Fatalf("delete template %d", r.code)
	}
}

// --- live Anthropic metering (fake upstream) -------------------------------------------

// fakeAnthropicUpstream answers count_tokens with countN and streams the
// scripted frames (one per /v1/messages request); requests are recorded.
type fakeAnthropicUpstream struct {
	countN int
	frames []string // per request: "pause" or "end"
	inPer  int
	outPer int
	mu     sync.Mutex
	bodies []map[string]any
	counts atomic.Int32
}

func (f *fakeAnthropicUpstream) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			f.counts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"input_tokens":%d}`, f.countN)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		i := len(f.bodies) - 1
		f.mu.Unlock()
		kind := "end"
		if i < len(f.frames) {
			kind = f.frames[i]
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(ev, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data)
			w.(http.Flusher).Flush()
		}
		send("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"m%d","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"usage":{"input_tokens":%d,"output_tokens":1}}}`, i, f.inPer))
		send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		send("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"frame %d "}}`, i))
		send("content_block_stop", `{"type":"content_block_stop","index":0}`)
		stop := "end_turn"
		if kind == "pause" {
			stop = "pause_turn"
		}
		send("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":%d,"server_tool_use":{"web_search_requests":1,"web_fetch_requests":0}}}`, stop, f.outPer))
		send("message_stop", `{"type":"message_stop"}`)
	})
}

func anthropicPolicy() share.Policy {
	p := share.DefaultPolicy("anthropic", "claude-haiku-5-5")
	p.Limits.Rate = share.RateLimits{}
	p.Limits.Session = share.SessionLimits{}
	return p
}

func TestShareAnthropicContinuationGateAndBudget(t *testing.T) {
	up := &fakeAnthropicUpstream{countN: 120, frames: []string{"pause", "end"}, inPer: 120, outPer: 1000}
	ts := httptest.NewServer(up.handler(t))
	defer ts.Close()
	zero := 0
	ap := anthropicNew(ts.URL, &zero)
	e := newShareEnv(t, envConfig{providers: []provider.Provider{ap}})
	p := anthropicPolicy()
	p.SystemPrompt = "fixed prompt"
	linkID, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	_, evs, raw := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "search it", "settings": map[string]any{"web_search": true}})
	e.waitStreams()
	if lastEvent(evs, "done") == nil {
		t.Fatalf("no done: %s", raw)
	}
	if up.counts.Load() != 1 {
		t.Fatalf("count_tokens calls %d", up.counts.Load())
	}
	up.mu.Lock()
	bodies := up.bodies
	up.mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("requests %d", len(bodies))
	}
	// The fixed prompt, the reserved output and tool uses, direct calls.
	sys, _ := json.Marshal(bodies[0]["system"])
	if !strings.Contains(string(sys), "fixed prompt") || bodies[0]["max_tokens"].(float64) != 4096 {
		t.Fatalf("first request: system %s max_tokens %v", sys, bodies[0]["max_tokens"])
	}
	tools, _ := json.Marshal(bodies[0]["tools"])
	if !strings.Contains(string(tools), `"max_uses":3`) || !strings.Contains(string(tools), `"allowed_callers":["direct"]`) {
		t.Fatalf("tools %s", tools)
	}
	// The continuation is bounded by the remaining output budget and uses.
	tools2, _ := json.Marshal(bodies[1]["tools"])
	if bodies[1]["max_tokens"].(float64) != 4096-1000 || !strings.Contains(string(tools2), `"max_uses":2`) {
		t.Fatalf("continuation: max_tokens %v tools %s", bodies[1]["max_tokens"], tools2)
	}
	u := e.lastUsage(linkID)
	if !*u.UsageFinal || u.Charged.InputTokens != 240 || u.Charged.OutputTokens != 2000 || u.Charged.WebSearches != 2 {
		t.Fatalf("charged %+v final %v", u.Charged, *u.UsageFinal)
	}
	var cont int
	_ = e.pool.QueryRow(context.Background(), "SELECT continuations FROM share_usage ORDER BY created_at DESC LIMIT 1").Scan(&cont)
	if cont != 1 {
		t.Fatalf("continuations %d", cont)
	}

	// The gate refuses when the link's input does not fit: pause_limit
	// with reason quota, nothing more is sent.
	up2 := &fakeAnthropicUpstream{countN: 2000, frames: []string{"pause", "pause"}, inPer: 2000, outPer: 10}
	ts2 := httptest.NewServer(up2.handler(t))
	defer ts2.Close()
	e2 := newShareEnv(t, envConfig{providers: []provider.Provider{anthropicNew(ts2.URL, &zero)}})
	p2 := anthropicPolicy()
	p2.Limits.Link.InputTokens = 3100
	link2, lid2, s2 := e2.createLink(p2, nil)
	g2 := e2.joined(lid2, s2)
	cid2 := g2.newConversation()
	_, evs, raw = g2.sse("/conversations/"+cid2+"/messages", map[string]any{"content": "search", "settings": map[string]any{"web_search": true}})
	e2.waitStreams()
	var pause map[string]any
	for _, n := range eventsNamed(evs, "notice") {
		if n["kind"] == provider.NoticePauseLimit {
			pause = n["detail"].(map[string]any)
		}
	}
	if pause == nil || pause["reason"] != "quota" {
		t.Fatalf("pause notice %v (%s)", pause, raw)
	}
	if k := lastEvent(evs, "error"); k == nil || k["kind"] != KindPauseLimit {
		t.Fatalf("error %v", k)
	}
	up2.mu.Lock()
	n := len(up2.bodies)
	up2.mu.Unlock()
	if n != 1 {
		t.Fatalf("requests after a refused gate: %d", n)
	}
	u = e2.lastUsage(link2)
	if !*u.UsageFinal || u.Charged.InputTokens != 2000 || u.Charged.WebSearches != 1 {
		t.Fatalf("charged %+v", u.Charged)
	}
}

func TestShareAnthropicMaxContinuations(t *testing.T) {
	up := &fakeAnthropicUpstream{countN: 50, frames: []string{"pause", "pause", "pause"}, inPer: 50, outPer: 5}
	ts := httptest.NewServer(up.handler(t))
	defer ts.Close()
	zero := 0
	e := newShareEnv(t, envConfig{providers: []provider.Provider{anthropicNew(ts.URL, &zero)}})
	p := anthropicPolicy()
	p.Limits.Turn.MaxContinuations = 1
	_, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	_, evs, _ := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "x", "settings": map[string]any{"web_search": true}})
	e.waitStreams()
	up.mu.Lock()
	n := len(up.bodies)
	up.mu.Unlock()
	if n != 2 || lastEvent(evs, "error")["kind"] != KindPauseLimit {
		t.Fatalf("requests %d events %v", n, lastEvent(evs, "error"))
	}
}
