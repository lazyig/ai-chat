package google

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// userError maps genai errors to short user-facing *provider.Error values
// without secrets.
func (p *Provider) userError(ctx context.Context, err error) error {
	var apierr genai.APIError
	var tooLarge *provider.ErrEventTooLarge
	if errors.As(err, &tooLarge) {
		return provider.NewError(provider.KindProvider, p.name, 0, tooLarge.Error())
	}
	if !errors.As(err, &apierr) {
		if errors.Is(err, context.DeadlineExceeded) {
			return provider.NewError(provider.KindTimeout, p.name, 0, "request timed out")
		}
		return provider.NewError(provider.KindProvider, p.name, 0, "request failed: "+provider.Truncate(p.redact(err.Error()), 300))
	}
	// Redact the full text before truncating, so a key crossing the cut
	// cannot leak its prefix.
	msg := provider.Truncate(p.redact(apierr.Message), 300)
	slog.WarnContext(ctx, "google api error", "provider", p.id, "code", apierr.Code, "status", apierr.Status, "message", msg)
	detail := ""
	if msg != "" {
		detail = ": " + msg
	}
	code := apierr.Code
	e := func(kind, text string) error { return provider.NewError(kind, p.name, code, text) }
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "api keys are not supported by this api"):
		// Express mode: the key is valid, but this endpoint (e.g. the model
		// listing) needs OAuth/ADC.
		return e(provider.KindAuth, "this request is not available with an API key (express mode); use ADC for it")
	case code == http.StatusUnauthorized || apierr.Status == "UNAUTHENTICATED" ||
		strings.Contains(lower, "api key not valid") || strings.Contains(lower, "api_key_invalid"):
		return e(provider.KindAuth, fmt.Sprintf("invalid credentials (%d); %s", code, p.authHint))
	case code == http.StatusForbidden || apierr.Status == "PERMISSION_DENIED":
		return e(provider.KindAuth, "permission denied (403)"+detail)
	case code == http.StatusTooManyRequests || apierr.Status == "RESOURCE_EXHAUSTED":
		return e(provider.KindRateLimit, "rate limit or quota exceeded (429); wait a moment and try again")
	case provider.IsContextTooLong(msg):
		return e(provider.KindContextTooLong, provider.ContextTooLongDetail)
	case code == http.StatusNotFound || apierr.Status == "NOT_FOUND":
		return e(provider.KindProvider, "model not found (404)"+detail)
	case code == http.StatusServiceUnavailable || apierr.Status == "UNAVAILABLE":
		return e(provider.KindOverloaded, "the model is overloaded or unavailable (503); try again shortly")
	case code == http.StatusGatewayTimeout || apierr.Status == "DEADLINE_EXCEEDED":
		return e(provider.KindTimeout, "the request timed out upstream; try again")
	case code >= 500:
		return e(provider.KindProvider, fmt.Sprintf("server error (%d); try again", code))
	case code == http.StatusBadRequest:
		return e(provider.KindProvider, "invalid request"+detail)
	default:
		return e(provider.KindProvider, fmt.Sprintf("error %d%s", code, detail))
	}
}

func (p *Provider) redact(s string) string { return provider.Redact(s, p.secret) }
