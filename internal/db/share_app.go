package db

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"ai-chat/internal/share"
)

// App sign-in (migration 0011): an app user is a share link with
// app_email. Signing in with that Google account binds the account id
// (app_subject) on first use, finds or creates the link's single guest
// session (the person's conversations) and adds a device credential.

var (
	// ErrAppUserNotFound: no app user for this Google account (unknown
	// email, or the email's link is bound to another account).
	ErrAppUserNotFound = errors.New("no app user for this account")
	// ErrAppOnly: an app user's link is signed in to, not exchanged.
	ErrAppOnly = errors.New("this link is used through the app sign-in")
)

// appForever is an app session's expiry when its link never expires: a
// finite far future (Go's time.Time cannot hold Postgres infinity).
const appForever = "now() + interval '100 years'"

// MaxAppDevices caps the live devices of one app user; signing in on one
// more revokes the least recently seen.
const MaxAppDevices = 10

// AppSignInParams is a verified Google account signing in on a device.
type AppSignInParams struct {
	Subject, Email string
	// Name is the profile name (the session's display name when created).
	Name string
	// DeviceHash is sha256 of the new device secret; DeviceLabel names it
	// for the owner.
	DeviceHash  []byte
	DeviceLabel string
	// DeviceTTL: the device credential lasts this long after its last
	// renewal (never past the session).
	DeviceTTL time.Duration
}

// AppSignInResult is the signed-in person: their link, session and the new
// device.
type AppSignInResult struct {
	Link            LinkForExchange
	Session         GuestSession
	SessionCreated  bool
	DeviceID        string
	DeviceExpiresAt time.Time
}

// GuestDevice is a signed-in app device as the owner sees it.
type GuestDevice struct {
	ID         string
	SessionID  string
	Label      string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
}

const deviceCols = "id::text, session_id::text, label, created_at, last_seen_at, expires_at, revoked_at"

func scanDevice(r pgx.Row) (GuestDevice, error) {
	var d GuestDevice
	err := r.Scan(&d.ID, &d.SessionID, &d.Label, &d.CreatedAt, &d.LastSeenAt, &d.ExpiresAt, &d.RevokedAt)
	return d, err
}

