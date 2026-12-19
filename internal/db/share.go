package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"ai-chat/internal/share"
)

// Share links (docs/share-links-design.md 5, 6). Lock order (design 4):
// L1 storage advisory -> L2 conversations -> L3 messages -> L4 attachments
// -> L4b blob_deletions -> L5 guest_sessions -> L6 share_links -> L7
// share_usage -> L8a share_storage_usage -> L8b storage_usage; within a
// level by id. share_settings is read without a lock.
//
// Session and link rows (L5, L6) are locked FOR NO KEY UPDATE, never FOR
// UPDATE (except to delete them): foreign key checks take FOR KEY SHARE on
// them (a conversation or attachment row referencing its session; a turn
// that updates its conversation twice re-runs that check), and upgrading a
// KEY SHARE to FOR UPDATE in two transactions deadlocks. NO KEY UPDATE
// still excludes every other counter update.

// Link states.
const (
	LinkActive   = "active"
	LinkRevoked  = "revoked"
	LinkDeleting = "deleting"
	// LinkExpired is derived (active and past expires_at), never stored.
	LinkExpired = "expired"
)

var (
	// ErrLinkNotFound: no such link, or the secret does not match (the
	// same answer for both).
	ErrLinkNotFound = errors.New("link not found")
	// ErrLinkRevoked: the link is revoked or being deleted.
	ErrLinkRevoked = errors.New("this link was revoked")
	// ErrShareDisabled: the kill switch (share_settings.enabled) is off.
	ErrShareDisabled = errors.New("sharing is disabled")
	// ErrSessionRevoked: the owner revoked the guest session.
	ErrSessionRevoked = errors.New("this guest session was ended by the owner")
	// ErrGuestSessionRequired: no valid guest session (missing, unknown,
	// expired, another link's).
	ErrGuestSessionRequired = errors.New("open the link you received again")
	// ErrLinkNotActive: the owner change needs an active link.
	ErrLinkNotActive = errors.New("the link is not active")
	// ErrConflict: a unique name is taken.
	ErrConflict = errors.New("the name is already used")
	// ErrNotReserved: the ledger row is no longer reserved (settled).
	ErrNotReserved = errors.New("the reservation is already settled")
)

// LinkExpiredError: the link expired at ExpiredAt (410 link_expired).
type LinkExpiredError struct{ ExpiredAt time.Time }

func (e *LinkExpiredError) Error() string { return "this link expired" }

// --- settings ---------------------------------------------------------------

// ShareEnabled reads the kill switch.
func (s *Store) ShareEnabled(ctx context.Context) (bool, error) {
	var on bool
	err := s.pool.QueryRow(ctx, "SELECT enabled FROM share_settings WHERE id = 1").Scan(&on)
	return on, err
}

// SetShareEnabled sets the kill switch (only the settings row is updated)
// and audits it.
func (s *Store) SetShareEnabled(ctx context.Context, on bool, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE share_settings SET enabled = $1, updated_at = now() WHERE id = 1", on); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "settings.update", nil, map[string]any{"enabled": on})
	})
}

// CreditWeights is the stored credit weight table (design 2.6).
type CreditWeights struct {
	Table WeightTable
	// Version counts the changes (0 = never changed: the built-in seed).
	Version int
	// IsDefault: no table is saved; the built-in seed applies (and follows
	// it when a release changes it).
	IsDefault bool
	UpdatedAt time.Time
}

// WeightTable is share.WeightTable (re-exported for the API).
type WeightTable = share.WeightTable

// GetCreditWeights reads the weight table (no lock).
func (s *Store) GetCreditWeights(ctx context.Context) (CreditWeights, error) {
	return readCreditWeights(ctx, s.pool)
}

func readCreditWeights(ctx context.Context, q querier) (CreditWeights, error) {
	var (
		w   CreditWeights
		raw []byte
	)
	if err := q.QueryRow(ctx, "SELECT credit_weights, credit_weights_version, updated_at FROM share_settings WHERE id = 1").Scan(&raw, &w.Version, &w.UpdatedAt); err != nil {
		return w, err
	}
	w.IsDefault = raw == nil
	t, err := share.ParseStoredWeights(raw)
	w.Table = t
	return w, err
}

