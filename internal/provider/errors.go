package provider

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Error kinds, shared with the SSE "error" event's "kind" field. The API
// layer adds its own kinds (lease_lost, timeout, output_too_large, ...) for
// failures that do not come from a provider.
const (
	KindContextTooLong = "context_too_long" // the conversation exceeds the model's context window
	KindAuth           = "auth"             // invalid credentials / permission denied
	KindRateLimit      = "rate_limit"       // 429, quota
	KindOverloaded     = "overloaded"       // 503/529, high demand
	KindTimeout        = "timeout"          // upstream timed out
	KindProvider       = "provider"         // any other provider failure
	KindUnsupported    = "unsupported"      // a requested feature is not supported by the model (fallback decisions)
	KindAttachment     = "attachment"       // an attachment was rejected, is too large or expired
)

// Error is a user-facing provider failure. Error() is the message shown to
// the user: "<Provider>: <Detail>". It never contains secrets (adapters
// Redact before building it).
type Error struct {
	Kind     string // one of the Kind* constants
	Provider string // display prefix, e.g. "Anthropic" or the endpoint name
	Status   int    // HTTP status when known, else 0
	Detail   string
}

func (e *Error) Error() string {
	if e.Provider == "" {
		return e.Detail
	}
	return e.Provider + ": " + e.Detail
}

// NewError builds an *Error. An empty kind means KindProvider.
func NewError(kind, prov string, status int, detail string) *Error {
	if kind == "" {
		kind = KindProvider
	}
	return &Error{Kind: kind, Provider: prov, Status: status, Detail: detail}
}

// KindOf returns the kind of a provider error: the *Error's Kind, timeout
// for deadline errors, else KindProvider.
func KindOf(err error) string {
	var pe *Error
	if errors.As(err, &pe) && pe.Kind != "" {
		return pe.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindProvider
}

// ContextTooLongDetail is the shared user-facing text for KindContextTooLong.
const ContextTooLongDetail = "the conversation is too long for this model's context window; start a new chat or shorten it"

// Truncate cuts s to at most n runes, adding "…" when it was cut. It does
// not copy s (error texts may embed huge payloads).
func Truncate(s string, n int) string {
	count := 0
	for i := range s {
		if count == n {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

// Clip cuts s to at most n bytes on a rune boundary, adding "…" when it was
// cut. Unlike Truncate, which counts runes, n is a byte count.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// Redact replaces every non-empty secret in s with "[redacted]". Redact
// before Truncate, so a secret crossing the cut cannot leak its prefix. A
// very short secret may match unrelated text, which only over-redacts.
//
// It also strips query strings from URLs (signatures, tokens, keys).
func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return StripURLQuery(s)
}

var urlQuery = regexp.MustCompile(`(?i)(\bhttps?://[^\s"'<>?#]*)\?[^\s"'<>]*`)

// StripURLQuery removes the query (and fragment) of every http(s) URL in s.
func StripURLQuery(s string) string {
	if !strings.Contains(s, "?") {
		return s
	}
	return urlQuery.ReplaceAllString(s, "$1")
}

// IsContextTooLong reports whether an upstream error message says the
// prompt exceeds the model's context window (Anthropic, Gemini and the
// usual OpenAI-compatible servers).
func IsContextTooLong(msg string) bool {
	m := strings.ToLower(msg)
	for _, p := range []string{
		"prompt is too long",
		"context window",
		"context length",
		"context size",
		"maximum context",
		"exceeds the available context",
		"exceeds the maximum number of tokens",
		"input token count",
	} {
		if strings.Contains(m, p) {
			return true
		}
	}
	return strings.Contains(m, "too long") && strings.Contains(m, "token")
}
