package config

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.AuthHeader != "X-Auth-Request-Email" || c.ShutdownTimeout != 60*time.Second || c.StreamStaleAfter != 45*time.Second {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.AuthDisabled || c.MockProvider || len(c.AllowedEmails) != 0 || c.AgentPlatformAuth != "auto" || c.AgentPlatformLocation != "global" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestParse(t *testing.T) {
	c, err := Load(env(map[string]string{
		"LISTEN_ADDR":             "127.0.0.1:9000",
		"DATABASE_URL":            "postgres://x",
		"ALLOWED_EMAILS":          " Me@Example.com, ,other@x.io ",
		"AUTH_HEADER":             "X-Auth-Request-Email",
		"AUTH_DISABLED":           "1",
		"MOCK_PROVIDER":           "true",
		"SHUTDOWN_TIMEOUT":        "90s",
		"SHUTDOWN_DELAY":          "5s",
		"STREAM_STALE_AFTER":      "30s",
		"OPENAI_COMPAT_ENDPOINTS": `[{"name":"ollama","base_url":"http://localhost:11434/v1","models":["llama3.2"]},{"name":"vllm","base_url":"https://vllm.local/v1","api_key_env":"VLLM_KEY"}]`,
		"VLLM_KEY":                "secret",
		"ANTHROPIC_MAX_TOKENS":    "32000",
		"OPENAI_API_KEY":          "test-key",
		"OPENAI_MAX_TOKENS":       "16000",
		"GOOGLE_MAX_TOKENS":       "8192",
		"DEFAULT_MODEL":           "openai-compat:llama3.2:3b",
		"AGENT_PLATFORM_AUTH":     "APIKey",
		"AGENT_PLATFORM_API_KEY":  "vk",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:9000" || c.AuthHeader != "X-Auth-Request-Email" || !c.AuthDisabled || !c.MockProvider {
		t.Fatalf("got %+v", c)
	}
	if strings.Join(c.AllowedEmails, "|") != "me@example.com|other@x.io" {
		t.Fatalf("emails = %q", c.AllowedEmails)
	}
	if c.ShutdownTimeout != 90*time.Second || c.ShutdownDelay != 5*time.Second || c.StreamStaleAfter != 30*time.Second {
		t.Fatalf("timeout = %v", c.ShutdownTimeout)
	}
	if len(c.OpenAICompat) != 2 || c.OpenAICompat[0].Models[0] != "llama3.2" || c.OpenAICompat[1].APIKey != "secret" {
		t.Fatalf("openai compat = %+v", c.OpenAICompat)
	}
	if c.OpenAIAPIKey != "test-key" || c.OpenAIMaxTokens != 16000 {
		t.Fatal("OpenAI settings not loaded")
	}
	if c.AnthropicMaxTokens != 32000 || c.GoogleMaxTokens != 8192 {
		t.Fatalf("max tokens = %d/%d", c.AnthropicMaxTokens, c.GoogleMaxTokens)
	}
	if c.AgentPlatformAuth != "apikey" || c.AgentPlatformAPIKey != "vk" || len(c.Deprecations) != 0 {
		t.Fatalf("agent platform auth = %q key set=%v deprecations=%q", c.AgentPlatformAuth, c.AgentPlatformAPIKey != "", c.Deprecations)
	}
	if c.DefaultProvider != "openai-compat" || c.DefaultModel != "llama3.2:3b" {
		t.Fatalf("default model = %q:%q", c.DefaultProvider, c.DefaultModel)
	}
}

// The former Vertex AI settings are accepted as deprecated aliases; the new
// AGENT_PLATFORM_* names win when both are set.
func TestAgentPlatformAliases(t *testing.T) {
	c, err := Load(env(map[string]string{
		"VERTEX_PROJECT":         "old-proj",
		"VERTEX_LOCATION":        "us-central1",
		"VERTEX_API_KEY":         "old-key",
		"VERTEX_AUTH":            "adc",
		"AGENT_PLATFORM_PROJECT": "new-proj",
		"AGENT_PLATFORM_AUTH":    "apikey",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.AgentPlatformProject != "new-proj" || c.AgentPlatformAuth != "apikey" {
		t.Fatalf("new names must win: project %q auth %q", c.AgentPlatformProject, c.AgentPlatformAuth)
	}
	if c.AgentPlatformLocation != "us-central1" || c.AgentPlatformAPIKey != "old-key" {
		t.Fatalf("aliases must apply when the new name is unset: location %q key set=%v", c.AgentPlatformLocation, c.AgentPlatformAPIKey != "")
	}
	if len(c.Deprecations) != 4 {
		t.Fatalf("deprecations = %q", c.Deprecations)
	}
	for _, d := range c.Deprecations {
		if strings.Contains(d, "old-key") || strings.Contains(d, "old-proj") || !strings.Contains(d, "VERTEX_") {
			t.Fatalf("deprecation message must name the setting without values: %q", d)
		}
	}
}

func TestInvalid(t *testing.T) {
	cases := map[string]map[string]string{
		"bool":             {"AUTH_DISABLED": "yes please"},
		"duration":         {"SHUTDOWN_TIMEOUT": "forever"},
		"delay":            {"SHUTDOWN_DELAY": "-1s"},
		"stale":            {"STREAM_STALE_AFTER": "1s"},
		"json":             {"OPENAI_COMPAT_ENDPOINTS": "{"},
		"no name":          {"OPENAI_COMPAT_ENDPOINTS": `[{"base_url":"http://x"}]`},
		"bad url":          {"OPENAI_COMPAT_ENDPOINTS": `[{"name":"a","base_url":"ftp://x"}]`},
		"max tokens":       {"ANTHROPIC_MAX_TOKENS": "-5"},
		"max tokens oai":   {"OPENAI_MAX_TOKENS": "-1"},
		"max tokens g":     {"GOOGLE_MAX_TOKENS": "lots"},
		"max tokens big":   {"GOOGLE_MAX_TOKENS": "3000000000"},
		"max tokens big a": {"ANTHROPIC_MAX_TOKENS": "1000001"},
		"default":          {"DEFAULT_MODEL": "claude-opus-5-5"},
		"default empty":    {"DEFAULT_MODEL": "anthropic:"},
		"platform auth":    {"AGENT_PLATFORM_AUTH": "oauth"},
		"vertex auth":      {"VERTEX_AUTH": "oauth"},
		"duplicate ep":     {"OPENAI_COMPAT_ENDPOINTS": `[{"name":"a","base_url":"http://x"},{"name":"a","base_url":"http://y"}]`},
		"url userinfo":     {"OPENAI_COMPAT_ENDPOINTS": `[{"name":"a","base_url":"http://u:secret@x/v1"}]`},
		"url query":        {"OPENAI_COMPAT_ENDPOINTS": `[{"name":"a","base_url":"http://x/v1?key=secret"}]`},
		"url fragment":     {"OPENAI_COMPAT_ENDPOINTS": `[{"name":"a","base_url":"http://x/v1#frag"}]`},
		"conv bytes":       {"CONVERSATION_MAX_BYTES": "lots"},
		"conv bytes small": {"CONVERSATION_MAX_BYTES": "10"},
		"output bytes":     {"MAX_OUTPUT_BYTES": "-1"},
		"streams":          {"MAX_CONCURRENT_STREAMS": "0"},
		"idle":             {"UPSTREAM_IDLE_TIMEOUT": "1s"},
		"gen timeout":      {"GENERATION_TIMEOUT": "soon"},
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(env(m)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestBaseURLErrorsDoNotEchoSecrets(t *testing.T) {
	for _, raw := range []string{"http://u:secret@x/v1", "http://x/v1?key=secret", "ftp://secret/x"} {
		_, err := Load(env(map[string]string{"OPENAI_COMPAT_ENDPOINTS": `[{"name":"a","base_url":"` + raw + `"}]`}))
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}

func TestLimits(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.ConversationMaxBytes != 8<<20 || c.MaxConcurrentStreams != 4 || c.MaxOutputBytes != 2<<20 ||
		c.UpstreamIdleTimeout != 180*time.Second || c.GenerationTimeout != 30*time.Minute {
		t.Fatalf("defaults: %+v", c)
	}
	c, err = Load(env(map[string]string{"CONVERSATION_MAX_BYTES": "16MiB", "MAX_OUTPUT_BYTES": "4096",
		"MAX_CONCURRENT_STREAMS": "2", "UPSTREAM_IDLE_TIMEOUT": "60s", "GENERATION_TIMEOUT": "1h"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.ConversationMaxBytes != 16<<20 || c.MaxOutputBytes != 4096 || c.MaxConcurrentStreams != 2 ||
		c.UpstreamIdleTimeout != time.Minute || c.GenerationTimeout != time.Hour {
		t.Fatalf("parsed: %+v", c)
	}
}

func TestServerToolLimits(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil || c.WebSearchMaxUses != 5 || c.WebFetchMaxUses != 3 || c.PauseTurnMax != 5 {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err = Load(env(map[string]string{"WEB_SEARCH_MAX_USES": "2", "WEB_FETCH_MAX_USES": "1", "PAUSE_TURN_MAX": "9"}))
	if err != nil || c.WebSearchMaxUses != 2 || c.WebFetchMaxUses != 1 || c.PauseTurnMax != 9 {
		t.Fatalf("parsed: %+v %v", c, err)
	}
	for _, bad := range []map[string]string{{"WEB_SEARCH_MAX_USES": "0"}, {"PAUSE_TURN_MAX": "x"}, {"WEB_FETCH_MAX_USES": "51"}} {
		if _, err := Load(env(bad)); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestValidate(t *testing.T) {
	c, _ := Load(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "ALLOWED_EMAILS") {
		t.Fatalf("auth enabled without allow-list must fail, got %v", err)
	}
	c, _ = Load(env(map[string]string{"DATABASE_URL": "postgres://x", "ALLOWED_EMAILS": "a@b.c"}))
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(env(map[string]string{"DATABASE_URL": "postgres://x", "AUTH_DISABLED": "true"}))
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(env(map[string]string{"AUTH_DISABLED": "true"}))
	if err := c.Validate(); err == nil {
		t.Fatal("missing DATABASE_URL must fail")
	}
}

func TestTitleModelAndEndpointNames(t *testing.T) {
	for in, want := range map[string]string{"": "", "off": "off", "OFF": "off", " anthropic : claude-haiku-5-5 ": "anthropic:claude-haiku-5-5", "openai-compat-ollama:qwen2.5:0.5b": "openai-compat-ollama:qwen2.5:0.5b"} {
		c, err := Load(env(map[string]string{"TITLE_MODEL": in}))
		if err != nil || c.TitleModel != want {
			t.Errorf("TITLE_MODEL=%q: %q %v", in, c.TitleModel, err)
		}
	}
	for _, bad := range []string{"anthropic", ":m", "p:"} {
		if _, err := Load(env(map[string]string{"TITLE_MODEL": bad})); err == nil {
			t.Errorf("TITLE_MODEL=%q accepted", bad)
		}
	}
	for _, name := range []string{"a b", "-x", "x:y", "x/y", "한글", "Ollama\",\"x"} {
		raw := `[{"name":` + strconv.Quote(name) + `,"base_url":"http://localhost:1/v1"}]`
		if _, err := Load(env(map[string]string{"OPENAI_COMPAT_ENDPOINTS": raw})); err == nil {
			t.Errorf("endpoint name %q accepted", name)
		}
	}
	if _, err := Load(env(map[string]string{"OPENAI_COMPAT_ENDPOINTS": `[{"name":"Ollama","base_url":"http://a/v1"},{"name":"ollama","base_url":"http://b/v1"}]`})); err == nil {
		t.Error("case-insensitive duplicate accepted")
	}
	c, err := Load(env(map[string]string{"OPENAI_COMPAT_ENDPOINTS": `[{"name":"llama.cpp_1-x","base_url":"http://a/v1"}]`}))
	if err != nil || c.OpenAICompat[0].Name != "llama.cpp_1-x" {
		t.Fatalf("valid name: %v", err)
	}
}

func TestAttachmentSettings(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "x"}
	get := func(k string) string { return env[k] }
	c, err := Load(get)
	if err != nil {
		t.Fatal(err)
	}
	if c.AttachmentsConfigured() || c.AttachImageMaxBytes != 10<<20 || c.AttachPDFMaxBytes != 32<<20 || c.AttachMaxPerMessage != 10 ||
		c.AttachMessageMaxBytes != 64<<20 || c.AttachQuotaBytes != 5<<30 || c.AttachUnboundTTL != 24*time.Hour ||
		c.TurnMaxBytes != 4<<20 || c.BigBufferBytes != 96<<20 || c.S3Region != "us-east-1" {
		t.Fatalf("defaults: %+v", c)
	}
	env = map[string]string{"S3_ENDPOINT": "http://rustfs:9000", "S3_BUCKET": "b", "S3_ACCESS_KEY_ID": "k", "S3_SECRET_ACCESS_KEY": "s",
		"ATTACH_IMAGE_MAX_BYTES": "5MiB", "ATTACH_MAX_PER_MESSAGE": "3", "ATTACH_UNBOUND_TTL": "30s", "ATTACH_GC_INTERVAL": "5s",
		"TURN_MAX_BYTES": "8MiB", "BIG_BUFFER_BYTES": "64MiB"}
	c, err = Load(get)
	if err != nil {
		t.Fatal(err)
	}
	if !c.AttachmentsConfigured() || c.AttachImageMaxBytes != 5<<20 || c.AttachMaxPerMessage != 3 || c.AttachUnboundTTL != 30*time.Second ||
		c.AttachGCInterval != 5*time.Second || c.TurnMaxBytes != 8<<20 || c.BigBufferBytes != 64<<20 {
		t.Fatalf("parsed: %+v", c)
	}
	for k, v := range map[string]string{"ATTACH_MAX_PER_MESSAGE": "0", "ATTACH_UNBOUND_TTL": "1s", "TURN_MAX_BYTES": "1KiB", "BIG_BUFFER_BYTES": "x"} {
		env = map[string]string{k: v}
		if _, err := Load(get); err == nil {
			t.Errorf("%s=%s accepted", k, v)
		}
	}
	env = map[string]string{"OPENAI_COMPAT_ENDPOINTS": `[{"name":"o","base_url":"http://h/v1","vision_models":["llava*"]}]`}
	if c, err := Load(get); err != nil || c.OpenAICompat[0].VisionModels[0] != "llava*" {
		t.Fatalf("vision_models: %v", err)
	}
}

// TestShareStartupGuards: with SHARE_LINKS on (and not SHARE_DEV) the
// server refuses to start without owner auth, a required route marker and
// trusted proxies (docs/share-links-design.md 0, 9.3).
func TestShareStartupGuards(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "postgres://x", "ALLOWED_EMAILS": "a@b.c", "SHARE_LINKS": "true",
		"ROUTE_HEADER_REQUIRED": "true", "TRUSTED_PROXIES": "10.0.0.0/31"}
	load := func(over map[string]string) error {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		for k, v := range over {
			env[k] = v
		}
		c, err := Load(func(k string) string { return env[k] })
		if err != nil {
			return err
		}
		return c.Validate()
	}
	if err := load(nil); err != nil {
		t.Fatalf("production share config: %v", err)
	}
	for name, over := range map[string]map[string]string{
		"route marker not required": {"ROUTE_HEADER_REQUIRED": "false"},
		"auth disabled":             {"AUTH_DISABLED": "true"},
		"no trusted proxies":        {"TRUSTED_PROXIES": ""},
		"bad CIDR":                  {"TRUSTED_PROXIES": "10.0.0.0/33"},
		"dev without auth disabled": {"SHARE_DEV": "true"},
		"guest streams too many":    {"SHARE_MAX_CONCURRENT_STREAMS": "4"},
		"guest quota over global":   {"SHARE_ATTACH_QUOTA_BYTES": "10GiB", "ATTACH_QUOTA_BYTES": "1GiB"},
		"guest conversation size":   {"SHARE_CONVERSATION_MAX_BYTES": "16MiB"},
		"retention under an hour":   {"SHARE_RETENTION": "30m"},
		"proxies 0.0.0.0/0":         {"TRUSTED_PROXIES": "0.0.0.0/0"},
		"proxies ::/0":              {"TRUSTED_PROXIES": "::/0"},
		"proxies /8":                {"TRUSTED_PROXIES": "10.0.0.0/8"},
		"bad ipv6 prefix":           {"SHARE_IPV6_PREFIX": "8"},
		"app client id not one":     {"APP_GOOGLE_CLIENT_IDS": "my-client"},
		"app device ttl too short":  {"APP_GOOGLE_CLIENT_IDS": "1-a.apps.googleusercontent.com", "APP_DEVICE_TTL": "1h"},
		"app sign-in without share": {"APP_GOOGLE_CLIENT_IDS": "1-a.apps.googleusercontent.com", "SHARE_LINKS": ""},
	} {
		if err := load(over); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Local development: SHARE_DEV with auth disabled needs neither.
	if err := load(map[string]string{"SHARE_DEV": "true", "AUTH_DISABLED": "true", "ROUTE_HEADER_REQUIRED": "", "TRUSTED_PROXIES": ""}); err != nil {
		t.Fatalf("dev: %v", err)
	}
	// Sharing off: nothing is required.
	if err := load(map[string]string{"SHARE_LINKS": "", "ROUTE_HEADER_REQUIRED": "", "TRUSTED_PROXIES": ""}); err != nil {
		t.Fatalf("off: %v", err)
	}
	c, _ := Load(func(k string) string {
		return map[string]string{"TRUSTED_PROXIES": "10.0.0.0/31, 192.0.2.7", "SHARE_SESSION_TTL": "24h"}[k]
	})
	if len(c.TrustedProxies) != 2 || c.TrustedProxies[1].Bits() != 32 || c.ShareSessionTTL != 24*time.Hour || c.ShareMaxConcurrentStreams != 2 ||
		c.RouteHeader != "X-AI-Chat-Route" || c.ShareRetention != 720*time.Hour {
		t.Fatalf("%+v", c)
	}
	// The app sign-in: off by default; client ids and the device TTL.
	if c.AppGoogleClientIDs != nil || c.AppDeviceTTL != 180*24*time.Hour {
		t.Fatalf("app defaults: %v %s", c.AppGoogleClientIDs, c.AppDeviceTTL)
	}
	if err := load(map[string]string{"APP_GOOGLE_CLIENT_IDS": " 1-a.apps.googleusercontent.com, 2-b.apps.googleusercontent.com ", "APP_DEVICE_TTL": "720h"}); err != nil {
		t.Fatalf("app sign-in: %v", err)
	}
	c, _ = Load(func(k string) string {
		return map[string]string{"APP_GOOGLE_CLIENT_IDS": "1-a.apps.googleusercontent.com,,2-b.apps.googleusercontent.com", "APP_DEVICE_TTL": "720h"}[k]
	})
	if len(c.AppGoogleClientIDs) != 2 || c.AppGoogleClientIDs[1] != "2-b.apps.googleusercontent.com" || c.AppDeviceTTL != 720*time.Hour {
		t.Fatalf("app: %v %s", c.AppGoogleClientIDs, c.AppDeviceTTL)
	}
}

func TestMCP(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil || c.MCPKey != nil || len(c.MCPPrivateCIDRs) != 0 {
		t.Fatalf("defaults: key %d bytes, cidrs %v, err %v", len(c.MCPKey), c.MCPPrivateCIDRs, err)
	}
	c, err = Load(env(map[string]string{
		"MCP_ENCRYPTION_KEY": strings.Repeat("ab", 32),
		"MCP_PRIVATE_CIDRS":  " 10.1.2.3/16, 127.0.0.1 ,,fd00::/8",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.MCPKey) != 32 {
		t.Fatalf("key = %d bytes", len(c.MCPKey))
	}
	var got []string
	for _, p := range c.MCPPrivateCIDRs {
		got = append(got, p.String())
	}
	if s := strings.Join(got, " "); s != "10.1.0.0/16 127.0.0.1/32 fd00::/8" {
		t.Fatalf("cidrs = %q", s)
	}
	// Errors name the variable, never the key.
	_, err = Load(env(map[string]string{"MCP_ENCRYPTION_KEY": "too-short-secret", "MCP_PRIVATE_CIDRS": "10.0.0.0/99"}))
	if err == nil || !strings.Contains(err.Error(), "MCP_ENCRYPTION_KEY") || !strings.Contains(err.Error(), "MCP_PRIVATE_CIDRS") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "too-short-secret") {
		t.Fatalf("the error shows the key: %v", err)
	}
}
