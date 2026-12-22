// Package anthropic is the Claude provider, built on the official
// github.com/anthropics/anthropic-sdk-go SDK (streaming Messages API).
package anthropic

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"ai-chat/internal/provider"
)

// Recommended is the default model for new chats.
const Recommended = "claude-opus-5-6"

// StaticModels is the fallback list used until (or whenever) the Models API
// cannot be reached.
var StaticModels = []provider.Model{
	{ID: "claude-opus-5-6", Name: "Claude Opus 5.6"},
	{ID: "claude-sonnet-5-6", Name: "Claude Sonnet 5.6"},
	{ID: "claude-opus-5-5", Name: "Claude Opus 5.5"},
	{ID: "claude-sonnet-5-5", Name: "Claude Sonnet 5.5"},
	{ID: "claude-haiku-5-5", Name: "Claude Haiku 5.5"},
	{ID: "claude-fable-5-2", Name: "Claude Fable 5.2"},
	{ID: "claude-fable-5-1", Name: "Claude Fable 5.1"},
}

const (
	// defaultMaxTokens applies when neither the request nor the config sets
	// max_tokens. Streaming has no HTTP timeout concern, so give the model
	// room (thinking also counts against it); it is clamped to the model's
	// own limit when the Models API reports one.
	defaultMaxTokens = 64000
	// unknownMaxTokens is used for models that are neither in the static
	// list nor reported by the Models API.
	unknownMaxTokens = 16000
)

// Options configures the provider.
type Options struct {
	APIKey string
	// MaxTokens overrides the per-model default max_tokens (0 = default).
	MaxTokens int
	// BaseURL overrides the API endpoint (tests, proxies). Empty uses the
	// SDK default, which honours ANTHROPIC_BASE_URL.
	BaseURL string
	// MaxRetries overrides the retry count for 408/409/429/5xx and
	// connection errors before the stream starts (nil = 2).
	MaxRetries *int
	// MaxRetryAfter caps how long a server-sent Retry-After is honoured
	// (0 = 10s). The SDK otherwise waits for whatever the server asks.
	MaxRetryAfter time.Duration
	// HTTPClient overrides the HTTP client (tests).
	HTTPClient *http.Client
	// WebSearchMaxUses / WebFetchMaxUses cap the searches / fetches of one
	// answer (all pause_turn continuations together; 0 = defaults).
	WebSearchMaxUses, WebFetchMaxUses int
	// PauseTurnMax caps the pause_turn continuations of one answer (0 =
	// DefaultPauseTurnMax); past it the answer ends as pause_limit.
	PauseTurnMax int
}

// Provider implements provider.Provider.
type Provider struct {
	client    sdk.Client
	apiKey    string
	maxTokens int
	models    *provider.ModelCache

	mu     sync.Mutex
	limits map[string]int64                 // model id -> max_tokens limit from the Models API
	caps   map[string]provider.Capabilities // model id -> capabilities from the Models API
	// noParams: models that rejected thinking/effort, until the time.
	noParams map[string]time.Time
	// toolFallbacks: tool variants a model rejected (an hour).
	toolFallbacks map[string]toolFallback

	searchMax, fetchMax, pauseMax int
}

// New returns an Anthropic provider. It does no network I/O.
func New(o Options) *Provider {
	retries := 2
	if o.MaxRetries != nil {
		retries = *o.MaxRetries
	}
	maxWait := o.MaxRetryAfter
	if maxWait <= 0 {
		maxWait = 10 * time.Second
	}
	opts := []option.RequestOption{
		option.WithAPIKey(o.APIKey),
		option.WithMaxRetries(retries),
		option.WithMiddleware(capRetryAfter(maxWait), noteActivity, limitEvents),
	}
	if o.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(o.BaseURL))
	}
	hc := o.HTTPClient
	if hc == nil {
		// Never follow redirects: requests only go to the SDK's base URL.
		hc = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	opts = append(opts, option.WithHTTPClient(hc))
	p := &Provider{
		client:    sdk.NewClient(opts...),
		apiKey:    o.APIKey,
		maxTokens: o.MaxTokens,
		limits:    map[string]int64{},
		caps:      map[string]provider.Capabilities{},
		noParams:  map[string]time.Time{},

		toolFallbacks: map[string]toolFallback{},
		searchMax:     cmp.Or(o.WebSearchMaxUses, DefaultWebSearchMaxUses),
		fetchMax:      cmp.Or(o.WebFetchMaxUses, DefaultWebFetchMaxUses),
		pauseMax:      cmp.Or(o.PauseTurnMax, DefaultPauseTurnMax),
	}
	p.models = provider.NewModelCache("anthropic", StaticModels, p.listModels)
	return p
}

func (p *Provider) ID() string               { return "anthropic" }
func (p *Provider) Name() string             { return "Anthropic" }
func (p *Provider) RecommendedModel() string { return Recommended }

// Models returns the cached Models API listing, or the static list.
func (p *Provider) Models() []provider.Model { return p.models.Models() }

// ModelCache exposes the cache (tuning and synchronous refresh).
func (p *Provider) ModelCache() *provider.ModelCache { return p.models }

