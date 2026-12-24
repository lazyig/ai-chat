// Package config loads application settings from environment variables.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ai-chat/internal/mcp"
)

// OpenAICompatEndpoint describes one OpenAI-compatible server (Ollama,
// llama.cpp, LM Studio, vLLM, ...). Configured via OPENAI_COMPAT_ENDPOINTS as
// a JSON array, e.g.
//
//	[{"name":"ollama","base_url":"http://localhost:11434/v1","models":["llama3.2"]}]
//
// The API key may be given inline ("api_key") or, preferably, via an env var
// named by "api_key_env" so the JSON itself is not secret.
type OpenAICompatEndpoint struct {
	Name      string   `json:"name"`
	BaseURL   string   `json:"base_url"`
	APIKey    string   `json:"api_key,omitempty"`
	APIKeyEnv string   `json:"api_key_env,omitempty"`
	Models    []string `json:"models,omitempty"`
	// VisionModels lists models that accept images (exact ids, or a prefix
	// ending in "*").
	VisionModels []string `json:"vision_models,omitempty"`
}

// Config holds all runtime settings.
type Config struct {
	ListenAddr      string
	DatabaseURL     string
	ShutdownTimeout time.Duration
	// ShutdownDelay keeps serving (with /readyz failing) for this long after
	// SIGTERM before the listener closes. 0 by default: in k8s a preStop
	// sleep does the same job.
	ShutdownDelay time.Duration
	// StreamStaleAfter: a streaming message whose heartbeat (updated_at) is
	// older than this is considered dead (crashed server) and is marked
	// interrupted. Live streams renew their heartbeat every ~10s.
	StreamStaleAfter time.Duration

	// Generation bounds (see README):
	// ConversationMaxBytes caps the stored size (sum of message bytes) of a
	// conversation: a turn that would exceed it is refused (413).
	ConversationMaxBytes int64
	// MaxConcurrentStreams caps concurrent generations in this process (429 beyond).
	MaxConcurrentStreams int
	// MaxOutputBytes caps one answer; longer output is cut and saved with a note.
	MaxOutputBytes int
	// UpstreamIdleTimeout aborts a generation when the provider sends
	// nothing at all (no text, keep-alive or thinking) for this long.
	UpstreamIdleTimeout time.Duration
	// GenerationTimeout bounds one generation end to end.
	GenerationTimeout time.Duration

	AuthHeader    string
	AllowedEmails []string // lower-cased, trimmed
	AuthDisabled  bool

	AnthropicAPIKey string
	// AnthropicMaxTokens overrides the per-model default max_tokens (0 = default).
	AnthropicMaxTokens int

	// GoogleMaxTokens sets maxOutputTokens for Gemini (0 = model default).
	GoogleMaxTokens int
	GeminiAPIKey    string
	// Gemini Enterprise Agent Platform (formerly Vertex AI; the SDK and API
	// still call it Vertex). AGENT_PLATFORM_* with deprecated VERTEX_* aliases.
	AgentPlatformProject  string
	AgentPlatformLocation string
	// AgentPlatformAPIKey enables express mode (API key instead of ADC).
	AgentPlatformAPIKey string
	// AgentPlatformAuth selects the auth method: "auto" (default: API key if
	// set, else ADC if a project is set), "apikey" or "adc".
	AgentPlatformAuth            string
	GoogleApplicationCredentials string

	// OpenAIAPIKey enables the official OpenAI Responses API provider.
	OpenAIAPIKey string
	// OpenAIMaxTokens overrides max_output_tokens (0 = provider default).
	OpenAIMaxTokens int

	OpenAICompat []OpenAICompatEndpoint

	MockProvider bool

	// Attachment storage (S3-compatible, path-style). Attachments are
	// disabled unless endpoint, bucket and both keys are set.
	S3Endpoint        string
	S3Bucket          string
	S3Region          string
	S3AccessKeyID     string
	S3SecretAccessKey string

	// Attachment limits.
	AttachImageMaxBytes int64 // per image (10 MiB)
	AttachPDFMaxBytes   int64 // per PDF (32 MiB)
	// AttachTextMaxBytes caps one text file (csv, md, source code; 2 MiB);
	// AttachFileMaxBytes one office/data file (xlsx, docx, …; 32 MiB).
	AttachTextMaxBytes int64
	AttachFileMaxBytes int64
	// AttachTextRequestMaxBytes caps the text documents of one request
	// (3 MiB: they all go into the model's context); older ones become
	// placeholders first. AttachTextContextMaxBytes: with code execution in
	// a separate container (Anthropic), a larger text file is only uploaded
	// into the container, not read into the context (256 KiB).
	AttachTextRequestMaxBytes int64
	AttachTextContextMaxBytes int64
	AttachMaxPerMessage       int           // attachments per message (10)
	AttachMessageMaxBytes     int64         // attachment bytes per message (64 MiB)
	AttachQuotaBytes          int64         // total stored bytes (5 GiB)
	AttachUnboundTTL          time.Duration // unsent uploads are deleted after this (24h)
	AttachGCInterval          time.Duration // attachment GC period (10m)
	AttachDeleteInterval      time.Duration // deletion queue poll period (1m)

	// TurnMaxBytes bounds what one turn accumulates (text, thinking, tool
	// parts, raw frames; 4 MiB). BigBufferBytes is the process-wide budget
	// for large in-memory buffers (inline attachments; 96 MiB).
	TurnMaxBytes   int64
	BigBufferBytes int64
	// WebSearchMaxUses / WebFetchMaxUses cap the Anthropic web searches /
	// fetches of one answer (5 / 3); PauseTurnMax caps its pause_turn
	// continuations (5).
	WebSearchMaxUses, WebFetchMaxUses, PauseTurnMax int
	// Generated files (code execution output): FinalizeTimeout bounds the
	// wait for them after the model finished (60s); GeneratedFileMaxBytes
	// caps one file (32 MiB), GeneratedTurnMaxBytes all of one answer
	// (64 MiB).
	FinalizeTimeout       time.Duration
	GeneratedFileMaxBytes int64
	GeneratedTurnMaxBytes int64

	// Deprecations lists deprecated settings in use (names only), for the
	// caller to log.
	Deprecations []string

	// DefaultProvider/DefaultModel come from DEFAULT_MODEL ("provider:model"):
	// the model for new chats when available. Empty: the first enabled
	// provider's recommended model.
	DefaultProvider string
	DefaultModel    string

	// TitleModel is the auto-title model from TITLE_MODEL: "provider:model",
	// "off" (disabled) or "" (cheapest available cloud model).
	TitleModel string

	// Public share links (docs/share-links-design.md 9.3).
	// ShareLinks (SHARE_LINKS) serves the guest API and /api/share/*.
	ShareLinks bool
	// ShareDev (SHARE_DEV): local development only (needs AUTH_DISABLED).
	ShareDev bool
	// RouteHeader / RouteHeaderRequired: the gateway's route marker
	// (X-AI-Chat-Route; with required, owner paths need exactly "owner").
	RouteHeader         string
	RouteHeaderRequired bool
	// PrivacyFile (PRIVACY_FILE): HTML file served at /privacy instead of the
	// embedded placeholder ("" = the embedded page).
	PrivacyFile string
	// TrustedProxies (TRUSTED_PROXIES): CIDRs whose X-Forwarded-For is used
	// for the client IP.
	TrustedProxies []netip.Prefix
	// ShareMaxConcurrentStreams caps concurrent guest generations per
	// process (2; 1..MAX_CONCURRENT_STREAMS-1).
	ShareMaxConcurrentStreams int
	// ShareAttachQuotaBytes caps all guest attachments (1 GiB, at most
	// ATTACH_QUOTA_BYTES); ShareConversationMaxBytes a guest conversation
	// (1 MiB, 64 KiB..CONVERSATION_MAX_BYTES).
	ShareAttachQuotaBytes     int64
	ShareConversationMaxBytes int64
	// ShareSessionTTL is a guest session's lifetime (720h); ShareRetention
	// keeps a revoked or expired link's data (720h, at least 1h).
	ShareSessionTTL time.Duration
	ShareRetention  time.Duration
	// ShareIPv6PrefixBits: IPv6 guests are rate limited per prefix of this
	// length (SHARE_IPV6_PREFIX, 64).
	ShareIPv6PrefixBits int
	// AppGoogleClientIDs are the OAuth client ids the app's Google ID tokens
	// may be issued for (APP_GOOGLE_CLIENT_IDS, comma-separated; empty =
	// the app sign-in is off). AppDeviceTTL: a signed-in device stays
	// signed in this long after its last use (APP_DEVICE_TTL, 180 days).
	AppGoogleClientIDs []string
	AppDeviceTTL       time.Duration
	// MCPKey encrypts connector credentials (MCP_ENCRYPTION_KEY, 32 bytes;
	// nil = only connectors without credentials). MCPPrivateCIDRs are the
	// non-public networks connectors may reach (MCP_PRIVATE_CIDRS).
	MCPKey          []byte
	MCPPrivateCIDRs []netip.Prefix
	// shareStreamsSet: SHARE_MAX_CONCURRENT_STREAMS was given explicitly.
	shareStreamsSet bool
}

