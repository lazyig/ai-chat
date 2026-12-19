//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/googleid"
	"ai-chat/internal/share"
)

// fakeVerifier maps test tokens to accounts; "down" is a key fetch failure.
type fakeVerifier map[string]googleid.Identity

func (f fakeVerifier) Verify(_ context.Context, tok string) (googleid.Identity, error) {
	if id, ok := f[tok]; ok {
		return id, nil
	}
	if tok == "down" {
		return googleid.Identity{}, errors.New("googleid: unable to retrieve cert")
	}
	return googleid.Identity{}, fmt.Errorf("%w: unknown test token", googleid.ErrInvalid)
}

var appAccounts = fakeVerifier{
	"tok-person":     {Subject: "sub-person", Email: "person@example.com", Name: "Person"},
	"tok-renamed":    {Subject: "sub-person", Email: "new-address@example.com", Name: "Person"},
	"tok-impostor":   {Subject: "sub-other", Email: "person@example.com", Name: "Someone else"},
	"tok-stranger":   {Subject: "sub-stranger", Email: "stranger@example.com"},
	"tok-second":     {Subject: "sub-second", Email: "second@example.com"},
	"tok-many-users": {Subject: "sub-many", Email: "many@example.com"},
}

type appSignInBody struct {
	Link struct {
		ID string `json:"id"`
	} `json:"link"`
	Device struct {
		ID        string    `json:"id"`
		ExpiresAt time.Time `json:"expires_at"`
	} `json:"device"`
	Path   string        `json:"path"`
	Cookie appCookieJSON `json:"cookie"`
}

// appSignIn signs in on a fresh device (its own cookie jar); the returned
// guest uses the device cookie the server set.
func (e *shareEnv) appSignIn(token, device string) (resp, *guest, appSignInBody) {
	e.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: e.ts.Client().Transport, Jar: jar}
	r := do(e.t, c, "POST", e.ts.URL+appSessionPath, map[string]any{"id_token": token, "device_name": device}, map[string]string{"X-AI-Chat-Route": "public"})
	var b appSignInBody
	if r.code == 200 {
		r.json(e.t, &b)
	}
	return r, &guest{c: c, lid: b.Link.ID, e: e}, b
}

// createAppUser creates an app user's link through the owner API.
func (e *shareEnv) createAppUser(email string) (id, lid string) {
	e.t.Helper()
	r := e.owner("POST", "/api/share/links", map[string]any{"label": "app user", "policy": json.RawMessage(guestPolicy().MustJSON()), "app_email": email})
	if r.code != 201 {
		e.t.Fatalf("create app user: %d %s", r.code, r.body)
	}
	var out struct {
		Link struct {
			ID       string  `json:"id"`
			PublicID string  `json:"public_id"`
			AppEmail *string `json:"app_email"`
			AppBound bool    `json:"app_bound"`
		} `json:"link"`
		SharePath *string `json:"share_path"`
	}
	r.json(e.t, &out)
	if out.SharePath != nil || out.Link.AppEmail == nil || *out.Link.AppEmail != strings.ToLower(strings.TrimSpace(email)) || out.Link.AppBound {
		e.t.Fatalf("app user link: %s", r.body)
	}
	return out.Link.ID, out.Link.PublicID
}

func TestShareAppSignInOff(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	r, _, _ := e.appSignIn("tok-person", "phone")
	if r.code != 404 || r.errCode() != CodeAppLoginUnavailable {
		t.Fatalf("off: %d %s", r.code, r.body)
	}
	var st map[string]bool
	e.owner("GET", "/api/share/settings", nil).json(t, &st)
	if st["app_login"] {
		t.Fatal("settings say app_login")
	}
}

