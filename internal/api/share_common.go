package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/share"
)

// ShareOptions configure public share links (docs/share-links-design.md
// 9.3). Zero values get the defaults.
type ShareOptions struct {
	// Enabled (SHARE_LINKS) serves the guest API and the owner's
	// /api/share/*; /s/{lid} and the static files are served either way.
	Enabled bool
	// Dev (SHARE_DEV, local only): the guest cookie drops the __Host-
	// prefix and Secure on plain http.
	Dev bool
	// MaxStreams caps concurrent guest generations per process (2).
	MaxStreams int
	// AttachQuotaBytes caps all guest attachments together (1 GiB).
	AttachQuotaBytes int64
	// ConversationMaxBytes caps a guest conversation (1 MiB).
	ConversationMaxBytes int64
	// SessionTTL is a guest session's lifetime (720h); Retention keeps a
	// revoked or expired link's data for the owner (720h).
	SessionTTL time.Duration
	Retention  time.Duration
	// TrustedProxies: only from these peers is the right-most
	// X-Forwarded-For used as the client IP.
	TrustedProxies []netip.Prefix
	// AuthHeader is the owner identity header (removed from guest
	// requests along with the standard proxy identity headers).
	AuthHeader string
	// Tool caps of the server (policy validation bounds).
	WebSearchMaxUses, WebFetchMaxUses, PauseTurnMax int
	// GuestBigBufferBytes: guests' part of the big-buffer budget (32 MiB).
	GuestBigBufferBytes int64

	// Revocation watcher (design 1.10): check every WatchInterval (5s),
	// each check bounded by WatchTimeout (2s); without a successful check
	// for WatchFailClosed (30s) the stream is stopped.
	WatchInterval   time.Duration
	WatchTimeout    time.Duration
	WatchFailClosed time.Duration
	// Janitor: orphaned reservations older than OrphanAge (2m) are charged
	// in full every JanitorInterval (30s); purges run every PurgeInterval
	// (10m); counters are recomputed every RecalcEvery (7 days).
	JanitorInterval time.Duration
	PurgeInterval   time.Duration
	OrphanAge       time.Duration
	RecalcEvery     time.Duration
	// In-app IP limits (design 1.7): guest API requests per minute (120),
	// token exchanges per minute (10), sessions created per hour (5).
	IPRequestsPerMinute int
	ExchangesPerMinute  int
	SessionsPerHour     int
	// CountTimeout bounds the exact input count before dispatch (10s).
	CountTimeout time.Duration
	// IPv6PrefixBits: IPv6 clients are limited per prefix of this length
	// (64; one subscriber usually holds a whole /64 or /56).
	IPv6PrefixBits int
	// LinkSessionsPerHour caps the sessions created per link per hour
	// across all clients and pods (30; exact, in the database).
	LinkSessionsPerHour int
	// GuestDBConcurrency caps the guest requests (other than turn streams,
	// which have their own slots) that run at once, so guests never hold
	// the owner's database connections (4).
	GuestDBConcurrency int
	// AppVerifier verifies the Google ID tokens of the app sign-in
	// (APP_GOOGLE_CLIENT_IDS); nil turns the app sign-in off.
	AppVerifier AppVerifier
	// DeviceTTL: an app device stays signed in this long after it was last
	// used (APP_DEVICE_TTL, 180 days).
	DeviceTTL time.Duration
}

