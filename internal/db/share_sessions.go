package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"ai-chat/internal/share"
)

// --- guest sessions ---------------------------------------------------------

// GuestSession is a guest session as the owner and the guest see it.
type GuestSession struct {
	ID          string
	LinkID      string
	DisplayName string
	CreatedAt   time.Time
	LastSeenAt  time.Time
	ExpiresAt   time.Time
	RevokedAt   *time.Time
	Counters    share.Counters
}

const sessionCols = "id::text, link_id::text, display_name, created_at, last_seen_at, expires_at, revoked_at, " + counterCols + ", conversations_created"

func scanSession(r pgx.Row) (GuestSession, error) {
	var g GuestSession
	dst := []any{&g.ID, &g.LinkID, &g.DisplayName, &g.CreatedAt, &g.LastSeenAt, &g.ExpiresAt, &g.RevokedAt}
	dst = append(dst, counterDst(&g.Counters)...)
	dst = append(dst, &g.Counters.Conversations)
	err := r.Scan(dst...)
	return g, err
}

// ListSessions returns a link's sessions, newest first.
func (s *Store) ListSessions(ctx context.Context, linkID string) ([]GuestSession, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+sessionCols+" FROM guest_sessions WHERE link_id = $1 ORDER BY created_at DESC, id DESC", linkID)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (GuestSession, error) { return scanSession(r) })
}

// RevokeSession revokes one session of a link (L5 only; idempotent).
func (s *Store) RevokeSession(ctx context.Context, linkID, sessionID, actor string) (GuestSession, error) {
	var out GuestSession
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scanSession(tx.QueryRow(ctx, `UPDATE guest_sessions SET revoked_at = coalesce(revoked_at, now())
			WHERE id = $1 AND link_id = $2 RETURNING `+sessionCols, sessionID, linkID))
		if err != nil {
			return notFound(err)
		}
		return audit(ctx, tx, actor, "session.revoke", &linkID, map[string]any{"session_id": sessionID})
	})
	return out, err
}

// GuestAuth is a verified guest session with its link (design 1.5).
type GuestAuth struct {
	SessionID     string
	LinkID        string
	PublicID      string
	Label         string
	Policy        share.Policy
	PolicyVersion int
	LinkExpiresAt *time.Time
	Session       GuestSession
	// DeviceID / DeviceExpiresAt: the request came with an app device's
	// credential ("" = the session's own cookie).
	DeviceID        string
	DeviceExpiresAt time.Time
}