func TestShareAppSignIn(t *testing.T) {
	e := newShareEnv(t, envConfig{opts: func(o *Options) { o.Share.AppVerifier = appAccounts; o.Share.DeviceTTL = 72 * time.Hour }})
	var st map[string]bool
	e.owner("GET", "/api/share/settings", nil).json(t, &st)
	if !st["app_login"] {
		t.Fatal("settings do not say app_login")
	}
	linkID, lid := e.createAppUser(" Person@Example.com ")
	if r := e.owner("POST", "/api/share/links", map[string]any{"policy": json.RawMessage(guestPolicy().MustJSON()), "app_email": "person@example.com"}); r.code != 409 {
		t.Fatalf("duplicate email: %d %s", r.code, r.body)
	}
	if r := e.owner("POST", "/api/share/links", map[string]any{"policy": json.RawMessage(guestPolicy().MustJSON()), "app_email": "not an email"}); r.code != 400 {
		t.Fatalf("bad email: %d %s", r.code, r.body)
	}

	// Rejected sign-ins.
	for tok, want := range map[string][2]any{
		"forged":       {401, CodeInvalidIDToken},
		"down":         {503, CodeGoogleUnavailable},
		"tok-stranger": {403, CodeAppUserNotFound},
	} {
		if r, _, _ := e.appSignIn(tok, "x"); r.code != want[0] || r.errCode() != want[1] {
			t.Errorf("%s: %d %s", tok, r.code, r.body)
		}
	}

	// Device A signs in: the cookie works for the person's link.
	r, a, ab := e.appSignIn("tok-person", "Pixel 9")
	if r.code != 200 || ab.Link.ID != lid || ab.Path != "/s/"+lid || ab.Cookie.Name != "__Host-aichat_g_"+lid || !share.ValidSecret(ab.Cookie.Value) {
		t.Fatalf("sign in: %d %s", r.code, r.body)
	}
	if d := time.Until(ab.Device.ExpiresAt); d < 71*time.Hour || d > 73*time.Hour || ab.Cookie.MaxAge < 71*3600 {
		t.Fatalf("device expiry %s, cookie max-age %d", d, ab.Cookie.MaxAge)
	}
	if r := a.do("GET", "/me", nil); r.code != 200 {
		t.Fatalf("me: %d %s", r.code, r.body)
	}
	cid := a.newConversation()
	if code, evs, raw := a.sse("/conversations/"+cid+"/messages", map[string]any{"content": "hi"}); code != 200 || lastEvent(evs, "done") == nil {
		t.Fatalf("turn: %d %s", code, raw)
	}
	var lv linkJSON
	e.owner("GET", "/api/share/links/"+linkID, nil).json(t, &lv)
	if !lv.AppBound {
		t.Fatal("not bound after the first sign-in")
	}

	// Device B (a reinstall, a new phone) sees the same conversations.
	_, b, bb := e.appSignIn("tok-person", "new phone")
	var list struct {
		Conversations []struct {
			ID string `json:"id"`
		} `json:"conversations"`
	}
	if r := b.do("GET", "/conversations", nil); r.code != 200 {
		t.Fatalf("list: %d %s", r.code, r.body)
	} else if r.json(t, &list); len(list.Conversations) != 1 || list.Conversations[0].ID != cid {
		t.Fatalf("device B conversations: %s", r.body)
	}

	// Bound to the Google account: a changed email still signs in; another
	// account with the registered email does not.
	if r, _, _ := e.appSignIn("tok-renamed", "x"); r.code != 200 {
		t.Fatalf("renamed: %d %s", r.code, r.body)
	}
	if r, _, _ := e.appSignIn("tok-impostor", "x"); r.code != 403 || r.errCode() != CodeAppUserNotFound {
		t.Fatalf("impostor: %d %s", r.code, r.body)
	}

	// One session for the person, several devices.
	var sess struct {
		Sessions []ownerSessionJSON `json:"sessions"`
	}
	e.owner("GET", "/api/share/links/"+linkID+"/sessions", nil).json(t, &sess)
	if len(sess.Sessions) != 1 || sess.Sessions[0].DisplayName != "Person" || time.Until(sess.Sessions[0].ExpiresAt) < 50*365*24*time.Hour {
		t.Fatalf("sessions: %+v", sess.Sessions)
	}
	var devs struct {
		Devices []ownerDeviceJSON `json:"devices"`
	}
	e.owner("GET", "/api/share/links/"+linkID+"/devices", nil).json(t, &devs)
	if len(devs.Devices) != 3 || devs.Devices[2].Label != "Pixel 9" {
		t.Fatalf("devices: %+v", devs.Devices)
	}

	// The owner signs device A out; B goes on.
	if r := e.owner("POST", "/api/share/links/"+linkID+"/devices/"+ab.Device.ID+"/revoke", nil); r.code != 200 {
		t.Fatalf("revoke device: %d %s", r.code, r.body)
	}
	if r := a.do("GET", "/me", nil); r.code != 401 || r.errCode() != CodeGuestSessionRequired {
		t.Fatalf("revoked device: %d %s", r.code, r.body)
	}
	if r := b.do("GET", "/me", nil); r.code != 200 {
		t.Fatalf("other device: %d %s", r.code, r.body)
	}

	// Renewal: a device credential near its end is extended (and its cookie
	// re-sent) on use.
	if _, err := e.pool.Exec(context.Background(), "UPDATE guest_devices SET expires_at = now() + interval '1 hour' WHERE id = $1", bb.Device.ID); err != nil {
		t.Fatal(err)
	}
	r = b.do("GET", "/me", nil)
	if r.code != 200 || !strings.Contains(r.hdr.Get("Set-Cookie"), "__Host-aichat_g_"+lid+"=") {
		t.Fatalf("renewal: %d %v", r.code, r.hdr.Values("Set-Cookie"))
	}
	var exp time.Time
	if err := e.pool.QueryRow(context.Background(), "SELECT expires_at FROM guest_devices WHERE id = $1", bb.Device.ID).Scan(&exp); err != nil || time.Until(exp) < 71*time.Hour {
		t.Fatalf("renewed expiry %s %v", exp, err)
	}

	// Signing out revokes the device credential itself (a copied cookie is
	// dead too).
	if r := b.do("DELETE", "/session", nil); r.code != 204 {
		t.Fatalf("sign out: %d", r.code)
	}
	copied := e.newGuest(lid)
	copied.c.Jar.SetCookies(mustURL(t, e.ts.URL), []*http.Cookie{{Name: bb.Cookie.Name, Value: bb.Cookie.Value, Path: "/"}})
	if r := copied.do("GET", "/me", nil); r.code != 401 {
		t.Fatalf("signed-out cookie: %d %s", r.code, r.body)
	}

	// The owner ends the person's session: no sign-in until it is gone.
	if r := e.owner("POST", "/api/share/links/"+linkID+"/sessions/"+sess.Sessions[0].ID+"/revoke", nil); r.code != 200 {
		t.Fatalf("revoke session: %d %s", r.code, r.body)
	}
	if r, _, _ := e.appSignIn("tok-person", "x"); r.code != 403 || r.errCode() != CodeSessionRevoked {
		t.Fatalf("after session revoke: %d %s", r.code, r.body)
	}
	if r := e.owner("POST", "/api/share/links/"+linkID+"/revoke", nil); r.code != 200 {
		t.Fatalf("revoke link: %d", r.code)
	}
	if r, _, _ := e.appSignIn("tok-person", "x"); r.code != 403 || r.errCode() != CodeLinkRevoked {
		t.Fatalf("after link revoke: %d %s", r.code, r.body)
	}
}