func (o *ShareOptions) defaults(all Options) {
	setDefault(&o.MaxStreams, 2)
	setDefault(&o.AttachQuotaBytes, 1<<30)
	setDefault(&o.ConversationMaxBytes, 1<<20)
	setDefault(&o.SessionTTL, 720*time.Hour)
	setDefault(&o.Retention, 720*time.Hour)
	setDefault(&o.WebSearchMaxUses, 5)
	setDefault(&o.WebFetchMaxUses, 3)
	setDefault(&o.PauseTurnMax, 5)
	setDefault(&o.GuestBigBufferBytes, 32<<20)
	setDefault(&o.WatchInterval, 5*time.Second)
	setDefault(&o.WatchTimeout, 2*time.Second)
	setDefault(&o.WatchFailClosed, 30*time.Second)
	setDefault(&o.JanitorInterval, 30*time.Second)
	setDefault(&o.PurgeInterval, 10*time.Minute)
	setDefault(&o.OrphanAge, 2*time.Minute)
	setDefault(&o.RecalcEvery, 7*24*time.Hour)
	setDefault(&o.IPRequestsPerMinute, 120)
	setDefault(&o.ExchangesPerMinute, 10)
	setDefault(&o.SessionsPerHour, 5)
	setDefault(&o.CountTimeout, 10*time.Second)
	setDefault(&o.IPv6PrefixBits, 64)
	setDefault(&o.LinkSessionsPerHour, 30)
	setDefault(&o.GuestDBConcurrency, 4)
	setDefault(&o.DeviceTTL, 180*24*time.Hour)
	if o.AuthHeader == "" {
		o.AuthHeader = "X-Auth-Request-Email"
	}
	o.MaxStreams = min(o.MaxStreams, max(all.MaxConcurrentStreams, 1))
	o.GuestBigBufferBytes = min(o.GuestBigBufferBytes, all.BigBufferBytes)
}

// ShareStore is the share link persistence; *db.Store implements it.
type ShareStore interface {
	ShareEnabled(ctx context.Context) (bool, error)
	SetShareEnabled(ctx context.Context, on bool, actor string) error
	GetCreditWeights(ctx context.Context) (db.CreditWeights, error)
	SetCreditWeights(ctx context.Context, t *db.WeightTable, actor string) (db.CreditWeights, error)
	ListAudit(ctx context.Context, linkID string, before int64, limit int) ([]db.AuditEvent, error)
	ListTemplates(ctx context.Context) ([]db.Template, error)
	GetTemplate(ctx context.Context, id string) (db.Template, error)
	CreateTemplate(ctx context.Context, t db.Template, actor string) (db.Template, error)
	UpdateTemplate(ctx context.Context, id string, p db.TemplatePatch, actor string) (db.Template, error)
	DeleteTemplate(ctx context.Context, id string, actor string) error
	CreateLink(ctx context.Context, n db.NewLink, retention time.Duration, actor string) (db.Link, error)
	GetLink(ctx context.Context, id string) (db.Link, error)
	ListLinks(ctx context.Context, state string, limit int, after *db.LinkCursor) ([]db.Link, error)
	UpdateLink(ctx context.Context, id string, p db.LinkPatch, retention time.Duration, actor string) (db.Link, error)
	RevokeLink(ctx context.Context, id string, retention time.Duration, actor string) (db.Link, error)
	RotateLink(ctx context.Context, id string, tokenHash []byte, endSessions bool, actor string) (db.Link, error)
	DeleteLink(ctx context.Context, id string, actor string) (db.Link, error)
	ListSessions(ctx context.Context, linkID string) ([]db.GuestSession, error)
	RevokeSession(ctx context.Context, linkID, sessionID, actor string) (db.GuestSession, error)
	AuthenticateGuest(ctx context.Context, publicID string, secretHash []byte) (db.GuestAuth, error)
	VerifyLinkSecret(ctx context.Context, publicID, secret string) (db.LinkForExchange, error)
	CreateGuestSession(ctx context.Context, linkID, linkSecret string, secretHash []byte, displayName string, ttl time.Duration, perHour int) (db.GuestSession, error)
	SetSessionDisplayName(ctx context.Context, sessionID, linkID, name string) (db.GuestSession, error)
	GuestQuota(ctx context.Context, sessionID, linkID string) (share.Quota, error)
	ListGuestConversations(ctx context.Context, scope db.Scope, sessionID string, limit int, after *db.ConversationCursor) ([]db.GuestConversationSummary, error)
	ListUsage(ctx context.Context, linkID string, limit int, after *db.LinkCursor) ([]db.UsageRow, error)
	AdjustInputReservation(ctx context.Context, usageID string, n, extra, minOut int64) (int64, error)
	ReserveContinuation(ctx context.Context, usageID string, need, turnCap int64) error
	SettleUsage(ctx context.Context, st share.Settlement) error
	SettleOrphans(ctx context.Context, minAge time.Duration, limit int) (int, error)
	GuestStreamAllowed(ctx context.Context, sessionID string) (bool, error)
	ClaimExpiredLinks(ctx context.Context) ([]string, error)
	DeletingLinks(ctx context.Context, limit int) ([]string, error)
	PurgeLink(ctx context.Context, linkID string, stale time.Duration) (bool, error)
	PurgeExpiredSessions(ctx context.Context, retention, stale time.Duration, limit int) (int, error)
	ReserveShareStorage(ctx context.Context, linkID string, n, guestQuota int64) error
	ReleaseShareStorage(ctx context.Context, linkID string, n int64) error
	EnqueueGuestS3Deletion(ctx context.Context, key string, size int64, linkID string) error
	RecalcShareCounters(ctx context.Context, linkID string) error
	RecalcAllShareCounters(ctx context.Context) error
	// App sign-in (guest_app.go).
	AppSignIn(ctx context.Context, p db.AppSignInParams) (db.AppSignInResult, error)
	RenewDevice(ctx context.Context, deviceID string, ttl time.Duration) (time.Time, error)
	SignOutDevice(ctx context.Context, publicID string, secretHash []byte) (bool, error)
	ListDevices(ctx context.Context, linkID string) ([]db.GuestDevice, error)
	RevokeDevice(ctx context.Context, linkID, deviceID, actor string) (db.GuestDevice, error)
}