// AppSignIn signs a verified Google account in (one transaction). Lock
// order (design 4): the link's advisory lock, the person's session (L5),
// the link row (L6), then device rows (only ever locked after their
// session).
func (s *Store) AppSignIn(ctx context.Context, p AppSignInParams) (AppSignInResult, error) {
	var out AppSignInResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var linkID string
		err := tx.QueryRow(ctx, `SELECT id::text FROM share_links WHERE app_subject = $1
			UNION ALL
			SELECT id::text FROM share_links WHERE app_email = $2 AND app_subject IS NULL
			LIMIT 1`, p.Subject, p.Email).Scan(&linkID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAppUserNotFound
		}
		if err != nil {
			return err
		}
		if err := lockLinkAdvisory(ctx, tx, linkID); err != nil {
			return err
		}
		// The person's session: the oldest live one; a revoked one blocks
		// the sign-in (the owner ended it) until it is purged.
		sess, sessErr := scanSession(tx.QueryRow(ctx, "SELECT "+sessionCols+` FROM guest_sessions WHERE link_id = $1
			ORDER BY revoked_at IS NOT NULL, created_at LIMIT 1 FOR UPDATE`, linkID))
		if sessErr != nil && !errors.Is(sessErr, pgx.ErrNoRows) {
			return sessErr
		}
		var (
			raw              []byte
			state            string
			expired, enabled bool
			created          int64
			subject, email   *string
		)
		l := &out.Link
		err = tx.QueryRow(ctx, `SELECT id::text, public_id, label, policy, state, expires_at, expires_at IS NOT NULL AND expires_at <= now(),
				sessions_created, app_subject, app_email, (SELECT enabled FROM share_settings WHERE id = 1)
			FROM share_links WHERE id = $1 FOR NO KEY UPDATE`, linkID).
			Scan(&l.ID, &l.PublicID, &l.Label, &raw, &state, &l.ExpiresAt, &expired, &created, &subject, &email, &enabled)
		if err != nil {
			return notFound(err)
		}
		l.App = true
		// Re-checked under the lock (the owner may have changed it).
		switch {
		case subject != nil && *subject != p.Subject:
			return ErrAppUserNotFound
		case subject == nil && (email == nil || *email != p.Email):
			return ErrAppUserNotFound
		case !enabled:
			return ErrShareDisabled
		case state != LinkActive:
			return ErrLinkRevoked
		case expired:
			return &LinkExpiredError{ExpiredAt: *l.ExpiresAt}
		}
		if l.Policy, err = share.ParseStored(raw); err != nil {
			return err
		}
		if subject == nil {
			if _, err := tx.Exec(ctx, "UPDATE share_links SET app_subject = $2, updated_at = now() WHERE id = $1", linkID, p.Subject); err != nil {
				if isUniqueViolation(err, "share_links_app_subject_uq") {
					return ErrConflict
				}
				return err
			}
		}
		if _, err := tx.Exec(ctx, "UPDATE share_links SET last_used_at = now() WHERE id = $1", linkID); err != nil {
			return err
		}

		switch {
		case errors.Is(sessErr, pgx.ErrNoRows):
			if created >= l.Policy.Limits.Link.Sessions {
				return &share.QuotaError{Scope: share.ScopeLink, Metric: share.MetricSessions}
			}
			unused := make([]byte, 32) // the session's own secret is never handed out
			if _, err := rand.Read(unused); err != nil {
				return err
			}
			sess, err = scanSession(tx.QueryRow(ctx, `INSERT INTO guest_sessions (link_id, secret_hash, display_name, expires_at)
				SELECT $1, $2, $3, coalesce(l.expires_at, `+appForever+`) FROM share_links l WHERE l.id = $1
				RETURNING `+sessionCols, linkID, unused, p.Name))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE share_links SET sessions_created = sessions_created + 1 WHERE id = $1", linkID); err != nil {
				return err
			}
			out.SessionCreated = true
		case sess.RevokedAt != nil:
			return ErrSessionRevoked
		default:
			// Lives as long as the link (the owner may have extended it).
			if sess, err = scanSession(tx.QueryRow(ctx, `UPDATE guest_sessions s SET expires_at = coalesce(l.expires_at, `+appForever+`)
				FROM share_links l WHERE s.id = $1 AND l.id = s.link_id RETURNING `+prefixed(sessionCols, "s"), sess.ID)); err != nil {
				return err
			}
		}
		out.Session = sess

		// One device more: the least recently seen beyond the cap are
		// signed out; long-dead device rows are dropped.
		if _, err := tx.Exec(ctx, `DELETE FROM guest_devices WHERE session_id = $1
			AND (revoked_at < now() - interval '30 days' OR expires_at < now() - interval '30 days')`, sess.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE guest_devices SET revoked_at = now() WHERE id IN (
				SELECT id FROM guest_devices WHERE session_id = $1 AND revoked_at IS NULL AND expires_at > now()
				ORDER BY last_seen_at DESC OFFSET $2)`, sess.ID, MaxAppDevices-1); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO guest_devices (session_id, link_id, secret_hash, label, expires_at)
			VALUES ($1, $2, $3, $4, LEAST(now() + make_interval(secs => $5), $6::timestamptz))
			RETURNING id::text, expires_at`, sess.ID, linkID, p.DeviceHash, p.DeviceLabel, p.DeviceTTL.Seconds(), sess.ExpiresAt).
			Scan(&out.DeviceID, &out.DeviceExpiresAt)
		if err != nil {
			return err
		}
		return audit(ctx, tx, "system", "app.sign_in", &linkID, map[string]any{"session_id": sess.ID, "device_id": out.DeviceID,
			"session_created": out.SessionCreated, "first_sign_in": subject == nil})
	})
	return out, err
}

// RenewDevice extends a device credential to ttl from now (never past its
// session) and returns the new expiry.
func (s *Store) RenewDevice(ctx context.Context, deviceID string, ttl time.Duration) (time.Time, error) {
	var exp time.Time
	err := s.pool.QueryRow(ctx, `UPDATE guest_devices d SET expires_at = GREATEST(d.expires_at, LEAST(now() + make_interval(secs => $2), s.expires_at)),
			last_seen_at = now()
		FROM guest_sessions s WHERE d.id = $1 AND s.id = d.session_id AND d.revoked_at IS NULL
		RETURNING d.expires_at`, deviceID, ttl.Seconds()).Scan(&exp)
	return exp, notFound(err)
}

// SignOutDevice revokes the device credential with this secret hash on the
// link (the device signs out). Reports whether one was revoked.
func (s *Store) SignOutDevice(ctx context.Context, publicID string, secretHash []byte) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE guest_devices d SET revoked_at = now()
		FROM share_links l WHERE d.secret_hash = $2 AND l.id = d.link_id AND l.public_id = $1 AND d.revoked_at IS NULL`, publicID, secretHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ListDevices returns the app devices of a link, newest first.
func (s *Store) ListDevices(ctx context.Context, linkID string) ([]GuestDevice, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+deviceCols+" FROM guest_devices WHERE link_id = $1 ORDER BY created_at DESC, id DESC", linkID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (GuestDevice, error) { return scanDevice(r) })
}

// RevokeDevice signs one device of a link out (idempotent).
func (s *Store) RevokeDevice(ctx context.Context, linkID, deviceID, actor string) (GuestDevice, error) {
	var out GuestDevice
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scanDevice(tx.QueryRow(ctx, `UPDATE guest_devices SET revoked_at = coalesce(revoked_at, now())
			WHERE id = $1 AND link_id = $2 RETURNING `+deviceCols, deviceID, linkID))
		if err != nil {
			return notFound(err)
		}
		return audit(ctx, tx, actor, "device.revoke", &linkID, map[string]any{"device_id": deviceID})
	})
	return out, err
}