// An app user's link cannot be exchanged with its secret (that would start
// another session); a share link's guests and an app user never see each
// other's data.
func TestShareAppLinkIsolation(t *testing.T) {
	e := newShareEnv(t, envConfig{opts: func(o *Options) { o.Share.AppVerifier = appAccounts }})
	secret := share.NewSecret()
	email := "second@example.com"
	l, err := e.store.CreateLink(context.Background(), db.NewLink{PublicID: share.NewLID(), TokenHash: share.Hash(secret), Label: "x",
		Policy: guestPolicy().MustJSON(), AppEmail: &email}, time.Hour, "test")
	if err != nil {
		t.Fatal(err)
	}
	if r := e.newGuest(l.PublicID).exchange(secret); r.code != 403 || r.errCode() != CodeAppOnly {
		t.Fatalf("exchange of an app link: %d %s", r.code, r.body)
	}

	_, plainLID, plainSecret := e.createLink(guestPolicy(), nil)
	g := e.joined(plainLID, plainSecret)
	gc := g.newConversation()
	_, app, _ := e.appSignIn("tok-second", "phone")
	ac := app.newConversation()
	if r := app.do("GET", "/conversations/"+gc, nil); r.code != 404 {
		t.Fatalf("app user reads a guest's conversation: %d", r.code)
	}
	if r := g.do("GET", "/conversations/"+ac, nil); r.code != 404 {
		t.Fatalf("guest reads the app user's conversation: %d", r.code)
	}
	// The device cookie is the app link's only: on another link it is no
	// cookie at all.
	other := &guest{c: app.c, lid: plainLID, e: e}
	if r := other.do("GET", "/me", nil); r.code != 401 {
		t.Fatalf("device cookie on another link: %d", r.code)
	}
}

func TestShareAppDeviceCap(t *testing.T) {
	e := newShareEnv(t, envConfig{opts: func(o *Options) { o.Share.AppVerifier = appAccounts }})
	linkID, _ := e.createAppUser("many@example.com")
	var first *guest
	for i := range db.MaxAppDevices + 2 {
		r, g, _ := e.appSignIn("tok-many-users", fmt.Sprintf("device %d", i))
		if r.code != 200 {
			t.Fatalf("sign in %d: %d %s", i, r.code, r.body)
		}
		if i == 0 {
			first = g
			// Seen long ago: the first to go.
			if _, err := e.pool.Exec(context.Background(), "UPDATE guest_devices SET last_seen_at = now() - interval '1 day' WHERE link_id = $1", linkID); err != nil {
				t.Fatal(err)
			}
		}
	}
	var live int
	if err := e.pool.QueryRow(context.Background(), "SELECT count(*) FROM guest_devices WHERE link_id = $1 AND revoked_at IS NULL", linkID).Scan(&live); err != nil || live != db.MaxAppDevices {
		t.Fatalf("live devices = %d %v", live, err)
	}
	if r := first.do("GET", "/me", nil); r.code != 401 {
		t.Fatalf("oldest device still signed in: %d", r.code)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
