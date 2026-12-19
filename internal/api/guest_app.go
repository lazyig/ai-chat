package api

// App sign-in (README "앱 로그인"): the Android app signs the person in with
// their Google account (Credential Manager) and gets a device credential
// for their own link's guest session. Public chain, like the rest of the
// guest API (this file must not import ai-chat/internal/auth).

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/googleid"
	"ai-chat/internal/share"
)

// AppVerifier verifies the Google ID token of an app sign-in
// (*googleid.Verifier). nil: the app sign-in is off.
type AppVerifier interface {
	Verify(ctx context.Context, token string) (googleid.Identity, error)
}

// App sign-in error codes.
const (
	CodeAppLoginUnavailable = "app_login_unavailable"
	CodeInvalidIDToken      = "invalid_id_token"
	CodeAppUserNotFound     = "app_user_not_found"
	CodeGoogleUnavailable   = "google_unavailable"
	CodeAppOnly             = "app_only"
)

// appSessionPath is the sign-in endpoint. "app" is never a link id (those
// are 12 base32 characters), so it lives under the guest API's prefix and
// gateway rule.
const appSessionPath = "/api/guest/app/session"

// appSignInBodyMax bounds the sign-in body (an ID token is about 1-2 KiB).
const appSignInBodyMax = 16 << 10

type appSessionRequest struct {
	IDToken    string `json:"id_token"`
	DeviceName string `json:"device_name"`
}

type appCookieJSON struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	MaxAge int    `json:"max_age"`
}

// handleAppSession (A1) signs a Google account in on a device. The answer
// carries the device credential twice: as the guest cookie (Set-Cookie) and
// in the body, for an app that hands it to its WebView's cookie store; it
// is never stored server-side (only its hash). The app then opens path.
func (s *Server) handleAppSession(w http.ResponseWriter, r *http.Request) {
	v := s.opts.Share.AppVerifier
	if v == nil {
		writeError(w, http.StatusNotFound, CodeAppLoginUnavailable, "앱 로그인을 사용할 수 없습니다")
		return
	}
	ip := ipKey(r, s.opts.Share.TrustedProxies)
	if ok, retry := s.limits.exchanges.allow(limitKey(r, s.opts.Share.TrustedProxies, s.opts.Share.IPv6PrefixBits)); !ok {
		slog.WarnContext(r.Context(), "app sign-in rate limited", "client_ip", ip)
		rateLimited(w, "ip", retry)
		return
	}
	var in appSessionRequest
	r.Body = http.MaxBytesReader(w, r.Body, appSignInBodyMax)
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	id, err := v.Verify(r.Context(), in.IDToken)
	if err != nil {
		if errors.Is(err, googleid.ErrInvalid) {
			slog.InfoContext(r.Context(), "app sign-in: invalid ID token", "client_ip", ip, "err", err)
			writeError(w, http.StatusUnauthorized, CodeInvalidIDToken, "Google 로그인을 확인하지 못했습니다. 다시 로그인해 주세요")
			return
		}
		slog.WarnContext(r.Context(), "app sign-in: cannot verify ID tokens", "err", err)
		writeError(w, http.StatusServiceUnavailable, CodeGoogleUnavailable, "로그인을 확인할 수 없습니다. 잠시 후 다시 시도해 주세요")
		return
	}
	label, _ := cleanDisplayName(in.DeviceName)
	name, _ := cleanDisplayName(id.Name)
	secret := share.NewSecret()
	res, err := s.store.AppSignIn(r.Context(), db.AppSignInParams{Subject: id.Subject, Email: id.Email, Name: name,
		DeviceHash: share.Hash(secret), DeviceLabel: label, DeviceTTL: s.opts.Share.DeviceTTL})
	if err != nil {
		switch {
		case errors.Is(err, db.ErrAppUserNotFound):
			slog.InfoContext(r.Context(), "app sign-in: unknown account", "client_ip", ip)
			writeError(w, http.StatusForbidden, CodeAppUserNotFound, "등록되지 않은 계정입니다. 관리자에게 등록을 요청해 주세요")
		case errors.Is(err, db.ErrConflict):
			writeError(w, http.StatusConflict, CodeConflict, "이 계정은 다른 사용자에 연결되어 있습니다")
		case !shareError(w, err, http.StatusForbidden):
			storeError(w, r, err)
		}
		return
	}
	lid := res.Link.PublicID
	maxAge := time.Until(res.DeviceExpiresAt)
	s.setGuestCookie(w, r, lid, secret, maxAge)
	name, _ = s.guestCookieName(r, lid)
	slog.InfoContext(r.Context(), "app sign-in", "link", res.Link.ID, "session", res.Session.ID, "device", res.DeviceID,
		"session_created", res.SessionCreated, "client_ip", ip)
	writeJSON(w, http.StatusOK, map[string]any{
		"link":    guestLinkView(lid, res.Link.Label, res.Link.Policy, res.Link.ExpiresAt),
		"session": guestSessionView(res.Session),
		"device":  map[string]any{"id": res.DeviceID, "expires_at": res.DeviceExpiresAt.UTC()},
		"path":    "/s/" + lid,
		"cookie":  appCookieJSON{Name: name, Value: secret, MaxAge: max(1, int(maxAge/time.Second))},
	})
}

// deviceRenewMargin: a device credential is renewed (and its cookie
// re-sent) once less than its TTL minus this margin is left, so at most
// about once a day per device.
const deviceRenewMargin = 24 * time.Hour

// renewDevice extends an app device's credential that is due and re-sends
// its cookie with the new lifetime (best effort: it stays valid until its
// current expiry either way).
func (s *Server) renewDevice(w http.ResponseWriter, r *http.Request, a db.GuestAuth, secret string) {
	ttl := s.opts.Share.DeviceTTL
	if a.DeviceID == "" || time.Until(a.DeviceExpiresAt) > ttl-deviceRenewMargin {
		return
	}
	exp, err := s.store.RenewDevice(r.Context(), a.DeviceID, ttl)
	if err != nil {
		slog.WarnContext(r.Context(), "renew app device", "device", a.DeviceID, "err", err)
		return
	}
	s.setGuestCookie(w, r, a.PublicID, secret, time.Until(exp))
}
