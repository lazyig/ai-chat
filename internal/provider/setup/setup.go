// Package setup builds the provider registry from configuration.
package setup

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"ai-chat/internal/config"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/anthropic"
	"ai-chat/internal/provider/google"
	"ai-chat/internal/provider/mock"
	"ai-chat/internal/provider/openai"
	"ai-chat/internal/provider/openaicompat"
)

// platformInitTimeout bounds Agent Platform (formerly Vertex AI) client construction (ADC discovery may
// probe the GCE metadata server).
const platformInitTimeout = 20 * time.Second

// AgentPlatformMode resolves the Agent Platform auth method from AGENT_PLATFORM_AUTH: "apikey"
// (express mode), "adc", or "" when Agent Platform is not configured. A non-nil
// error explains why an explicitly requested mode cannot be used.
func AgentPlatformMode(cfg *config.Config) (string, error) {
	switch cfg.AgentPlatformAuth {
	case "apikey":
		if cfg.AgentPlatformAPIKey == "" {
			return "", errors.New("AGENT_PLATFORM_AUTH=apikey but AGENT_PLATFORM_API_KEY is empty")
		}
		return "apikey", nil
	case "adc":
		if cfg.AgentPlatformProject == "" {
			return "", errors.New("AGENT_PLATFORM_AUTH=adc but AGENT_PLATFORM_PROJECT is empty")
		}
		return "adc", nil
	default: // auto
		switch {
		case cfg.AgentPlatformAPIKey != "":
			return "apikey", nil
		case cfg.AgentPlatformProject != "":
			return "adc", nil
		}
		return "", nil
	}
}

// agentPlatform builds the google-agent-platform provider, or returns nil (with a logged
// reason when it was configured but cannot be used). Like credential
// failures, a misconfiguration disables only this provider.
func agentPlatform(ctx context.Context, cfg *config.Config, o google.Options) *google.Provider {
	mode, err := AgentPlatformMode(cfg)
	if err != nil {
		slog.Error("google-agent-platform disabled", "err", err)
		return nil
	}
	var p *google.Provider
	switch mode {
	case "":
		return nil
	case "apikey":
		if cfg.AgentPlatformProject != "" {
			slog.Info("google-agent-platform: both an API key and a project are set; using the API key (set AGENT_PLATFORM_AUTH=adc to use ADC)")
		}
		p, err = google.NewAgentPlatformExpress(ctx, cfg.AgentPlatformAPIKey, o)
		if err != nil {
			slog.Error("google-agent-platform disabled: could not set up express mode", "err", err)
			return nil
		}
		slog.Info("google-agent-platform enabled", "auth", "apikey (express mode)")
	case "adc":
		vctx, cancel := context.WithTimeout(ctx, platformInitTimeout)
		p, err = google.NewAgentPlatform(vctx, cfg.AgentPlatformProject, cfg.AgentPlatformLocation, o)
		cancel()
		if err != nil {
			slog.Error("google-agent-platform disabled: could not set up Agent Platform (check ADC / GOOGLE_APPLICATION_CREDENTIALS)",
				"project", cfg.AgentPlatformProject, "location", cfg.AgentPlatformLocation, "err", err)
			return nil
		}
		slog.Info("google-agent-platform enabled", "auth", "adc", "project", cfg.AgentPlatformProject, "location", cfg.AgentPlatformLocation)
	}
	return p
}

// modelLister is implemented by providers whose model list is fetched
// upstream and cached.
type modelLister interface {
	ModelCache() *provider.ModelCache
}

// FromConfig returns a registry with every provider that is configured and
// implemented, real providers first (registration order is the UI order and
// decides the default model), mock last. A provider whose construction fails
// (e.g. Agent Platform without credentials) is logged and left out; startup goes on.
// Each OPENAI_COMPAT_ENDPOINTS entry becomes provider "openai-compat-<name>".
func FromConfig(ctx context.Context, cfg *config.Config) *provider.Registry {
	return fromConfig(ctx, cfg, openai.New)
}

// fromConfig allows OpenAI model-list requests to be isolated in tests without
// making the official endpoint configurable by the environment.
func fromConfig(ctx context.Context, cfg *config.Config, newOpenAI func(openai.Options) *openai.Provider) *provider.Registry {
	r := provider.NewRegistry()

	if cfg.AnthropicAPIKey != "" {
		r.Register(anthropic.New(anthropic.Options{APIKey: cfg.AnthropicAPIKey, MaxTokens: cfg.AnthropicMaxTokens,
			WebSearchMaxUses: cfg.WebSearchMaxUses, WebFetchMaxUses: cfg.WebFetchMaxUses, PauseTurnMax: cfg.PauseTurnMax}))
	}
	gopts := google.Options{MaxTokens: cfg.GoogleMaxTokens}
	if cfg.GeminiAPIKey != "" {
		if p, err := google.NewAIStudio(ctx, cfg.GeminiAPIKey, gopts); err != nil {
			slog.Error("google-aistudio disabled", "err", err)
		} else {
			r.Register(p)
		}
	}
	if p := agentPlatform(ctx, cfg, gopts); p != nil {
		r.Register(p)
	}
	if cfg.OpenAIAPIKey != "" {
		r.Register(newOpenAI(openai.Options{APIKey: cfg.OpenAIAPIKey, MaxTokens: cfg.OpenAIMaxTokens,
			WebSearchMaxUses: cfg.WebSearchMaxUses}))
	}
	for _, ep := range cfg.OpenAICompat {
		p := openaicompat.New(openaicompat.Options{Name: ep.Name, BaseURL: ep.BaseURL, APIKey: ep.APIKey, Models: ep.Models, VisionModels: ep.VisionModels})
		r.Register(p)
		slog.Info("openai-compat endpoint enabled", "provider", p.ID(), "auth", ep.APIKey != "", "models", len(ep.Models))
	}
	if cfg.MockProvider {
		r.Register(mock.New())
	}

	if cfg.DefaultProvider != "" {
		if _, ok := r.Get(cfg.DefaultProvider); !ok {
			slog.Warn("DEFAULT_MODEL names a provider that is not enabled; using the automatic default", "provider", cfg.DefaultProvider)
		}
		r.SetDefault(cfg.DefaultProvider, cfg.DefaultModel)
	}
	if pid, _, ok := strings.Cut(cfg.TitleModel, ":"); ok {
		if _, enabled := r.Get(pid); !enabled {
			slog.Warn("TITLE_MODEL names a provider that is not enabled; auto titles are off", "provider", pid)
		}
	}

	// Load live model lists in the background; until then (or if listing
	// fails) providers serve their static lists.
	for _, p := range r.List() {
		if ml, ok := p.(modelLister); ok {
			go func() {
				if ml.ModelCache().Refresh(context.WithoutCancel(ctx)) == nil && cfg.DefaultProvider == p.ID() &&
					!r.HasModel(cfg.DefaultProvider, cfg.DefaultModel) {
					slog.Warn("DEFAULT_MODEL is not in the provider's model list; using the automatic default",
						"provider", cfg.DefaultProvider, "model", cfg.DefaultModel)
				}
			}()
		}
	}

	if len(r.List()) == 0 {
		slog.Warn("no providers enabled; set MOCK_PROVIDER=true for local development")
	}
	return r
}