func (p *Provider) listModels(ctx context.Context) ([]provider.Model, error) {
	var out, deprecated []provider.Model
	limits := map[string]int64{}
	caps := map[string]provider.Capabilities{}
	iter := p.client.Models.ListAutoPaging(ctx, sdk.ModelListParams{Limit: sdk.Int(100)})
	for iter.Next() {
		m := iter.Current()
		// The default listing has active and deprecated models (retired ones
		// only on request). Deprecated models stay selectable (existing chats
		// may use them) but are listed last.
		if m.ID == "" || m.Lifecycle == "retired" {
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = m.ID
		}
		if m.Lifecycle == "deprecated" {
			deprecated = append(deprecated, provider.Model{ID: m.ID, Name: name})
		} else {
			out = append(out, provider.Model{ID: m.ID, Name: name})
		}
		if m.MaxTokens > 0 {
			limits[m.ID] = m.MaxTokens
		}
		if m.JSON.Capabilities.Valid() {
			caps[m.ID] = capsFromInfo(m.ID, m.Capabilities)
		}
	}
	if err := iter.Err(); err != nil {
		return nil, p.userError(ctx, err)
	}
	out = append(currentFirst(out), deprecated...)
	p.mu.Lock()
	p.limits, p.caps = limits, caps
	p.mu.Unlock()
	return out, nil
}

// MaxTokensFor returns the max_tokens sent for model when the request does
// not set one.
func (p *Provider) MaxTokensFor(model string, requested int) int64 {
	n := int64(requested)
	if n <= 0 {
		n = int64(p.maxTokens)
	}
	p.mu.Lock()
	limit := p.limits[model]
	p.mu.Unlock()
	if n <= 0 {
		switch {
		case isStatic(model):
			n = defaultMaxTokens
		case limit > 0:
			n = min(defaultMaxTokens, limit)
		default:
			n = unknownMaxTokens
		}
	}
	if limit > 0 && n > limit {
		n = limit
	}
	return n
}

// currentFirst orders the current-generation models (StaticModels order)
// first, then the rest in API order (newest first).
func currentFirst(ms []provider.Model) []provider.Model {
	out := make([]provider.Model, 0, len(ms))
	for _, s := range StaticModels {
		for _, m := range ms {
			if m.ID == s.ID {
				out = append(out, m)
			}
		}
	}
	for _, m := range ms {
		if !isStatic(m.ID) {
			out = append(out, m)
		}
	}
	return out
}

// capRetryAfter bounds the Retry-After / Retry-After-Ms headers the SDK's
// retry loop obeys, so a 429/529 cannot park a turn for minutes (worst case
// per turn: (retries+1) attempts plus retries*max waits).
func capRetryAfter(max time.Duration) option.Middleware {
	return func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		res, err := next(req)
		if res == nil {
			return res, err
		}
		if v := res.Header.Get("Retry-After-Ms"); v != "" {
			if ms, perr := strconv.ParseFloat(v, 64); perr != nil || time.Duration(ms*float64(time.Millisecond)) > max {
				res.Header.Set("Retry-After-Ms", strconv.FormatInt(max.Milliseconds(), 10))
			}
		}
		if v := res.Header.Get("Retry-After"); v != "" {
			d := time.Duration(-1)
			if secs, perr := strconv.ParseFloat(v, 64); perr == nil {
				d = time.Duration(secs * float64(time.Second))
			} else if t, perr := http.ParseTime(v); perr == nil {
				d = time.Until(t)
			}
			if d < 0 || d > max {
				res.Header.Set("Retry-After", strconv.Itoa(int(max/time.Second)))
			}
		}
		return res, err
	}
}

func isStatic(model string) bool {
	for _, m := range StaticModels {
		if m.ID == model {
			return true
		}
	}
	return false
}

// OutputLimit is a model's output token cap: from the Models API, else
// the default for the current models (0 = unknown).
func (p *Provider) OutputLimit(model string) int64 {
	p.mu.Lock()
	limit := p.limits[model]
	p.mu.Unlock()
	switch {
	case limit > 0:
		return limit
	case isStatic(model):
		return defaultMaxTokens
	}
	return 0
}

// limitEvents caps the size of one SSE event before the SDK buffers and
// decodes it (its own scanner allows 32 MiB).
func limitEvents(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	res, err := next(req)
	if res != nil && res.Body != nil && strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		res.Body = provider.LimitEvents(res.Body, provider.AnthropicEventLimit)
	}
	return res, err
}

// noteActivity reports every chunk of a response body as upstream activity
// (the SDK drops the "ping" keep-alives Anthropic sends while a model
// thinks, so the adapter never sees them).
func noteActivity(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	res, err := next(req)
	provider.WrapActivity(req, res)
	return res, err
}

var (
	_ provider.Recommender   = (*Provider)(nil)
	_ provider.CapsProvider  = (*Provider)(nil)
	_ provider.FileDeleter   = (*Provider)(nil)
	_ provider.InputCounter  = (*Provider)(nil)
	_ provider.OutputLimiter = (*Provider)(nil)
)