// AuthenticateGuest checks a guest session cookie in one query: the
// session belongs to the link, is neither revoked nor expired, the link is
// active and not expired, and sharing is enabled. The cookie is the
// session's own secret or an app device's (guest_devices: not revoked, not
// expired). last_seen_at is renewed at most once a minute.
func (s *Store) AuthenticateGuest(ctx context.Context, publicID string, secretHash []byte) (GuestAuth, error) {
	var (
		a                   GuestAuth
		raw                 []byte
		state               string
		enabled, linkExpd   bool
		sessExpd, seenStale bool
		deviceID            *string
		devExpires          *time.Time
		devBad, devStale    *bool
	)
	dst := []any{&a.SessionID, &a.LinkID, &a.PublicID, &a.Label, &raw, &a.PolicyVersion, &state, &a.LinkExpiresAt, &enabled,
		&linkExpd, &sessExpd, &seenStale,
		&a.Session.DisplayName, &a.Session.CreatedAt, &a.Session.LastSeenAt, &a.Session.ExpiresAt, &a.Session.RevokedAt}
	dst = append(dst, counterDst(&a.Session.Counters)...)
	dst = append(dst, &a.Session.Counters.Conversations, &deviceID, &devExpires, &devBad, &devStale)
	// Both lookups use a unique index on secret_hash.
	err := s.pool.QueryRow(ctx, `WITH m AS (
			SELECT id AS sid, NULL::uuid AS did FROM guest_sessions WHERE secret_hash = $2
			UNION ALL
			SELECT session_id, id FROM guest_devices WHERE secret_hash = $2
		)
		SELECT s.id::text, l.id::text, l.public_id, l.label, l.policy, l.policy_version, l.state, l.expires_at,
			(SELECT enabled FROM share_settings WHERE id = 1),
			l.expires_at IS NOT NULL AND l.expires_at <= now(), s.expires_at <= now(), s.last_seen_at < now() - interval '1 minute',
			s.display_name, s.created_at, s.last_seen_at, s.expires_at, s.revoked_at, `+prefixed(counterCols, "s")+`, s.conversations_created,
			d.id::text, d.expires_at, d.revoked_at IS NOT NULL OR d.expires_at <= now(), d.last_seen_at < now() - interval '1 minute'
		FROM m JOIN guest_sessions s ON s.id = m.sid JOIN share_links l ON l.id = s.link_id
		LEFT JOIN guest_devices d ON d.id = m.did
		WHERE l.public_id = $1
		LIMIT 1`, publicID, secretHash).Scan(dst...)
	if errors.Is(err, pgx.ErrNoRows) {
		return GuestAuth{}, ErrGuestSessionRequired
	}
	if err != nil {
		return GuestAuth{}, err
	}
	a.Session.ID, a.Session.LinkID = a.SessionID, a.LinkID
	switch {
	case !enabled:
		return GuestAuth{}, ErrShareDisabled
	case state != LinkActive:
		return GuestAuth{}, ErrLinkRevoked
	case linkExpd:
		return GuestAuth{}, &LinkExpiredError{ExpiredAt: *a.LinkExpiresAt}
	case a.Session.RevokedAt != nil:
		return GuestAuth{}, ErrSessionRevoked
	case sessExpd:
		return GuestAuth{}, ErrGuestSessionRequired
	case deviceID != nil && *devBad:
		// A signed-out, revoked or expired device signs in again.
		return GuestAuth{}, ErrGuestSessionRequired
	}
	if deviceID != nil {
		a.DeviceID, a.DeviceExpiresAt = *deviceID, *devExpires
	}
	if a.Policy, err = share.ParseStored(raw); err != nil {
		return GuestAuth{}, err
	}
	if seenStale {
		// Best effort, one row (L5 alone).
		_, _ = s.pool.Exec(ctx, "UPDATE guest_sessions SET last_seen_at = now() WHERE id = $1 AND last_seen_at < now() - interval '1 minute'", a.SessionID)
	}
	if devStale != nil && *devStale {
		_, _ = s.pool.Exec(ctx, "UPDATE guest_devices SET last_seen_at = now() WHERE id = $1 AND last_seen_at < now() - interval '1 minute'", a.DeviceID)
	}
	return a, nil
}

// LinkForExchange is what a token exchange checks before any session work.
type LinkForExchange struct {
	ID        string
	PublicID  string
	Label     string
	Policy    share.Policy
	ExpiresAt *time.Time
	// App: an app user's link (signed in with Google, not exchanged).
	App bool
}

// VerifyLinkSecret finds a link by public id and checks the secret in
// constant time. An unknown link and a wrong secret are the same
// ErrLinkNotFound; state errors come only after the secret matched.
func (s *Store) VerifyLinkSecret(ctx context.Context, publicID, secret string) (LinkForExchange, error) {
	var (
		l          LinkForExchange
		hash, raw  []byte
		state      string
		enabled    bool
		expired    bool
		dummyHash  = make([]byte, 32)
		foundAtAll = true
	)
	err := s.pool.QueryRow(ctx, `SELECT l.id::text, l.public_id, l.label, l.token_hash, l.policy, l.state, l.expires_at,
			l.expires_at IS NOT NULL AND l.expires_at <= now(), (SELECT enabled FROM share_settings WHERE id = 1), l.app_email IS NOT NULL
		FROM share_links l WHERE l.public_id = $1`, publicID).Scan(&l.ID, &l.PublicID, &l.Label, &hash, &raw, &state, &l.ExpiresAt, &expired, &enabled, &l.App)
	if errors.Is(err, pgx.ErrNoRows) {
		foundAtAll, hash = false, dummyHash
	} else if err != nil {
		return LinkForExchange{}, err
	}
	match := share.HashMatches(secret, hash) // constant time either way
	if !foundAtAll || !match {
		return LinkForExchange{}, ErrLinkNotFound
	}
	switch {
	case !enabled:
		return LinkForExchange{}, ErrShareDisabled
	case state != LinkActive:
		return LinkForExchange{}, ErrLinkRevoked
	case expired:
		return LinkForExchange{}, &LinkExpiredError{ExpiredAt: *l.ExpiresAt}
	}
	if l.Policy, err = share.ParseStored(raw); err != nil {
		return LinkForExchange{}, err
	}
	return l, nil
}

