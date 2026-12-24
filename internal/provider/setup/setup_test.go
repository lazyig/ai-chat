package setup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ai-chat/internal/config"
	"ai-chat/internal/provider/openai"
)

// isolate points the SDKs at a local server that rejects everything, so
// background model-list refreshes never reach the internet, and makes ADC
// fail fast.
func isolate(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":503,"message":"offline","status":"UNAVAILABLE"}}`, http.StatusServiceUnavailable)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("ANTHROPIC_BASE_URL", ts.URL)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", ts.URL)
	t.Setenv("GOOGLE_VERTEX_BASE_URL", ts.URL)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv("HOME", t.TempDir()) // no gcloud application-default credentials
}

func ids(cfg *config.Config) string {
	return strings.Join(func() []string {
		var out []string
		for _, p := range FromConfig(context.Background(), cfg).List() {
			out = append(out, p.ID())
		}
		return out
	}(), ",")
}

func TestAgentPlatformMode(t *testing.T) {
	cases := []struct {
		cfg     config.Config
		mode    string
		wantErr bool
	}{
		{config.Config{AgentPlatformAuth: "auto"}, "", false},
		{config.Config{AgentPlatformAuth: "auto", AgentPlatformProject: "p"}, "adc", false},
		{config.Config{AgentPlatformAuth: "auto", AgentPlatformAPIKey: "k"}, "apikey", false},
		{config.Config{AgentPlatformAuth: "auto", AgentPlatformAPIKey: "k", AgentPlatformProject: "p"}, "apikey", false},
		{config.Config{AgentPlatformAuth: "adc", AgentPlatformAPIKey: "k", AgentPlatformProject: "p"}, "adc", false},
		{config.Config{AgentPlatformAuth: "apikey", AgentPlatformProject: "p"}, "", true},
		{config.Config{AgentPlatformAuth: "adc", AgentPlatformAPIKey: "k"}, "", true},
	}
	for i, c := range cases {
		mode, err := AgentPlatformMode(&c.cfg)
		if mode != c.mode || (err != nil) != c.wantErr {
			t.Errorf("case %d: mode %q err %v", i, mode, err)
		}
	}
}

func TestFromConfig(t *testing.T) {
	isolate(t)
	cfg := &config.Config{
		AnthropicAPIKey:       "sk-ant-x",
		GeminiAPIKey:          "AIza-x",
		AgentPlatformProject:  "proj", // no credentials available -> disabled, no crash
		AgentPlatformLocation: "global",
		AgentPlatformAuth:     "auto",
		MockProvider:          true,
	}
	if got := ids(cfg); got != "anthropic,google-aistudio,mock" {
		t.Fatalf("providers = %s", got)
	}
	r := FromConfig(context.Background(), cfg)
	if p, m := r.Default(); p != "anthropic" || m != "claude-opus-5-6" {
		t.Fatalf("default = %s/%s", p, m)
	}

	cfg.DefaultProvider, cfg.DefaultModel = "google-aistudio", "gemini-3.5-flash-lite"
	r = FromConfig(context.Background(), cfg)
	if p, m := r.Default(); p != "google-aistudio" || m != "gemini-3.5-flash-lite" {
		t.Fatalf("configured default = %s/%s", p, m)
	}
	cfg.DefaultProvider, cfg.DefaultModel = "google-agent-platform", "gemini-3.8-flash" // provider not enabled
	r = FromConfig(context.Background(), cfg)
	if p, _ := r.Default(); p != "anthropic" {
		t.Fatalf("fallback default provider = %s", p)
	}

	// Express mode needs no ADC; it wins over ADC in auto mode.
	if got := ids(&config.Config{AgentPlatformAuth: "auto", AgentPlatformAPIKey: "vk-x", AgentPlatformProject: "proj"}); got != "google-agent-platform" {
		t.Fatalf("agent platform express = %s", got)
	}
	// Explicit ADC without credentials: disabled, startup continues.
	if got := ids(&config.Config{AgentPlatformAuth: "adc", AgentPlatformAPIKey: "vk-x", AgentPlatformProject: "proj"}); got != "" {
		t.Fatalf("agent platform adc without credentials = %q", got)
	}

	if got := ids(&config.Config{MockProvider: true}); got != "mock" {
		t.Fatalf("mock only = %s", got)
	}
	if got := ids(&config.Config{GeminiAPIKey: "AIza-x"}); got != "google-aistudio" {
		t.Fatalf("aistudio only = %s", got)
	}
}

func TestOpenAIProvider(t *testing.T) {
	isolate(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "offline", http.StatusServiceUnavailable)
	}))
	defer ts.Close()
	newOpenAI := func(o openai.Options) *openai.Provider {
		o.BaseURL = ts.URL + "/v1"
		return openai.New(o)
	}
	ids := func(cfg *config.Config) string {
		var out []string
		for _, p := range fromConfig(context.Background(), cfg, newOpenAI).List() {
			out = append(out, p.ID())
		}
		return strings.Join(out, ",")
	}
	cfg := &config.Config{OpenAIAPIKey: "test-key", MockProvider: true, OpenAICompat: []config.OpenAICompatEndpoint{
		{Name: "local", BaseURL: "http://127.0.0.1:1/v1", Models: []string{"local"}},
	}}
	if got := ids(cfg); got != "openai,openai-compat-local,mock" {
		t.Fatalf("providers = %s", got)
	}
	cfg.OpenAIAPIKey = ""
	if got := ids(cfg); got != "openai-compat-local,mock" {
		t.Fatalf("providers with OpenAI disabled = %s", got)
	}
}

func TestOpenAICompatEndpoints(t *testing.T) {
	isolate(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "offline", http.StatusServiceUnavailable)
	}))
	defer ts.Close()
	cfg := &config.Config{AgentPlatformAuth: "auto", MockProvider: true, OpenAICompat: []config.OpenAICompatEndpoint{
		{Name: "ollama", BaseURL: ts.URL + "/v1", Models: []string{"qwen2.5:0.5b"}},
		{Name: "vllm", BaseURL: ts.URL + "/v1"},
	}}
	if got := ids(cfg); got != "openai-compat-ollama,openai-compat-vllm,mock" {
		t.Fatalf("ids = %s", got)
	}
}