// Share error codes (design 7.5).
const (
	CodeGuestSessionRequired  = "guest_session_required"
	CodeSessionRevoked        = "session_revoked"
	CodeLinkNotFound          = "link_not_found"
	CodeShareUnavailable      = "share_unavailable"
	CodeShareDisabled         = "share_disabled"
	CodeLinkRevoked           = "link_revoked"
	CodeLinkExpired           = "link_expired"
	CodeQuotaExhausted        = "quota_exhausted"
	CodeRateLimited           = "rate_limited"
	CodeContextBudgetExceeded = "context_budget_exceeded"
	CodeForbiddenByPolicy     = "forbidden_by_policy"
	CodeNoModelAvailable      = "no_model_available"
	CodeInvalidPolicy         = "invalid_policy"
	CodeInvalidWeights        = "invalid_weights"
	CodeLinkNotActive         = "link_not_active"
	CodeConflict              = "conflict"
)

// SSE error kinds of guest turns (design 7.6).
const (
	KindQuotaExhausted        = "quota_exhausted"
	KindInputCountFailed      = "input_count_failed"
	KindContextBudgetExceeded = "context_budget_exceeded"
	KindLinkRevoked           = "link_revoked"
	KindLinkCheckFailed       = "link_check_failed"
)

// SSE notice kinds of guest turns.
const (
	NoticeQuotaCapped  = "quota_capped"
	NoticeToolsLimited = "tools_limited"
)

var (
	// errLinkRevoked: the link, session or sharing was turned off while a
	// guest stream ran (watcher or an owner action in this process).
	errLinkRevoked = errors.New("share link revoked")
	// errLinkCheckFailed: the watcher could not check the link for
	// WatchFailClosed (fail closed).
	errLinkCheckFailed = errors.New("share link state could not be checked")
)

