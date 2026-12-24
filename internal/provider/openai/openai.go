// Package openai provides the official OpenAI Responses API. It is separate
// from openaicompat, whose endpoint and message formats are unchanged.
package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdk "github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"

	"ai-chat/internal/provider"
)

const baseURL = "https://api.openai.com/v1/"

// Options configures the OpenAI provider. BaseURL and HTTPClient are intended
// for deterministic tests; server configuration always uses the official API.
type Options struct {
	APIKey           string
	MaxTokens        int
	WebSearchMaxUses int
	BaseURL          string
	HTTPClient       *http.Client
}

type Provider struct {
	apiKey, baseURL         string
	client                  *http.Client
	sdk                     sdk.Client
	maxTokens, webSearchMax int
	models                  *provider.ModelCache
}

// A curated Responses catalog is intersected with the account's /models
// listing. Do not treat arbitrary model IDs as compatible with chat/tools.
var supportedModels = []provider.Model{
	{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra"},
	{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol"},
	{ID: "gpt-6.1-terra", Name: "GPT-6.1 Terra"},
	{ID: "gpt-6-luna", Name: "GPT-6 Luna"},
	{ID: "gpt-6.2-astra", Name: "GPT-6.2 Astra"},
	{ID: "gpt-6-astra", Name: "GPT-6 Astra"},
	{ID: "gpt-5.2", Name: "GPT-5.2"},
}

func New(o Options) *Provider {
	base := baseURL
	if o.BaseURL != "" {
		base = strings.TrimRight(o.BaseURL, "/") + "/"
	}
	client := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 5 * time.Minute, IdleConnTimeout: 90 * time.Second,
		ForceAttemptHTTP2: true,
	}}
	if o.HTTPClient != nil {
		copy := *o.HTTPClient
		client = &copy
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p := &Provider{apiKey: o.APIKey, baseURL: base, client: client, maxTokens: o.MaxTokens, webSearchMax: o.WebSearchMaxUses}
	opts := []option.RequestOption{option.WithAPIKey(o.APIKey), option.WithBaseURL(base), option.WithMaxRetries(0), option.WithHTTPClient(activityClient{client})}
	if o.BaseURL != "" {
		opts = append(opts, option.WithUnsafeAllowHTTP())
	}
	p.sdk = sdk.NewClient(opts...)
	p.models = provider.NewModelCache(p.ID(), supportedModels, p.listModels)
	return p
}

type activityClient struct{ client *http.Client }

func (c activityClient) Do(r *http.Request) (*http.Response, error) {
	resp, err := c.client.Do(r)
	if err == nil {
		provider.WrapActivity(r, resp)
	}
	return resp, err
}
func (p *Provider) ID() string                       { return "openai" }
func (p *Provider) Name() string                     { return "OpenAI" }
func (p *Provider) RecommendedModel() string         { return supportedModels[0].ID }
func (p *Provider) Models() []provider.Model         { return p.models.Models() }
func (p *Provider) ModelCache() *provider.ModelCache { return p.models }

func (p *Provider) listModels(ctx context.Context) ([]provider.Model, error) {
	resp, err := p.request(ctx, http.MethodGet, "models", nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var result struct{ Data []struct{ ID string } }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&result); err != nil {
		return nil, p.failure(0, "invalid model listing")
	}
	available := map[string]bool{}
	for _, m := range result.Data {
		available[m.ID] = true
	}
	var out []provider.Model
	for _, m := range supportedModels {
		if available[m.ID] {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, p.failure(0, "no supported models are available")
	}
	return out, nil
}

// Capabilities use an explicit list, not a prefix guessed from /models:
// the API also lists audio-output, embedding and fine-tuned model IDs.
func (p *Provider) Caps(model string) provider.Capabilities {
	c := provider.Capabilities{Efforts: []string{}}
	known := false
	for _, m := range supportedModels {
		if m.ID == model {
			known = true
			break
		}
	}
	if !known {
		return c
	}
	c.Images, c.PDF, c.ClientTools = true, true, true
	if strings.HasPrefix(model, "gpt-6") {
		c.WebSearch, c.CodeExecution = true, true
	}
	c.Attach = provider.AttachCaps{Text: true, ContainerFiles: c.CodeExecution}
	c.MaxMediaBlocks = 20
	c.ThinkingDisplay = true
	c.Efforts = []string{provider.EffortLow, provider.EffortMedium, provider.EffortHigh, provider.EffortMax}
	if model == "gpt-6.3-astra" {
		c.Audio, c.Video = true, true
		c.MaxAudioBytes, c.MaxVideoBytes = 100<<20, 512_000_000
	}
	return c
}
func (p *Provider) failure(status int, message string) error {
	kind := provider.KindProvider
	switch status {
	case 401, 403:
		kind = provider.KindAuth
	case 429:
		kind = provider.KindRateLimit
	case 408, 504:
		kind = provider.KindTimeout
	case 413:
		kind = provider.KindContextTooLong
	case 503:
		kind = provider.KindOverloaded
	}
	if provider.IsContextTooLong(message) {
		kind = provider.KindContextTooLong
		message = provider.ContextTooLongDetail
	}
	return provider.NewError(kind, p.Name(), status, provider.Truncate(provider.Redact(message, p.apiKey), 300))
}

// request is used for streamed file transfers. Only fixed relative API routes
// and validated file identifiers are accepted; redirects are always rejected.
func (p *Provider) request(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	u, err := url.JoinPath(p.baseURL, path)
	if err != nil {
		return nil, p.failure(0, "invalid API route")
	}
	r, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, p.failure(0, "cannot build request")
	}
	r.Header.Set("Authorization", "Bearer "+p.apiKey)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	resp, err := p.client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, p.failure(0, "request to OpenAI failed")
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		// Do not echo raw error bodies, which may contain input or credentials.
		var e struct{ Error struct{ Code string } }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&e)
		msg := fmt.Sprintf("API request failed (%d)", resp.StatusCode)
		if e.Error.Code == "context_length_exceeded" {
			msg = provider.ContextTooLongDetail
		}
		return nil, p.failure(resp.StatusCode, msg)
	}
	resp.Body = provider.ActivityBody(ctx, resp.Body)
	return resp, nil
}

func (p *Provider) streamError(err error) error {
	var apiErr *sdk.Error
	if errors.As(err, &apiErr) {
		msg := fmt.Sprintf("API request failed (%d)", apiErr.StatusCode)
		switch {
		case apiErr.Code == "context_length_exceeded":
			msg = provider.ContextTooLongDetail
		case strings.Contains(apiErr.Code, "audio") || strings.Contains(apiErr.Code, "video") || strings.Contains(apiErr.Code, "file"):
			return provider.NewError(provider.KindAttachment, p.Name(), apiErr.StatusCode, "attachment rejected by OpenAI; check the file format and limits, or split the clip")
		}
		return p.failure(apiErr.StatusCode, msg)
	}
	return p.failure(0, "response stream failed")
}

var _ provider.Provider = (*Provider)(nil)
var _ provider.CapsProvider = (*Provider)(nil)
