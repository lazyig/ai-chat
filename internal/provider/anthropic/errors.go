package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	sdk "github.com/anthropics/anthropic-sdk-go"

	"ai-chat/internal/provider"
)

// stopReasonError turns stop reasons that mean "no proper answer" into errors.
func stopReasonError(stop string) error {
	switch sdk.StopReason(stop) {
	case sdk.StopReasonRefusal:
		return provider.NewError(provider.KindProvider, "", 0, "Claude declined to continue this request (refusal)")
	case sdk.StopReasonModelContextWindowExceeded:
		return provider.NewError(provider.KindContextTooLong, "Anthropic", 0, provider.ContextTooLongDetail)
	}
	return nil
}

// userError maps SDK errors to short user-facing *provider.Error values. It
// never includes the API key (the SDK sends it in a header; the redaction is
// a safety net).
func (p *Provider) userError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	const name = "Anthropic"
	var apierr *sdk.Error
	var tooLarge *provider.ErrEventTooLarge
	if errors.As(err, &tooLarge) {
		return provider.NewError(provider.KindProvider, name, 0, tooLarge.Error())
	}
	if !errors.As(err, &apierr) {
		if errors.Is(err, context.DeadlineExceeded) {
			return provider.NewError(provider.KindTimeout, name, 0, "request timed out")
		}
		return provider.NewError(provider.KindProvider, name, 0, "request failed: "+provider.Truncate(p.redact(err.Error()), 300))
	}
	// Redact the full text before truncating, so a key crossing the cut
	// cannot leak its prefix.
	typ, msg := string(apierr.Type()), provider.Truncate(p.redact(apiMessage(apierr.RawJSON())), 300)
	status := apierr.StatusCode
	slog.WarnContext(ctx, "anthropic api error", "status", status, "type", typ, "request_id", apierr.RequestID, "message", msg)
	detail := ""
	if msg != "" {
		detail = ": " + msg
	}
	e := func(kind, text string) error { return provider.NewError(kind, name, status, text) }
	switch {
	case status == http.StatusUnauthorized || typ == "authentication_error":
		return e(provider.KindAuth, "invalid API key (401); check ANTHROPIC_API_KEY")
	case status == http.StatusForbidden || typ == "permission_error":
		return e(provider.KindAuth, "permission denied (403)"+detail)
	case status == http.StatusTooManyRequests || typ == "rate_limit_error":
		return e(provider.KindRateLimit, "rate limit exceeded (429); wait a moment and try again")
	case status == 529 || typ == "overloaded_error":
		return e(provider.KindOverloaded, "the API is overloaded (529); try again shortly or pick another model")
	case typ == "billing_error" || status == http.StatusPaymentRequired:
		return e(provider.KindProvider, "billing problem"+detail)
	case provider.IsContextTooLong(msg):
		return e(provider.KindContextTooLong, provider.ContextTooLongDetail)
	case status == http.StatusNotFound || typ == "not_found_error":
		return e(provider.KindProvider, "not found (404)"+detail)
	case status == http.StatusRequestEntityTooLarge:
		return e(provider.KindContextTooLong, "request too large (413)")
	case typ == "timeout_error" || status == http.StatusGatewayTimeout:
		return e(provider.KindTimeout, "the request timed out upstream; try again")
	case status >= 500 || typ == "api_error":
		return e(provider.KindProvider, fmt.Sprintf("server error (%d); try again", status))
	case status == http.StatusBadRequest || typ == "invalid_request_error":
		return e(provider.KindProvider, "invalid request"+detail)
	default:
		return e(provider.KindProvider, fmt.Sprintf("error %d%s", status, detail))
	}
}

// apiMessage extracts error.message from {"type":"error","error":{...}}.
func apiMessage(raw string) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(raw), &body) == nil && body.Error.Message != "" {
		return body.Error.Message
	}
	return ""
}

func (p *Provider) redact(s string) string { return provider.Redact(s, p.apiKey) }

// logErr is an upstream error safe for logs: the SDK's Error() carries the
// request URL and the whole response body.
func (p *Provider) logErr(err error) string { return provider.Truncate(p.redact(err.Error()), 300) }