// SetCreditWeights saves a normalized table (nil = back to the built-in
// seed), bumps the version and audits it. Only the settings row is updated;
// running turns keep the weights of their reservation.
func (s *Store) SetCreditWeights(ctx context.Context, t *WeightTable, actor string) (CreditWeights, error) {
	var out CreditWeights
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var arg any
		if t != nil {
			arg = string(t.MustJSON())
		}
		if _, err := tx.Exec(ctx, `UPDATE share_settings SET credit_weights = $1::jsonb, credit_weights_version = credit_weights_version + 1,
			updated_at = now() WHERE id = 1`, arg); err != nil {
			return err
		}
		var err error
		if out, err = readCreditWeights(ctx, tx); err != nil {
			return err
		}
		action := "credit_weights.update"
		if t == nil {
			action = "credit_weights.reset"
		}
		return audit(ctx, tx, actor, action, nil, map[string]any{"version": out.Version, "entries": len(out.Table.Models)})
	})
	return out, err
}

// --- audit ------------------------------------------------------------------

// AuditEvent is a row of share_audit.
type AuditEvent struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Actor  string          `json:"actor"`
	Action string          `json:"action"`
	LinkID *string         `json:"link_id"`
	Detail json.RawMessage `json:"detail"`
}

// audit records an owner or system action. detail must never contain
// secrets, hashes or IP addresses.
func audit(ctx context.Context, q querier, actor, action string, linkID *string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, "INSERT INTO share_audit (actor, action, link_id, detail) VALUES ($1, $2, $3, $4)", actor, action, linkID, string(b))
	return err
}

// ListAudit returns audit events, newest first (linkID "" = all), after the
// cursor id (0 = from the newest).
func (s *Store) ListAudit(ctx context.Context, linkID string, before int64, limit int) ([]AuditEvent, error) {
	sql := "SELECT id, at, actor, action, link_id::text, detail FROM share_audit WHERE true"
	args := []any{limit}
	if linkID != "" {
		args = append(args, linkID)
		sql += fmt.Sprintf(" AND link_id = $%d", len(args))
	}
	if before > 0 {
		args = append(args, before)
		sql += fmt.Sprintf(" AND id < $%d", len(args))
	}
	rows, err := s.pool.Query(ctx, sql+" ORDER BY id DESC LIMIT $1", args...)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditEvent, error) {
		var e AuditEvent
		err := r.Scan(&e.ID, &e.At, &e.Actor, &e.Action, &e.LinkID, &e.Detail)
		return e, err
	})
}

// --- templates --------------------------------------------------------------

// Template is a row of share_policies.
type Template struct {
	ID                     string          `json:"id"`
	Name                   string          `json:"name"`
	Description            string          `json:"description"`
	Policy                 json.RawMessage `json:"policy"`
	DefaultDurationSeconds *int64          `json:"default_duration_seconds"`
	CreatedAt              time.Time       `json:"created_at"`
	UpdatedAt              time.Time       `json:"updated_at"`
}

const templateCols = "id::text, name, description, policy, default_duration_seconds, created_at, updated_at"

func scanTemplate(r pgx.Row) (Template, error) {
	var t Template
	err := r.Scan(&t.ID, &t.Name, &t.Description, &t.Policy, &t.DefaultDurationSeconds, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func uniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isUniqueViolation reports a unique violation of the named constraint
// (or index).
func isUniqueViolation(err error, name string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == name
}

// ListTemplates returns the templates by name.
func (s *Store) ListTemplates(ctx context.Context) ([]Template, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+templateCols+" FROM share_policies ORDER BY name, id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Template, error) { return scanTemplate(r) })
}

// GetTemplate returns one template.
func (s *Store) GetTemplate(ctx context.Context, id string) (Template, error) {
	t, err := scanTemplate(s.pool.QueryRow(ctx, "SELECT "+templateCols+" FROM share_policies WHERE id = $1", id))
	return t, notFound(err)
}

// CreateTemplate inserts a template (ErrConflict for a taken name).
func (s *Store) CreateTemplate(ctx context.Context, t Template, actor string) (Template, error) {
	var out Template
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scanTemplate(tx.QueryRow(ctx, `INSERT INTO share_policies (name, description, policy, default_duration_seconds)
			VALUES ($1, $2, $3, $4) RETURNING `+templateCols, t.Name, t.Description, string(t.Policy), t.DefaultDurationSeconds))
		if err != nil {
			return err
		}
		return audit(ctx, tx, actor, "template.create", nil, map[string]any{"template_id": out.ID, "name": out.Name})
	})
	if uniqueViolation(err) {
		return Template{}, ErrConflict
	}
	return out, err
}