// Load reads configuration using getenv (normally os.Getenv).
func Load(getenv func(string) string) (*Config, error) {
	var errs []error
	str := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	boolean := func(key string) bool {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return false
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: invalid boolean %q", key, v))
		}
		return b
	}

	c := &Config{
		ListenAddr:                   str("LISTEN_ADDR", ":8080"),
		DatabaseURL:                  str("DATABASE_URL", ""),
		AuthHeader:                   str("AUTH_HEADER", "X-Auth-Request-Email"),
		AuthDisabled:                 boolean("AUTH_DISABLED"),
		AnthropicAPIKey:              str("ANTHROPIC_API_KEY", ""),
		OpenAIAPIKey:                 str("OPENAI_API_KEY", ""),
		GeminiAPIKey:                 str("GEMINI_API_KEY", ""),
		GoogleApplicationCredentials: str("GOOGLE_APPLICATION_CREDENTIALS", ""),
		MockProvider:                 boolean("MOCK_PROVIDER"),
		ShutdownTimeout:              60 * time.Second,
		StreamStaleAfter:             45 * time.Second,
		ConversationMaxBytes:         8 << 20,
		MaxConcurrentStreams:         4,
		MaxOutputBytes:               2 << 20,
		UpstreamIdleTimeout:          180 * time.Second,
		GenerationTimeout:            30 * time.Minute,
		S3Endpoint:                   str("S3_ENDPOINT", ""),
		S3Bucket:                     str("S3_BUCKET", ""),
		S3Region:                     str("S3_REGION", "us-east-1"),
		S3AccessKeyID:                str("S3_ACCESS_KEY_ID", ""),
		S3SecretAccessKey:            str("S3_SECRET_ACCESS_KEY", ""),
		AttachImageMaxBytes:          10 << 20,
		AttachPDFMaxBytes:            32 << 20,
		AttachTextMaxBytes:           2 << 20,
		AttachFileMaxBytes:           32 << 20,
		AttachTextRequestMaxBytes:    3 << 20,
		AttachTextContextMaxBytes:    256 << 10,
		AttachMaxPerMessage:          10,
		AttachMessageMaxBytes:        64 << 20,
		AttachQuotaBytes:             5 << 30,
		AttachUnboundTTL:             24 * time.Hour,
		AttachGCInterval:             10 * time.Minute,
		AttachDeleteInterval:         time.Minute,
		TurnMaxBytes:                 4 << 20,
		BigBufferBytes:               96 << 20,
		WebSearchMaxUses:             5,
		WebFetchMaxUses:              3,
		PauseTurnMax:                 5,
		FinalizeTimeout:              60 * time.Second,
		GeneratedFileMaxBytes:        32 << 20,
		GeneratedTurnMaxBytes:        64 << 20,
		ShareLinks:                   boolean("SHARE_LINKS"),
		ShareDev:                     boolean("SHARE_DEV"),
		RouteHeader:                  str("ROUTE_HEADER", "X-AI-Chat-Route"),
		RouteHeaderRequired:          boolean("ROUTE_HEADER_REQUIRED"),
		PrivacyFile:                  str("PRIVACY_FILE", ""),
		ShareMaxConcurrentStreams:    2,
		ShareAttachQuotaBytes:        1 << 30,
		ShareConversationMaxBytes:    1 << 20,
		ShareSessionTTL:              720 * time.Hour,
		ShareRetention:               720 * time.Hour,
		ShareIPv6PrefixBits:          64,
		AppDeviceTTL:                 180 * 24 * time.Hour,
	}

	duration := func(key string, min time.Duration, dst *time.Duration) {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d < min {
				errs = append(errs, fmt.Errorf("%s: invalid duration %q (minimum %s)", key, v, min))
			} else {
				*dst = d
			}
		}
	}
	duration("UPSTREAM_IDLE_TIMEOUT", 5*time.Second, &c.UpstreamIdleTimeout)
	duration("SHARE_SESSION_TTL", time.Minute, &c.ShareSessionTTL)
	duration("SHARE_RETENTION", time.Hour, &c.ShareRetention)
	duration("APP_DEVICE_TTL", 48*time.Hour, &c.AppDeviceTTL)
	for _, v := range strings.Split(getenv("APP_GOOGLE_CLIENT_IDS"), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		// OAuth client ids look like 123-abc.apps.googleusercontent.com.
		if strings.ContainsAny(v, " \t\"'") || !strings.HasSuffix(v, ".apps.googleusercontent.com") {
			errs = append(errs, fmt.Errorf("APP_GOOGLE_CLIENT_IDS: %q is not an OAuth client id (…apps.googleusercontent.com)", v))
			continue
		}
		c.AppGoogleClientIDs = append(c.AppGoogleClientIDs, v)
	}
	for _, v := range strings.Split(getenv("TRUSTED_PROXIES"), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(v)
		if err != nil {
			// A bare address is a /32 (/128).
			a, aerr := netip.ParseAddr(v)
			if aerr != nil {
				errs = append(errs, fmt.Errorf("TRUSTED_PROXIES: invalid CIDR %q", v))
				continue
			}
			pfx = netip.PrefixFrom(a, a.BitLen())
		}
		// A broad range would trust X-Forwarded-For from arbitrary peers.
		if a := pfx.Addr(); (a.Is4() || a.Is4In6()) && pfx.Bits() < 16 || a.Is6() && !a.Is4In6() && pfx.Bits() < 32 {
			errs = append(errs, fmt.Errorf("TRUSTED_PROXIES: %q is too broad (at most /16 for IPv4, /32 for IPv6)", v))
			continue
		}
		c.TrustedProxies = append(c.TrustedProxies, pfx.Masked())
	}
	if v := strings.TrimSpace(getenv("MCP_ENCRYPTION_KEY")); v != "" {
		k, err := mcp.ParseKey(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("MCP_ENCRYPTION_KEY: %w", err)) // never echoes the value
		}
		c.MCPKey = k
	}
	for _, v := range strings.Split(getenv("MCP_PRIVATE_CIDRS"), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(v)
		if err != nil {
			a, aerr := netip.ParseAddr(v)
			if aerr != nil {
				errs = append(errs, fmt.Errorf("MCP_PRIVATE_CIDRS: invalid CIDR %q", v))
				continue
			}
			pfx = netip.PrefixFrom(a, a.BitLen())
		}
		c.MCPPrivateCIDRs = append(c.MCPPrivateCIDRs, pfx.Masked())
	}
	if v := strings.TrimSpace(getenv("SHARE_IPV6_PREFIX")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 32 || n > 128 {
			errs = append(errs, fmt.Errorf("SHARE_IPV6_PREFIX: must be an integer between 32 and 128, got %q", v))
		} else {
			c.ShareIPv6PrefixBits = n
		}
	}
	if v := strings.TrimSpace(getenv("SHARE_MAX_CONCURRENT_STREAMS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 999 {
			errs = append(errs, fmt.Errorf("SHARE_MAX_CONCURRENT_STREAMS: must be a positive integer, got %q", v))
		} else {
			c.ShareMaxConcurrentStreams, c.shareStreamsSet = n, true
		}
	}
	duration("GENERATION_TIMEOUT", 10*time.Second, &c.GenerationTimeout)
	duration("FINALIZE_TIMEOUT", time.Second, &c.FinalizeTimeout)
	byteSize := func(key string, min, max int64) int64 {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return 0
		}
		n, err := ParseBytes(v)
		if err != nil || n < min || n > max {
			errs = append(errs, fmt.Errorf("%s: invalid size %q (bytes, or with KiB/MiB/GiB; %d..%d)", key, v, min, max))
			return 0
		}
		return n
	}
	if n := byteSize("CONVERSATION_MAX_BYTES", 64<<10, 1<<30); n > 0 {
		c.ConversationMaxBytes = n
	}
	if n := byteSize("MAX_OUTPUT_BYTES", 1<<10, 64<<20); n > 0 {
		c.MaxOutputBytes = int(n)
	}
	for _, b := range []struct {
		key      string
		min, max int64
		dst      *int64
	}{
		{"ATTACH_IMAGE_MAX_BYTES", 1 << 10, 64 << 20, &c.AttachImageMaxBytes},
		{"ATTACH_PDF_MAX_BYTES", 1 << 10, 256 << 20, &c.AttachPDFMaxBytes},
		{"ATTACH_TEXT_MAX_BYTES", 1 << 10, 32 << 20, &c.AttachTextMaxBytes},
		{"ATTACH_FILE_MAX_BYTES", 1 << 10, 256 << 20, &c.AttachFileMaxBytes},
		{"ATTACH_TEXT_REQUEST_MAX_BYTES", 1 << 10, 64 << 20, &c.AttachTextRequestMaxBytes},
		{"ATTACH_TEXT_CONTEXT_MAX_BYTES", 1 << 10, 64 << 20, &c.AttachTextContextMaxBytes},
		{"ATTACH_MESSAGE_MAX_BYTES", 1 << 10, 1 << 30, &c.AttachMessageMaxBytes},
		{"ATTACH_QUOTA_BYTES", 1 << 20, 1 << 40, &c.AttachQuotaBytes},
		{"TURN_MAX_BYTES", 64 << 10, 256 << 20, &c.TurnMaxBytes},
		{"BIG_BUFFER_BYTES", 16 << 20, 4 << 30, &c.BigBufferBytes},
		{"GENERATED_FILE_MAX_BYTES", 1 << 10, 1 << 30, &c.GeneratedFileMaxBytes},
		{"GENERATED_TURN_MAX_BYTES", 1 << 10, 4 << 30, &c.GeneratedTurnMaxBytes},
		{"SHARE_ATTACH_QUOTA_BYTES", 0, 1 << 40, &c.ShareAttachQuotaBytes},
		{"SHARE_CONVERSATION_MAX_BYTES", 64 << 10, 1 << 30, &c.ShareConversationMaxBytes},
	} {
		if n := byteSize(b.key, b.min, b.max); n > 0 {
			*b.dst = n
		}
	}
	duration("ATTACH_UNBOUND_TTL", 10*time.Second, &c.AttachUnboundTTL)
	duration("ATTACH_GC_INTERVAL", time.Second, &c.AttachGCInterval)
	duration("ATTACH_DELETE_INTERVAL", time.Second, &c.AttachDeleteInterval)
	if v := strings.TrimSpace(getenv("ATTACH_MAX_PER_MESSAGE")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			errs = append(errs, fmt.Errorf("ATTACH_MAX_PER_MESSAGE: must be an integer between 1 and 100, got %q", v))
		} else {
			c.AttachMaxPerMessage = n
		}
	}
	if v := strings.TrimSpace(getenv("MAX_CONCURRENT_STREAMS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			errs = append(errs, fmt.Errorf("MAX_CONCURRENT_STREAMS: must be an integer between 1 and 1000, got %q", v))
		} else {
			c.MaxConcurrentStreams = n
		}
	}

	for _, n := range []struct {
		key string
		dst *int
	}{{"WEB_SEARCH_MAX_USES", &c.WebSearchMaxUses}, {"WEB_FETCH_MAX_USES", &c.WebFetchMaxUses}, {"PAUSE_TURN_MAX", &c.PauseTurnMax}} {
		if v := strings.TrimSpace(getenv(n.key)); v != "" {
			k, err := strconv.Atoi(v)
			if err != nil || k < 1 || k > 50 {
				errs = append(errs, fmt.Errorf("%s: must be an integer between 1 and 50, got %q", n.key, v))
			} else {
				*n.dst = k
			}
		}
	}

	for _, e := range strings.Split(getenv("ALLOWED_EMAILS"), ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			c.AllowedEmails = append(c.AllowedEmails, e)
		}
	}

	if v := strings.TrimSpace(getenv("SHUTDOWN_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT: invalid duration %q", v))
		} else {
			c.ShutdownTimeout = d
		}
	}

	if v := strings.TrimSpace(getenv("STREAM_STALE_AFTER")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 3*time.Second {
			errs = append(errs, fmt.Errorf("STREAM_STALE_AFTER: invalid duration %q (minimum 3s)", v))
		} else {
			c.StreamStaleAfter = d
		}
	}

	if v := strings.TrimSpace(getenv("SHUTDOWN_DELAY")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			errs = append(errs, fmt.Errorf("SHUTDOWN_DELAY: invalid duration %q", v))
		} else {
			c.ShutdownDelay = d
		}
	}

	// aliased reads key, falling back to the deprecated oldKey (new name wins).
	aliased := func(key, oldKey, def string) string {
		v, old := strings.TrimSpace(getenv(key)), strings.TrimSpace(getenv(oldKey))
		if old != "" {
			if v != "" {
				c.Deprecations = append(c.Deprecations, fmt.Sprintf("%s is deprecated and ignored because %s is set", oldKey, key))
			} else {
				c.Deprecations = append(c.Deprecations, fmt.Sprintf("%s is deprecated; use %s", oldKey, key))
				v = old
			}
		}
		if v == "" {
			return def
		}
		return v
	}
	c.AgentPlatformProject = aliased("AGENT_PLATFORM_PROJECT", "VERTEX_PROJECT", "")
	c.AgentPlatformLocation = aliased("AGENT_PLATFORM_LOCATION", "VERTEX_LOCATION", "global")
	c.AgentPlatformAPIKey = aliased("AGENT_PLATFORM_API_KEY", "VERTEX_API_KEY", "")
	c.AgentPlatformAuth = strings.ToLower(aliased("AGENT_PLATFORM_AUTH", "VERTEX_AUTH", "auto"))
	switch c.AgentPlatformAuth {
	case "auto", "apikey", "adc":
	default:
		errs = append(errs, fmt.Errorf("AGENT_PLATFORM_AUTH: must be auto, apikey or adc, got %q", c.AgentPlatformAuth))
	}

	// maxTokensSetting parses a max-token override: 0 (unset) or 1..max.
	// The cap is far above any model's output limit and keeps the value
	// within the int32 the Gemini API uses.
	const maxTokensLimit = 1_000_000
	maxTokensSetting := func(key string) int {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxTokensLimit {
			errs = append(errs, fmt.Errorf("%s: must be an integer between 0 and %d, got %q", key, maxTokensLimit, v))
			return 0
		}
		return n
	}
	c.AnthropicMaxTokens = maxTokensSetting("ANTHROPIC_MAX_TOKENS")
	c.GoogleMaxTokens = maxTokensSetting("GOOGLE_MAX_TOKENS")
	c.OpenAIMaxTokens = maxTokensSetting("OPENAI_MAX_TOKENS")

	if v := strings.TrimSpace(getenv("DEFAULT_MODEL")); v != "" {
		p, m, ok := strings.Cut(v, ":") // provider ids have no ':'; model ids may
		p, m = strings.TrimSpace(p), strings.TrimSpace(m)
		if !ok || p == "" || m == "" {
			errs = append(errs, fmt.Errorf("DEFAULT_MODEL: expected provider:model, got %q", v))
		} else {
			c.DefaultProvider, c.DefaultModel = p, m
		}
	}

	if v := strings.TrimSpace(getenv("TITLE_MODEL")); v != "" {
		p, m, ok := strings.Cut(v, ":")
		switch {
		case strings.EqualFold(v, "off"):
			c.TitleModel = "off"
		case !ok || strings.TrimSpace(p) == "" || strings.TrimSpace(m) == "":
			errs = append(errs, fmt.Errorf("TITLE_MODEL: expected provider:model or off, got %q", v))
		default:
			c.TitleModel = strings.TrimSpace(p) + ":" + strings.TrimSpace(m)
		}
	}

	if v := strings.TrimSpace(getenv("OPENAI_COMPAT_ENDPOINTS")); v != "" {
		eps, err := parseOpenAICompat(v, getenv)
		if err != nil {
			errs = append(errs, fmt.Errorf("OPENAI_COMPAT_ENDPOINTS: %w", err))
		}
		c.OpenAICompat = eps
	}

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if !c.shareStreamsSet {
		c.ShareMaxConcurrentStreams = max(1, min(c.ShareMaxConcurrentStreams, c.MaxConcurrentStreams-1))
	}
	return c, nil
}