// shareError writes the response for a share-related error and reports
// whether err was one. forbidStatus is the status of a policy refusal of a
// request value (400); a disabled action is always 403.
func shareError(w http.ResponseWriter, err error, forbidStatus int) bool {
	var (
		qe  *share.QuotaError
		re  *share.RateError
		be  *share.BusyError
		pe  *share.PolicyError
		ce  *share.ContextBudgetError
		le  *db.LinkExpiredError
		sfe *db.StorageFullError
		ne  *share.NeedsCodeError
		cre *share.CountRequiredError
		nm  *noModelError
	)
	switch {
	case errors.As(err, &qe):
		writeErrorDetail(w, http.StatusForbidden, CodeQuotaExhausted, "사용 한도에 도달했습니다", map[string]any{"scope": qe.Scope, "metric": qe.Metric})
	case errors.As(err, &re):
		w.Header().Set("Retry-After", strconv.Itoa(re.RetryAfter))
		writeErrorDetail(w, http.StatusTooManyRequests, CodeRateLimited, "요청이 너무 잦습니다. 잠시 후 다시 시도하세요", map[string]any{"scope": re.Scope, "retry_after": re.RetryAfter})
	case errors.As(err, &be):
		writeError(w, http.StatusTooManyRequests, CodeBusy, "동시에 생성할 수 있는 답변 수를 넘었습니다. 잠시 후 다시 시도하세요")
	case errors.As(err, &pe):
		status := forbidStatus
		switch pe.Field {
		case "regenerate", "edit", "delete_conversations":
			status = http.StatusForbidden // a disabled action (G11, G13, G14)
		}
		writeErrorDetail(w, status, CodeForbiddenByPolicy, "공유 정책에서 허용하지 않는 요청입니다", map[string]any{"field": pe.Field})
	case errors.As(err, &ce):
		detail := map[string]any{"max_input_tokens": ce.MaxInputTokens}
		if ce.MaxCredits != nil {
			detail["max_credits"] = *ce.MaxCredits
		}
		writeErrorDetail(w, http.StatusRequestEntityTooLarge, CodeContextBudgetExceeded, ce.Error(), detail)
	case errors.As(err, &cre):
		writeErrorDetail(w, http.StatusBadRequest, CodeForbiddenByPolicy, cre.Error(), map[string]any{"field": "model"})
	case errors.As(err, &ne):
		writeError(w, http.StatusBadRequest, CodeNeedsCodeExecution, ne.Error())
	case errors.As(err, &nm):
		writeError(w, http.StatusServiceUnavailable, CodeNoModelAvailable, "지금 사용할 수 있는 모델이 없습니다")
	case errors.As(err, &le):
		writeErrorDetail(w, http.StatusGone, CodeLinkExpired, "링크가 만료되었습니다", map[string]any{"expired_at": le.ExpiredAt.UTC()})
	case errors.As(err, &sfe):
		writeErrorDetail(w, http.StatusInsufficientStorage, CodeStorageFull, "첨부 저장 공간이 가득 찼습니다", map[string]any{"scope": sfe.Scope, "reason": ReasonStorageFull})
	case errors.Is(err, db.ErrLinkRevoked):
		writeError(w, http.StatusForbidden, CodeLinkRevoked, "이 링크는 더 이상 사용할 수 없습니다")
	case errors.Is(err, db.ErrShareDisabled):
		writeError(w, http.StatusForbidden, CodeShareDisabled, "공유가 일시적으로 꺼져 있습니다")
	case errors.Is(err, db.ErrSessionRevoked):
		writeError(w, http.StatusForbidden, CodeSessionRevoked, "소유자가 이 세션을 종료했습니다")
	case errors.Is(err, db.ErrGuestSessionRequired):
		writeError(w, http.StatusUnauthorized, CodeGuestSessionRequired, "처음 받은 링크를 다시 열어 주세요")
	case errors.Is(err, db.ErrLinkNotFound):
		writeError(w, http.StatusNotFound, CodeLinkNotFound, "링크를 찾을 수 없습니다")
	default:
		return false
	}
	return true
}

// noModelError: none of the policy's models is usable (503).
type noModelError struct{}

func (noModelError) Error() string { return "no allowed model is available" }