// TemplatePatch holds the optional fields of UpdateTemplate.
type TemplatePatch struct {
	Name        *string
	Description *string
	Policy      json.RawMessage
	// Duration: SetDuration applies it (nil = no default duration).
	Duration    *int64
	SetDuration bool
}

// UpdateTemplate applies p (links made from it are not changed).
func (s *Store) UpdateTemplate(ctx context.Context, id string, p TemplatePatch, actor string) (Template, error) {
	var out Template
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scanTemplate(tx.QueryRow(ctx, `UPDATE share_policies SET
			name = COALESCE($2, name), description = COALESCE($3, description), policy = COALESCE($4::jsonb, policy),
			default_duration_seconds = CASE WHEN $5 THEN $6 ELSE default_duration_seconds END, updated_at = now()
			WHERE id = $1 RETURNING `+templateCols, id, p.Name, p.Description, jsonArg(p.Policy), p.SetDuration, p.Duration))
		if err != nil {
			return notFound(err)
		}
		return audit(ctx, tx, actor, "template.update", nil, map[string]any{"template_id": out.ID, "name": out.Name})
	})
	if uniqueViolation(err) {
		return Template{}, ErrConflict
	}
	return out, err
}

// DeleteTemplate removes a template (links keep their snapshot; their
// template_id becomes NULL).
func (s *Store) DeleteTemplate(ctx context.Context, id string, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var name string
		if err := tx.QueryRow(ctx, "DELETE FROM share_policies WHERE id = $1 RETURNING name", id).Scan(&name); err != nil {
			return notFound(err)
		}
		return audit(ctx, tx, actor, "template.delete", nil, map[string]any{"template_id": id, "name": name})
	})
}

// --- links ------------------------------------------------------------------

// Link is a row of share_links (no token hash).
type Link struct {
	ID            string
	PublicID      string
	Label, Note   string
	TemplateID    *string
	Policy        json.RawMessage
	PolicyVersion int
	State         string // stored state (active, revoked, deleting)
	ExpiresAt     *time.Time
	RevokedAt     *time.Time
	DeletingAt    *time.Time
	PurgeAfter    *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
	LastUsedAt    *time.Time
	Counters      share.Counters
	// AppEmail: the link is an app user (the person signing in with this
	// Google account email; nil = an ordinary link). AppBound: the account
	// signed in once and its Google id is bound.
	AppEmail *string
	AppBound bool
}

// DisplayState is the API state: expired is derived from expires_at.
func (l Link) DisplayState(now time.Time) string {
	if l.State == LinkActive && l.ExpiresAt != nil && !l.ExpiresAt.After(now) {
		return LinkExpired
	}
	return l.State
}

const counterCols = "turns_used, turns_reserved, in_used, in_reserved, out_used, out_reserved, searches_used, searches_reserved, fetches_used, fetches_reserved, code_used, code_reserved, credits_used, credits_reserved"

const linkCols = "id::text, public_id, label, note, template_id::text, policy, policy_version, state, expires_at, revoked_at, deleting_at, purge_after, created_at, updated_at, last_used_at, " +
	counterCols + ", sessions_created, attach_bytes, app_email, app_subject IS NOT NULL"

func counterDst(c *share.Counters) []any {
	return []any{&c.TurnsUsed, &c.TurnsReserved, &c.InUsed, &c.InReserved, &c.OutUsed, &c.OutReserved,
		&c.SearchesUsed, &c.SearchesReserved, &c.FetchesUsed, &c.FetchesReserved, &c.CodeUsed, &c.CodeReserved, &c.CreditsUsed, &c.CreditsReserved}
}

func scanLink(r pgx.Row) (Link, error) {
	var l Link
	dst := []any{&l.ID, &l.PublicID, &l.Label, &l.Note, &l.TemplateID, &l.Policy, &l.PolicyVersion, &l.State, &l.ExpiresAt, &l.RevokedAt,
		&l.DeletingAt, &l.PurgeAfter, &l.CreatedAt, &l.UpdatedAt, &l.LastUsedAt}
	dst = append(dst, counterDst(&l.Counters)...)
	dst = append(dst, &l.Counters.Sessions, &l.Counters.AttachBytes, &l.AppEmail, &l.AppBound)
	err := r.Scan(dst...)
	return l, err
}

// NewLink is a link to create.
type NewLink struct {
	PublicID   string
	TokenHash  []byte
	Label      string
	Note       string
	TemplateID *string
	Policy     json.RawMessage // normalized
	ExpiresAt  *time.Time
	// AppEmail makes it an app user's link (lower-case; unique: ErrConflict).
	AppEmail *string
}

