// Package google provides Gemini models through google.golang.org/genai,
// either via the Gemini API (Google AI Studio, API key) or Gemini Enterprise
// Agent Platform (formerly Vertex AI; the SDK still calls this backend
// genai.BackendVertexAI and the endpoints are unchanged). Agent Platform
// authenticates with Application Default Credentials (project/location) or
// with an API key ("express mode"). All registrations share this code; only
// the client configuration differs.
package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"cloud.google.com/go/auth/httptransport"
	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// Recommended is the default model for new chats when the live listing is
// not available; with a listing, the newest stable "gemini-X-flash" wins.
const Recommended = "gemini-3.8-flash"

// StaticModels is the fallback list used until (or whenever) the model
// listing cannot be fetched (sorted like the live list). IDs from the genai
// SDK's model enum (v1.75), checked against the live Gemini API listing.
var StaticModels = []provider.Model{
	{ID: "gemini-4-argon", Name: "Gemini 4 Argon"},
	{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash"},
	{ID: "gemini-3.5-flash-lite", Name: "Gemini 3.5 Flash Lite"},
	{ID: "gemini-3.1-pro-preview", Name: "Gemini 3.1 Pro Preview"},
}

// AgentPlatformStaticModels is the Agent Platform list for express mode,
// where the publisher model listing is not available (it answers 401 "API
// keys are not supported by this API"), and the ADC fallback. Model
// availability differs from AI Studio: each entry answered a live
// generateContent probe in express mode on 2026-10-20; gemini-4-argon and
// gemini-3-pro-preview returned 404, the flash-lite 3.1/2.5 models were
// inconsistent across the regions express mode routes to, and
// gemini-3.7-flash intermittently stalled for over a minute, so they are left
// out. `make test-live` re-checks every entry.
var AgentPlatformStaticModels = []provider.Model{
	{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash"},
	{ID: "gemini-3.5-flash", Name: "Gemini 3.5 Flash"},
	{ID: "gemini-3.5-flash-lite", Name: "Gemini 3.5 Flash Lite"},
	{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro"},
	{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash"},
	{ID: "gemini-3.1-pro-preview", Name: "Gemini 3.1 Pro Preview"},
}

// Options configures the provider.
type Options struct {
	// MaxTokens sets maxOutputTokens (0 = model default).
	MaxTokens int
	// BaseURL overrides the API endpoint (tests, proxies). Empty uses the
	// SDK default, which honours GOOGLE_GEMINI_BASE_URL / GOOGLE_VERTEX_BASE_URL.
	BaseURL string
	// HTTPClient overrides the HTTP client. For Agent Platform ADC it must handle
	// auth; setting it skips ADC lookup.
	HTTPClient *http.Client
	// Credentials overrides ADC discovery for Agent Platform ADC mode (tests).
	Credentials *auth.Credentials
	// Retry overrides DefaultRetry (tests).
	Retry *genai.HTTPRetryOptions
}

// DefaultRetry: the genai SDK makes a single attempt unless asked. Gemini
// regularly answers 503 UNAVAILABLE ("high demand") and 429, so retry up to
// 3 attempts with exponential backoff (1s, 2s + jitter, at most 8s each) on
// 408/429/5xx and connection errors. The SDK retries only the HTTP request
// itself, i.e. before the response body (the first chunk) is read, so
// streamed text is never duplicated.
var DefaultRetry = genai.HTTPRetryOptions{
	Attempts:     genai.Ptr[int32](3),
	InitialDelay: genai.Ptr(1.0),
	MaxDelay:     genai.Ptr(8.0),
}

// Provider implements provider.Provider.
type Provider struct {
	id, name  string
	fullName  string
	authHint  string // what to check on auth errors
	client    *genai.Client
	secret    string // API key (redacted from messages), may be empty
	maxTokens int
	models    *provider.ModelCache
	vertex    bool // Agent Platform: no Files API, attachments inline

	mu sync.Mutex
	// noCode: models that rejected the code execution tool, until the time.
	noCode map[string]time.Time
}

// AIStudioAPIVersion pins the Gemini API (AI Studio) endpoint version. genai
// 1.78+ switched the BackendGeminiAPI default from v1beta to v1 (also
// selectable with GOOGLE_GENAI_API_VERSION), and v1 rejects v1beta-only
// features and models that are not on v1 yet. This provider sends code
// execution, grounding, Files API uploads and thinking config, none of which
// has been checked on v1, so keep v1beta until a live run (make test-live)
// passes on v1.
const AIStudioAPIVersion = "v1beta"

// NewAIStudio returns the "google-aistudio" provider (Gemini API backend).
func NewAIStudio(ctx context.Context, apiKey string, o Options) (*Provider, error) {
	if apiKey == "" {
		return nil, errors.New("GEMINI_API_KEY is empty")
	}
	cc := &genai.ClientConfig{Backend: genai.BackendGeminiAPI, APIKey: apiKey, HTTPClient: limitedClient(o.HTTPClient)}
	cc.HTTPOptions.BaseURL = o.BaseURL
	cc.HTTPOptions.APIVersion = AIStudioAPIVersion
	p, err := newProvider(ctx, "google-aistudio", "Google AI Studio", "Google AI Studio (Gemini API)", "check GEMINI_API_KEY", cc, apiKey, o)
	if err != nil {
		return nil, err
	}
	p.models = provider.NewModelCache(p.id, StaticModels, p.listModels)
	return p, nil
}

// Agent Platform provider identity.
const (
	AgentPlatformID       = "google-agent-platform"
	agentPlatformName     = "Agent Platform"
	agentPlatformFullName = "Gemini Enterprise Agent Platform (formerly Vertex AI)"
)

// NewAgentPlatform returns the "google-agent-platform" provider authenticated with
// Application Default Credentials (GOOGLE_APPLICATION_CREDENTIALS, gcloud
// application-default login, or the metadata server) unless o.Credentials or
// o.HTTPClient is set. A missing credential is reported as an error.
// Requests go to projects/{project}/locations/{location}/publishers/google/...
func NewAgentPlatform(ctx context.Context, project, location string, o Options) (*Provider, error) {
	if project == "" {
		return nil, errors.New("AGENT_PLATFORM_PROJECT is empty")
	}
	if location == "" {
		location = "global"
	}
	hc := o.HTTPClient
	if hc == nil {
		// Build the authenticated client here (as genai would) so its
		// transport can be wrapped with the event size limit.
		var err error
		if hc, err = adcClient(ctx, o.Credentials); err != nil {
			return nil, err
		}
	}
	cc := &genai.ClientConfig{Backend: genai.BackendVertexAI, Project: project, Location: location,
		HTTPClient: limitedClient(hc)}
	cc.HTTPOptions.BaseURL = o.BaseURL
	p, err := newProvider(ctx, AgentPlatformID, agentPlatformName, agentPlatformFullName,
		"check the Agent Platform credentials (ADC / GOOGLE_APPLICATION_CREDENTIALS)", cc, "", o)
	if err != nil {
		return nil, err
	}
	p.vertex = true
	p.models = provider.NewModelCache(p.id, AgentPlatformStaticModels, p.listModels)
	return p, nil
}

// NewAgentPlatformExpress returns the "google-agent-platform" provider in
// express mode, authenticated with an API key. Per the genai SDK (v1.75): with the
// Vertex backend, an API key and no project/location, requests go to
// https://aiplatform.googleapis.com/v1beta1/publishers/google/models/...
// with the key in the x-goog-api-key header, and ADC is not consulted. The
// key's project is implied, so project/location are deliberately not sent.
func NewAgentPlatformExpress(ctx context.Context, apiKey string, o Options) (*Provider, error) {
	if apiKey == "" {
		return nil, errors.New("AGENT_PLATFORM_API_KEY is empty")
	}
	cc := &genai.ClientConfig{Backend: genai.BackendVertexAI, APIKey: apiKey, HTTPClient: limitedClient(o.HTTPClient)}
	cc.HTTPOptions.BaseURL = o.BaseURL
	p, err := newProvider(ctx, AgentPlatformID, agentPlatformName, agentPlatformFullName, "check AGENT_PLATFORM_API_KEY", cc, apiKey, o)
	if err != nil {
		return nil, err
	}
	p.vertex = true
	// The listing always fails with an API key; serve the verified list
	// without calling it.
	p.models = provider.NewModelCache(p.id, AgentPlatformStaticModels, func(context.Context) ([]provider.Model, error) {
		return append([]provider.Model(nil), AgentPlatformStaticModels...), nil
	})
	return p, nil
}

// limitedClient returns a copy of hc (or a new client) whose transport cuts
// oversized SSE events before genai buffers them (its scanner allows
// 256 MiB) and that never follows redirects.
func limitedClient(hc *http.Client) *http.Client {
	c := &http.Client{}
	if hc != nil {
		*c = *hc
	}
	c.Transport = provider.LimitTransport(c.Transport, provider.GenAIEventLimit)
	if c.CheckRedirect == nil {
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return c
}

// adcClient builds an authenticated HTTP client from creds or Application
// Default Credentials, like genai does for the Vertex backend.
func adcClient(ctx context.Context, creds *auth.Credentials) (*http.Client, error) {
	if creds == nil {
		var err error
		creds, err = credentials.DetectDefault(&credentials.DetectOptions{
			Scopes: []string{"https://www.googleapis.com/auth/cloud-platform"},
		})
		if err != nil {
			return nil, fmt.Errorf("failed to find default credentials: %w", err)
		}
	}
	quota, err := creds.QuotaProjectID(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get quota project ID: %w", err)
	}
	opts := &httptransport.Options{Credentials: creds}
	if quota != "" {
		opts.Headers = http.Header{"X-Goog-User-Project": []string{quota}}
	}
	return httptransport.NewClient(opts)
}

func newProvider(ctx context.Context, id, name, fullName, authHint string, cc *genai.ClientConfig, secret string, o Options) (*Provider, error) {
	p := &Provider{id: id, name: name, fullName: fullName, authHint: authHint, secret: secret, maxTokens: o.MaxTokens}
	retry := DefaultRetry
	if o.Retry != nil {
		retry = *o.Retry
	}
	cc.HTTPOptions.RetryOptions = &retry
	client, err := genai.NewClient(ctx, cc)
	if err != nil {
		// genai errors may embed the whole ClientConfig (%#v), API key included.
		return nil, errors.New(p.redact(err.Error()))
	}
	p.client = client
	return p, nil
}

var _ provider.InputCounter = (*Provider)(nil)

func (p *Provider) ID() string       { return p.id }
func (p *Provider) Name() string     { return p.name }
func (p *Provider) FullName() string { return p.fullName }

// stableFlash matches stable Flash models ("gemini-3.8-flash").
var stableFlash = regexp.MustCompile(`^gemini-\d+(?:\.\d+)?-flash$`)

// RecommendedModel is the newest stable Flash model in the current list
// (fast, cheap, good default), else Recommended.
func (p *Provider) RecommendedModel() string { return recommend(p.Models()) }

func recommend(ms []provider.Model) string {
	best, bestV := "", -1.0
	for _, m := range ms {
		if stableFlash.MatchString(m.ID) {
			if v := version(m.ID); v > bestV {
				best, bestV = m.ID, v
			}
		}
	}
	if best == "" {
		return Recommended
	}
	return best
}

// Models returns the cached model listing, or the static list.
func (p *Provider) Models() []provider.Model { return p.models.Models() }

// ModelCache exposes the cache (tuning and synchronous refresh).
func (p *Provider) ModelCache() *provider.ModelCache { return p.models }

// geminiID matches versioned Gemini models ("gemini-3.8-flash",
// "gemini-4-argon"). Aliases like "gemini-flash-latest" don't match: they are
// hidden because they duplicate a versioned entry under a moving target.
var geminiID = regexp.MustCompile(`^gemini-(\d+(?:\.\d+)?)-[a-z]`)

// pinned matches dated/numbered snapshots ("-09-2025", "-001").
var pinned = regexp.MustCompile(`-(\d{2}-\d{4}|\d{3})$`)

// nonChat are substrings of Gemini models that do not produce chat text.
var nonChat = []string{"tts", "image", "embedding", "live", "audio", "transcribe", "robotics", "omni", "computer-use", "customtools"}

func (p *Provider) listModels(ctx context.Context) ([]provider.Model, error) {
	seen := map[string]bool{}
	var out []provider.Model
	for m, err := range p.client.Models.All(ctx) {
		if err != nil {
			return nil, p.userError(ctx, err)
		}
		id := m.Name
		if i := strings.LastIndex(id, "/"); i >= 0 {
			id = id[i+1:] // "models/x" (Gemini API), "publishers/google/models/x" (Agent Platform)
		}
		if !isChatModel(id, m.SupportedActions) || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(m.DisplayName)
		if name == "" {
			name = prettyName(id)
		}
		out = append(out, provider.Model{ID: id, Name: name})
	}
	sortModels(out)
	return out, nil
}

// minGeminiVersion: older Gemini models are retired or not chat-worthy. This
// matters for the Agent Platform publisher listing, which reports no
// supported methods and includes legacy entries.
const minGeminiVersion = 2.5

func isChatModel(id string, actions []string) bool {
	if !geminiID.MatchString(id) || pinned.MatchString(id) || version(id) < minGeminiVersion {
		return false
	}
	for _, s := range nonChat {
		if strings.Contains(id, s) {
			return false
		}
	}
	// The Gemini API reports supported methods; Agent Platform does not.
	if len(actions) > 0 {
		ok := false
		for _, a := range actions {
			if a == "generateContent" || a == "streamGenerateContent" {
				ok = true
			}
		}
		return ok
	}
	return true
}

// thinks reports whether a model supports thinking (Gemini 2.5 and later),
// i.e. accepts ThinkingConfig. Unknown ids get no thinking config.
func thinks(model string) bool { return version(model) >= 2.5 }

func version(id string) float64 {
	if m := geminiID.FindStringSubmatch(id); m != nil {
		v, _ := strconv.ParseFloat(m[1], 64)
		return v
	}
	return 0
}

// tier orders models of the same version: large first, then Flash, Flash-Lite.
func tier(id string) int {
	switch {
	case strings.Contains(id, "flash-lite"):
		return 2
	case strings.Contains(id, "flash"):
		return 1
	default: // pro, argon, ...
		return 0
	}
}

// sortModels puts stable models before previews; within each group newest
// version first, then tier, then id.
func sortModels(ms []provider.Model) {
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := ms[i].ID, ms[j].ID
		if pa, pb := strings.Contains(a, "preview"), strings.Contains(b, "preview"); pa != pb {
			return !pa
		}
		if va, vb := version(a), version(b); va != vb {
			return va > vb
		}
		if ta, tb := tier(a), tier(b); ta != tb {
			return ta < tb
		}
		return a < b
	})
}

// prettyName turns "gemini-3.8-flash-lite" into "Gemini 3.8 Flash Lite".
func prettyName(id string) string {
	parts := strings.Split(id, "-")
	for i, s := range parts {
		if s != "" {
			parts[i] = strings.ToUpper(s[:1]) + s[1:]
		}
	}
	return strings.Join(parts, " ")
}

var (
	_ provider.Recommender  = (*Provider)(nil)
	_ provider.CapsProvider = (*Provider)(nil)
	_ provider.FileDeleter  = (*Provider)(nil)
)