// ParseBytes parses a byte size: a plain integer or one with a KiB, MiB or
// GiB suffix (KB/MB/GB are accepted as the same binary units).
func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	mult := int64(1)
	upper := strings.ToUpper(s)
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"KIB", 1 << 10}, {"MIB", 1 << 20}, {"GIB", 1 << 30}, {"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}, {"B", 1}} {
		if strings.HasSuffix(upper, u.suffix) {
			mult = u.mult
			s = strings.TrimSpace(s[:len(s)-len(u.suffix)])
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n > (1<<62)/mult {
		return 0, fmt.Errorf("invalid size")
	}
	return n * mult, nil
}

var endpointName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)

func parseOpenAICompat(raw string, getenv func(string) string) ([]OpenAICompatEndpoint, error) {
	var eps []OpenAICompatEndpoint
	if err := json.Unmarshal([]byte(raw), &eps); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	seen := map[string]bool{}
	for i := range eps {
		ep := &eps[i]
		ep.Name = strings.TrimSpace(ep.Name)
		if ep.Name == "" {
			return nil, fmt.Errorf("endpoint #%d: name is required", i)
		}
		// The name becomes part of the provider id ("openai-compat-<name>"),
		// which is stored in the database, sent in JSON and used in
		// DEFAULT_MODEL/TITLE_MODEL ("provider:model"), so keep it plain.
		if !endpointName.MatchString(ep.Name) {
			return nil, fmt.Errorf("endpoint #%d: name %q must be 1-40 letters, digits, '.', '_' or '-' (starting with a letter or digit)", i, ep.Name)
		}
		key := strings.ToLower(ep.Name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate endpoint name %q", ep.Name)
		}
		seen[key] = true
		// Errors never echo base_url: it might carry credentials.
		u, err := url.Parse(strings.TrimSpace(ep.BaseURL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("endpoint %q: invalid base_url (want http(s)://host[:port]/path)", ep.Name)
		}
		if u.User != nil {
			return nil, fmt.Errorf("endpoint %q: base_url must not contain credentials (user:password@); use api_key_env", ep.Name)
		}
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(ep.BaseURL, "#") {
			return nil, fmt.Errorf("endpoint %q: base_url must not contain a query or fragment", ep.Name)
		}
		if ep.APIKey == "" && ep.APIKeyEnv != "" {
			ep.APIKey = getenv(ep.APIKeyEnv)
		}
	}
	return eps, nil
}

// AttachmentsConfigured reports whether the S3 settings for attachments are
// all present.
func (c *Config) AttachmentsConfigured() bool {
	return c.S3Endpoint != "" && c.S3Bucket != "" && c.S3AccessKeyID != "" && c.S3SecretAccessKey != ""
}

// Validate checks cross-field invariants that must hold before serving.
func (c *Config) Validate() error {
	var errs []error
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if !c.AuthDisabled && len(c.AllowedEmails) == 0 {
		errs = append(errs, errors.New("ALLOWED_EMAILS must be set when auth is enabled (or set AUTH_DISABLED=true for local development)"))
	}
	if strings.TrimSpace(c.AuthHeader) == "" {
		errs = append(errs, errors.New("AUTH_HEADER must not be empty"))
	}
	if strings.TrimSpace(c.RouteHeader) == "" {
		errs = append(errs, errors.New("ROUTE_HEADER must not be empty"))
	}
	if c.RouteHeaderRequired && strings.EqualFold(c.RouteHeader, c.AuthHeader) {
		errs = append(errs, errors.New("ROUTE_HEADER must differ from AUTH_HEADER"))
	}
	// Share links (design 0, 9.3): in production the owner chain must
	// authenticate, the route marker must be required (every gateway rule
	// sets it) and the client IP must come from the trusted proxies only.
	if c.ShareDev && !c.AuthDisabled {
		errs = append(errs, errors.New("SHARE_DEV is for local development only and requires AUTH_DISABLED=true"))
	}
	if c.ShareLinks && !c.ShareDev {
		if c.AuthDisabled {
			errs = append(errs, errors.New("SHARE_LINKS=true requires AUTH_DISABLED=false (or SHARE_DEV=true for local development)"))
		}
		if !c.RouteHeaderRequired {
			errs = append(errs, errors.New("SHARE_LINKS=true requires ROUTE_HEADER_REQUIRED=true (every gateway rule must set the route marker)"))
		}
		if len(c.TrustedProxies) == 0 {
			errs = append(errs, errors.New("SHARE_LINKS=true requires TRUSTED_PROXIES (the gateway's addresses)"))
		}
	}
	if c.ShareLinks {
		if c.ShareMaxConcurrentStreams < 1 || c.ShareMaxConcurrentStreams > c.MaxConcurrentStreams-1 {
			errs = append(errs, fmt.Errorf("SHARE_MAX_CONCURRENT_STREAMS must be between 1 and MAX_CONCURRENT_STREAMS-1 (%d)", c.MaxConcurrentStreams-1))
		}
		if c.ShareAttachQuotaBytes > c.AttachQuotaBytes {
			errs = append(errs, errors.New("SHARE_ATTACH_QUOTA_BYTES must not exceed ATTACH_QUOTA_BYTES"))
		}
		if c.ShareConversationMaxBytes > c.ConversationMaxBytes {
			errs = append(errs, errors.New("SHARE_CONVERSATION_MAX_BYTES must not exceed CONVERSATION_MAX_BYTES"))
		}
	}
	if len(c.AppGoogleClientIDs) > 0 && !c.ShareLinks {
		errs = append(errs, errors.New("APP_GOOGLE_CLIENT_IDS requires SHARE_LINKS=true (app users are share links)"))
	}
	return errors.Join(errs...)
}