// CreateLink inserts a link; purge_after follows expires_at (design 6.2).
func (s *Store) CreateLink(ctx context.Context, n NewLink, retention time.Duration, actor string) (Link, error) {
	var out Link
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scanLink(tx.QueryRow(ctx, `INSERT INTO share_links (public_id, token_hash, label, note, template_id, policy, expires_at, purge_after, app_email)
			VALUES ($1, $2, $3, $4, (SELECT id FROM share_policies WHERE id = $5::uuid), $6, $7,
			        CASE WHEN $7::timestamptz IS NULL THEN NULL ELSE $7::timestamptz + make_interval(secs => $8) END, $9)
			RETURNING `+linkCols, n.PublicID, n.TokenHash, n.Label, n.Note, n.TemplateID, string(n.Policy), n.ExpiresAt, retention.Seconds(), n.AppEmail))
		if err != nil {
			if isUniqueViolation(err, "share_links_app_email_uq") {
				return ErrConflict
			}
			return err
		}
		return audit(ctx, tx, actor, "link.create", &out.ID, map[string]any{"public_id": out.PublicID, "label": out.Label,
			"template_id": n.TemplateID, "expires_at": n.ExpiresAt, "app": n.AppEmail != nil})
	})
	return out, err
}

// GetLink returns one link by id.
func (s *Store) GetLink(ctx context.Context, id string) (Link, error) {
	l, err := scanLink(s.pool.QueryRow(ctx, "SELECT "+linkCols+" FROM share_links WHERE id = $1", id))
	return l, notFound(err)
}

// LinkCursor is a position in the link list (created_at DESC, id DESC).
type LinkCursor struct {
	CreatedAt time.Time
	ID        string
}

// ListLinks returns links newest first, filtered by display state ("" or
// "all" = every state).
func (s *Store) ListLinks(ctx context.Context, state string, limit int, after *LinkCursor) ([]Link, error) {
	cond := "true"
	switch state {
	case LinkActive:
		cond = "state = 'active' AND (expires_at IS NULL OR expires_at > now())"
	case LinkExpired:
		cond = "state = 'active' AND expires_at IS NOT NULL AND expires_at <= now()"
	case LinkRevoked:
		cond = "state = 'revoked'"
	case LinkDeleting:
		cond = "state = 'deleting'"
	}
	args := []any{limit}
	if after != nil {
		cond += " AND (created_at, id) < ($2, $3)"
		args = append(args, after.CreatedAt, after.ID)
	}
	rows, err := s.pool.Query(ctx, "SELECT "+linkCols+" FROM share_links WHERE "+cond+" ORDER BY created_at DESC, id DESC LIMIT $1", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Link, error) { return scanLink(r) })
}

// LinkPatch holds the optional fields of UpdateLink. Policy and expiry
// changes need an active link (ErrLinkNotActive).
type LinkPatch struct {
	Label     *string
	Note      *string
	Policy    json.RawMessage // normalized; bumps policy_version
	ExpiresAt *time.Time
	SetExpiry bool // apply ExpiresAt (nil = never expires)
}

// UpdateLink applies p under the link row lock (L6 only); a deleting link
// refuses every change. purge_after is recomputed with expires_at.
func (s *Store) UpdateLink(ctx context.Context, id string, p LinkPatch, retention time.Duration, actor string) (Link, error) {
	var out Link
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := scanLink(tx.QueryRow(ctx, "SELECT "+linkCols+" FROM share_links WHERE id = $1 FOR NO KEY UPDATE", id))
		if err != nil {
			return notFound(err)
		}
		if cur.State == LinkDeleting || ((p.Policy != nil || p.SetExpiry) && cur.State != LinkActive) {
			return ErrLinkNotActive
		}
		out, err = scanLink(tx.QueryRow(ctx, `UPDATE share_links SET
			label = COALESCE($2, label), note = COALESCE($3, note),
			policy = COALESCE($4::jsonb, policy), policy_version = policy_version + CASE WHEN $4::jsonb IS NULL THEN 0 ELSE 1 END,
			expires_at = CASE WHEN $5 THEN $6 ELSE expires_at END,
			purge_after = CASE WHEN $5 THEN (CASE WHEN $6::timestamptz IS NULL THEN NULL ELSE $6::timestamptz + make_interval(secs => $7) END) ELSE purge_after END,
			updated_at = now()
			WHERE id = $1 RETURNING `+linkCols, id, p.Label, p.Note, jsonArg(p.Policy), p.SetExpiry, p.ExpiresAt, retention.Seconds()))
		if err != nil {
			return err
		}
		detail := map[string]any{}
		if p.Label != nil {
			detail["label"] = *p.Label
		}
		if p.Note != nil {
			detail["note_changed"] = true
		}
		if p.Policy != nil {
			detail["policy_version"] = out.PolicyVersion
		}
		if p.SetExpiry {
			detail["expires_at"] = p.ExpiresAt
		}
		return audit(ctx, tx, actor, "link.update", &out.ID, detail)
	})
	return out, err
}