// CreateGuestSession creates a session for an active link within its
// session quota (*share.QuotaError{link, sessions}). Lock order: L6 FOR
// UPDATE, then the new L5 row. The session expires after ttl, or with the
// link if that is sooner.
//
// linkSecret is checked again against the link's current token inside the
// transaction, after the per-link lock that rotation also takes first: an
// exchange that verified a secret just before a rotation either commits
// before it (and the rotation's end_sessions sees the new session) or
// fails here (ErrLinkNotFound).
func (s *Store) CreateGuestSession(ctx context.Context, linkID, linkSecret string, secretHash []byte, displayName string, ttl time.Duration, perHour int) (GuestSession, error) {
	var out GuestSession
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockLinkAdvisory(ctx, tx, linkID); err != nil {
			return err
		}
		var (
			raw       []byte
			state     string
			expired   bool
			expiresAt *time.Time
			created   int64
			token     []byte
		)
		err := tx.QueryRow(ctx, `SELECT policy, state, expires_at IS NOT NULL AND expires_at <= now(), expires_at, sessions_created, token_hash
			FROM share_links WHERE id = $1 FOR NO KEY UPDATE`, linkID).Scan(&raw, &state, &expired, &expiresAt, &created, &token)
		if err != nil {
			return notFound(err)
		}
		if !share.HashMatches(linkSecret, token) {
			return ErrLinkNotFound // rotated meanwhile
		}
		if perHour > 0 {
			var recent int
			var retry int64
			if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(ceil(extract(epoch FROM min(created_at) + interval '1 hour' - now())), 1)::bigint
				FROM guest_sessions WHERE link_id = $1 AND created_at > now() - interval '1 hour'`, linkID).Scan(&recent, &retry); err != nil {
				return err
			}
			if recent >= perHour {
				return &share.RateError{Scope: share.ScopeLink, RetryAfter: int(max(retry, 1))}
			}
		}
		if state != LinkActive {
			return ErrLinkRevoked
		}
		if expired {
			return &LinkExpiredError{ExpiredAt: *expiresAt}
		}
		pol, err := share.ParseStored(raw)
		if err != nil {
			return err
		}
		if created >= pol.Limits.Link.Sessions {
			return &share.QuotaError{Scope: share.ScopeLink, Metric: share.MetricSessions}
		}
		if _, err := tx.Exec(ctx, "UPDATE share_links SET sessions_created = sessions_created + 1, last_used_at = now() WHERE id = $1", linkID); err != nil {
			return err
		}
		out, err = scanSession(tx.QueryRow(ctx, `INSERT INTO guest_sessions (link_id, secret_hash, display_name, expires_at)
			SELECT $1, $2, $3, LEAST(now() + make_interval(secs => $4), coalesce(l.expires_at, 'infinity'::timestamptz))
			FROM share_links l WHERE l.id = $1 RETURNING `+sessionCols, linkID, secretHash, displayName, ttl.Seconds()))
		return err
	})
	return out, err
}

// SetSessionDisplayName updates a session's display name (L5 alone).
func (s *Store) SetSessionDisplayName(ctx context.Context, sessionID, linkID, name string) (GuestSession, error) {
	g, err := scanSession(s.pool.QueryRow(ctx, `UPDATE guest_sessions SET display_name = $3 WHERE id = $1 AND link_id = $2 AND revoked_at IS NULL
		RETURNING `+sessionCols, sessionID, linkID, name))
	return g, notFound(err)
}

// GetGuestSession returns a session of a link.
func (s *Store) GetGuestSession(ctx context.Context, sessionID, linkID string) (GuestSession, error) {
	g, err := scanSession(s.pool.QueryRow(ctx, "SELECT "+sessionCols+" FROM guest_sessions WHERE id = $1 AND link_id = $2", sessionID, linkID))
	return g, notFound(err)
}

// GuestQuota is the guest's quota view (session and link).
func (s *Store) GuestQuota(ctx context.Context, sessionID, linkID string) (share.Quota, error) {
	l, err := s.GetLink(ctx, linkID)
	if err != nil {
		return share.Quota{}, err
	}
	g, err := s.GetGuestSession(ctx, sessionID, linkID)
	if err != nil {
		return share.Quota{}, err
	}
	pol, err := share.ParseStored(l.Policy)
	if err != nil {
		return share.Quota{}, err
	}
	return share.QuotaOf(pol, l.Counters, &g.Counters, l.ExpiresAt), nil
}