// RevokeLink revokes an active link (idempotent for a revoked one;
// ErrLinkNotActive while deleting). purge_after = now + retention.
func (s *Store) RevokeLink(ctx context.Context, id string, retention time.Duration, actor string) (Link, error) {
	var out Link
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := scanLink(tx.QueryRow(ctx, "SELECT "+linkCols+" FROM share_links WHERE id = $1 FOR NO KEY UPDATE", id))
		if err != nil {
			return notFound(err)
		}
		switch cur.State {
		case LinkDeleting:
			return ErrLinkNotActive
		case LinkRevoked:
			out = cur
			return nil
		}
		out, err = scanLink(tx.QueryRow(ctx, `UPDATE share_links SET state = 'revoked', revoked_at = now(),
			purge_after = now() + make_interval(secs => $2), updated_at = now() WHERE id = $1 RETURNING `+linkCols, id, retention.Seconds()))
		if err != nil {
			return err
		}
		return audit(ctx, tx, actor, "link.revoke", &out.ID, nil)
	})
	return out, err
}

// RotateLink replaces the token hash of an active link; with endSessions
// every session of the link is revoked too. Lock order: L5 (the sessions,
// id order) -> L6.
func (s *Store) RotateLink(ctx context.Context, id string, tokenHash []byte, endSessions bool, actor string) (Link, error) {
	var out Link
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The per-link lock first (see CreateGuestSession): no exchange of
		// the old secret can insert a session past the scan below.
		if err := lockLinkAdvisory(ctx, tx, id); err != nil {
			return err
		}
		ended := int64(0)
		if endSessions {
			tag, err := tx.Exec(ctx, `WITH s AS (SELECT id FROM guest_sessions WHERE link_id = $1 AND revoked_at IS NULL ORDER BY id FOR NO KEY UPDATE)
				UPDATE guest_sessions g SET revoked_at = now() FROM s WHERE g.id = s.id`, id)
			if err != nil {
				return notFound(err)
			}
			ended = tag.RowsAffected()
		}
		cur, err := scanLink(tx.QueryRow(ctx, "SELECT "+linkCols+" FROM share_links WHERE id = $1 FOR NO KEY UPDATE", id))
		if err != nil {
			return notFound(err)
		}
		if cur.State != LinkActive {
			return ErrLinkNotActive
		}
		out, err = scanLink(tx.QueryRow(ctx, "UPDATE share_links SET token_hash = $2, updated_at = now() WHERE id = $1 RETURNING "+linkCols, id, tokenHash))
		if err != nil {
			return err
		}
		return audit(ctx, tx, actor, "link.rotate", &out.ID, map[string]any{"end_sessions": endSessions, "sessions_ended": ended})
	})
	return out, err
}

// lockLinkAdvisory takes the per-link transaction lock that serializes
// session creation (exchange) with rotation. It comes before any row lock
// (design 4: before L5).
func lockLinkAdvisory(ctx context.Context, tx pgx.Tx, linkID string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('share-link:' || $1, 0))", linkID)
	return err
}

// DeleteLink claims a link for deletion (irreversible state deleting); the
// janitor purges it. Idempotent.
func (s *Store) DeleteLink(ctx context.Context, id string, actor string) (Link, error) {
	var out Link
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := scanLink(tx.QueryRow(ctx, "SELECT "+linkCols+" FROM share_links WHERE id = $1 FOR NO KEY UPDATE", id))
		if err != nil {
			return notFound(err)
		}
		if cur.State == LinkDeleting {
			out = cur
			return nil
		}
		out, err = scanLink(tx.QueryRow(ctx, `UPDATE share_links SET state = 'deleting', deleting_at = now(), updated_at = now()
			WHERE id = $1 RETURNING `+linkCols, id))
		if err != nil {
			return err
		}
		return audit(ctx, tx, actor, "link.delete", &out.ID, nil)
	})
	return out, err
}

// --- owner views of guest data ---------------------------------------------

// GuestConversationSummary is a guest conversation in the owner's list.
type GuestConversationSummary struct {
	ConversationSummary
	SessionID   string `json:"session_id"`
	DisplayName string `json:"display_name"`
}

// ListGuestConversations lists a link's guest conversations (read scope),
// optionally of one session, most recently updated first.
func (s *Store) ListGuestConversations(ctx context.Context, scope Scope, sessionID string, limit int, after *ConversationCursor) ([]GuestConversationSummary, error) {
	if scope.kind != scopeLinkRead {
		if err := scope.valid(false); err != nil {
			return nil, err
		}
		return nil, ErrInvalidScope
	}
	cond, args, _ := scope.sqlCond("c", 1, false)
	sql := "SELECT " + prefixed(summaryCols, "c") + ", c.guest_session_id::text, s.display_name FROM conversations c JOIN guest_sessions s ON s.id = c.guest_session_id WHERE " + cond
	if sessionID != "" {
		sql += fmt.Sprintf(" AND c.guest_session_id = $%d", len(args)+1)
		args = append(args, sessionID)
	}
	if after != nil {
		sql += fmt.Sprintf(" AND (c.updated_at, c.id) < ($%d, $%d)", len(args)+1, len(args)+2)
		args = append(args, after.UpdatedAt, after.ID)
	}
	sql += fmt.Sprintf(" ORDER BY c.updated_at DESC, c.id DESC LIMIT %d", limit)
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (GuestConversationSummary, error) {
		var g GuestConversationSummary
		c := &g.ConversationSummary
		err := r.Scan(&c.ID, &c.Title, &c.TitleSet, &c.Provider, &c.Model, &c.CreatedAt, &c.UpdatedAt, &g.SessionID, &g.DisplayName)
		return g, err
	})
}

// UsageRow is a ledger row (owner view).
type UsageRow struct {
	ID             string
	SessionID      string
	ConversationID *string
	Provider       string
	Model          string
	Status         string
	Outcome        *string
	Dispatched     *bool
	UsageFinal     *bool
	ReservedIn     int64
	ReservedOut    int64
	ReservedS      int64
	ReservedF      int64
	ReservedC      int64
	Input          *int64
	Output         *int64
	Searches       *int64
	Fetches        *int64
	Code           *int64
	CountsTurn     *bool
	Continuations  int
	CreatedAt      time.Time
	SettledAt      *time.Time
	// ReservedCredits and Credits (charged, settled rows) in micro-credits;
	// Weights is the snapshot the turn is charged with (nil before credits).
	ReservedCredits int64
	Credits         *int64
	Weights         json.RawMessage
}

// ListUsage returns a link's ledger rows, newest first.
func (s *Store) ListUsage(ctx context.Context, linkID string, limit int, after *LinkCursor) ([]UsageRow, error) {
	args := []any{linkID, limit}
	cond := ""
	if after != nil {
		cond = " AND (created_at, id) < ($3, $4)"
		args = append(args, after.CreatedAt, after.ID)
	}
	rows, err := s.pool.Query(ctx, `SELECT id::text, session_id::text, conversation_id::text, provider, model, status, outcome, dispatched, usage_final,
		reserved_in, reserved_out, reserved_searches, reserved_fetches, reserved_code, input_tokens, output_tokens, web_searches, web_fetches,
		code_exec_turns, counts_turn, continuations, created_at, settled_at, reserved_credits, credits, credit_weights
		FROM share_usage WHERE link_id = $1`+cond+` ORDER BY created_at DESC, id DESC LIMIT $2`, args...)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UsageRow, error) {
		var u UsageRow
		err := r.Scan(&u.ID, &u.SessionID, &u.ConversationID, &u.Provider, &u.Model, &u.Status, &u.Outcome, &u.Dispatched, &u.UsageFinal,
			&u.ReservedIn, &u.ReservedOut, &u.ReservedS, &u.ReservedF, &u.ReservedC, &u.Input, &u.Output, &u.Searches, &u.Fetches,
			&u.Code, &u.CountsTurn, &u.Continuations, &u.CreatedAt, &u.SettledAt, &u.ReservedCredits, &u.Credits, &u.Weights)
		return u, err
	})
}
