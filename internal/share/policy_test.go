package share

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ai-chat/internal/provider"
)

// testEnv: anthropic (claude-a: tools, 64000 output) and google (gem-a:
// grounding + code, not enforceable for guests) are enabled.
func testEnv() Env {
	return Env{
		ProviderEnabled: func(id string) bool { return id == "anthropic" || id == "google-aistudio" },
		HasModel: func(p, m string) bool {
			return p == "anthropic" && (m == "claude-a" || m == "claude-b") || p == "google-aistudio" && m == "gem-a"
		},
		Caps: func(p, m string) provider.Capabilities {
			return provider.Capabilities{WebSearch: true, WebFetch: p == "anthropic", CodeExecution: true, ThinkingDisplay: true,
				Efforts: []string{"low", "medium", "high"}}
		},
		OutputLimit: func(p, m string) int64 {
			if m == "claude-b" {
				return 2048
			}
			return 64000
		},
		AttachmentsEnabled: true, ShareAttachQuota: 1 << 30, WebSearchMaxUses: 5, WebFetchMaxUses: 3, PauseTurnMax: 5, MaxStreams: 2, MaxPerMessage: 10,
	}
}

func policyMap(t *testing.T, p Policy) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(p.MustJSON(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// set walks a dotted path in a JSON object and sets (or with del, removes)
// the value.
func set(m map[string]any, path string, v any, del bool) {
	parts := strings.Split(path, ".")
	for _, k := range parts[:len(parts)-1] {
		m = m[k].(map[string]any)
	}
	if del {
		delete(m, parts[len(parts)-1])
		return
	}
	m[parts[len(parts)-1]] = v
}

func normalizeMap(t *testing.T, m map[string]any, purpose string) (Policy, []string, error) {
	t.Helper()
	b, _ := json.Marshal(m)
	return Normalize(b, testEnv(), purpose)
}

func TestDefaultPolicyIsValid(t *testing.T) {
	p, w, err := Normalize(DefaultPolicy("anthropic", "claude-a").MustJSON(), testEnv(), ForLink)
	if err != nil {
		t.Fatal(err)
	}
	if len(w) != 0 {
		t.Fatalf("warnings: %v", w)
	}
	if p.Limits.Link.Turns != 200 || *p.Limits.Session.Turns != 40 || p.Models.Default.Model != "claude-a" {
		t.Fatalf("%+v", p)
	}
}

func TestOpenAIGuestExactCounter(t *testing.T) {
	p := DefaultPolicy("anthropic", "claude-a")
	p.Models.Allowed = append(p.Models.Allowed, ModelRef{Provider: "openai", Model: "gpt-6.3-astra"})
	env := testEnv()
	env.ProviderEnabled = func(string) bool { return true }
	env.HasModel = func(string, string) bool { return true }
	for _, purpose := range []string{ForLink, ForTemplate} {
		env.HasCounter = func(string) bool { return false }
		_, _, err := Normalize(p.MustJSON(), env, purpose)
		if err == nil || !strings.Contains(err.Error(), "requires exact input counting") {
			t.Fatalf("OpenAI model accepted without exact count for %s: %v", purpose, err)
		}
		env.HasCounter = func(string) bool { return true }
		if _, _, err := Normalize(p.MustJSON(), env, purpose); err != nil {
			t.Fatalf("OpenAI exact-counting model not accepted for %s: %v", purpose, err)
		}
	}
}

func TestNormalizeErrors(t *testing.T) {
	cases := []struct {
		name, path string
		v          any
		del        bool
		wantPath   string
	}{
		{"unknown top-level field", "extra", 1, false, ""},
		{"unknown nested field", "features.bogus", true, false, ""},
		{"unknown limits key", "limits.link.total_tokens", 5, false, "limits.link.total_tokens"},
		{"version", "v", 2, false, "v"},
		{"missing link limit", "limits.link.turns", nil, true, "limits.link.turns"},
		{"null link limit", "limits.link.output_tokens", nil, false, "limits.link.output_tokens"},
		{"link turns zero", "limits.link.turns", 0, false, "limits.link.turns"},
		{"input over range", "limits.link.input_tokens", 1e11, false, "limits.link.input_tokens"},
		{"attach over share quota", "limits.link.attach_bytes", float64(2 << 30), false, "limits.link.attach_bytes"},
		{"turn output too small", "limits.turn.max_output_tokens", 100, false, "limits.turn.max_output_tokens"},
		{"searches over server cap", "limits.turn.max_web_searches", 6, false, "limits.turn.max_web_searches"},
		{"concurrency over process cap", "limits.concurrency.link_streams", 3, false, "limits.concurrency.link_streams"},
		{"missing turn group", "limits.turn", nil, true, "limits.turn"},
		{"default not allowed", "models.default", map[string]any{"provider": "anthropic", "model": "claude-b"}, false, "models.default"},
		{"empty allowed", "models.allowed", []any{}, false, "models.allowed"},
		{"bad effort", "features.max_effort", "ultra", false, "features.max_effort"},
		{"fast null", "features.fast", nil, false, "features.fast"},
		{"fast not bool", "features.fast", "yes", false, ""},
		{"bad attachment type", "features.attachment_types", []any{"video"}, false, "features.attachment_types[0]"},
		{"office without code", "features.code_execution", false, false, "features.attachment_types"},
		{"fetch without search", "features.web_search", false, false, "features.web_fetch"},
		{"system prompt null", "system_prompt", nil, false, "system_prompt"},
		{"missing welcome", "welcome", nil, true, "welcome"},
		{"float integer", "limits.link.turns", 1.5, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := policyMap(t, DefaultPolicy("anthropic", "claude-a"))
			set(m, c.path, c.v, c.del)
			_, _, err := normalizeMap(t, m, ForLink)
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("want a validation error, got %v", err)
			}
			if c.wantPath == "" {
				return
			}
			for _, e := range ve.Errors {
				if e.Path == c.wantPath {
					return
				}
			}
			t.Fatalf("no error at %s: %+v", c.wantPath, ve.Errors)
		})
	}
}

func TestNormalizeModels(t *testing.T) {
	// No usable model: an error for a link, a warning for a template.
	m := policyMap(t, DefaultPolicy("openai-compat-x", "llama"))
	if _, _, err := normalizeMap(t, m, ForLink); err == nil {
		t.Fatal("link without a usable model accepted")
	}
	if _, w, err := normalizeMap(t, m, ForTemplate); err != nil || len(w) == 0 {
		t.Fatalf("template: %v %v", w, err)
	}
	// A model missing from the listing of an enabled provider: a warning.
	m = policyMap(t, DefaultPolicy("anthropic", "claude-zzz"))
	if _, w, err := normalizeMap(t, m, ForLink); err != nil || !strings.Contains(strings.Join(w, ";"), "not in the provider's current model list") {
		t.Fatalf("%v %v", w, err)
	}
	// Duplicates are removed, strings trimmed, max_output_tokens clamped
	// to the largest output limit of the allowed models.
	m = policyMap(t, DefaultPolicy("anthropic", "claude-b"))
	set(m, "models.allowed", []any{map[string]any{"provider": " anthropic ", "model": "claude-b "}, map[string]any{"provider": "anthropic", "model": "claude-b"}}, false)
	set(m, "limits.turn.max_output_tokens", 4096, false)
	p, _, err := normalizeMap(t, m, ForLink)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Models.Allowed) != 1 || p.Models.Allowed[0].Provider != "anthropic" || p.Limits.Turn.MaxOutputTokens != 2048 {
		t.Fatalf("%+v %d", p.Models.Allowed, p.Limits.Turn.MaxOutputTokens)
	}
	// Gemini only with tools on: tools cannot be enforced for guests.
	m = policyMap(t, DefaultPolicy("google-aistudio", "gem-a"))
	if _, w, err := normalizeMap(t, m, ForLink); err != nil || !strings.Contains(strings.Join(w, ";"), "no tool can be enforced") {
		t.Fatalf("%v %v", w, err)
	}
}

func TestNormalizeWarnings(t *testing.T) {
	m := policyMap(t, DefaultPolicy("anthropic", "claude-a"))
	set(m, "limits.session.turns", 500, false)
	_, w, err := normalizeMap(t, m, ForLink)
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "limits.session.turns") {
		t.Fatalf("%v %v", w, err)
	}
	env := testEnv()
	env.AttachmentsEnabled = false
	if _, w, _ := Normalize(DefaultPolicy("anthropic", "claude-a").MustJSON(), env, ForLink); len(w) != 1 || !strings.Contains(w[0], "attachments") {
		t.Fatalf("%v", w)
	}
	// Session limits may be null (link limits only).
	m = policyMap(t, DefaultPolicy("anthropic", "claude-a"))
	set(m, "limits.session.turns", nil, false)
	p, _, err := normalizeMap(t, m, ForLink)
	if err != nil || p.Limits.Session.Turns != nil {
		t.Fatalf("%v %v", p.Limits.Session.Turns, err)
	}
}

func TestParseStoredRoundTrip(t *testing.T) {
	p := DefaultPolicy("anthropic", "claude-a")
	p.SystemPrompt = "secret"
	q, err := ParseStored(p.MustJSON())
	if err != nil || q.SystemPrompt != "secret" || *q.Limits.Session.Conversations != 10 {
		t.Fatalf("%+v %v", q, err)
	}
	if _, err := ParseStored([]byte(`{"v":2}`)); err == nil {
		t.Fatal("v2 accepted")
	}
}

// features.fast is optional (stored policies predate it): absent = off.
func TestNormalizeFast(t *testing.T) {
	m := policyMap(t, DefaultPolicy("anthropic", "claude-a"))
	set(m, "features.fast", nil, true)
	p, _, err := normalizeMap(t, m, ForLink)
	if err != nil || p.Features.Fast {
		t.Fatalf("absent: %+v %v", p.Features, err)
	}
	set(m, "features.fast", true, false)
	if p, _, err = normalizeMap(t, m, ForLink); err != nil || !p.Features.Fast {
		t.Fatalf("true: %+v %v", p.Features, err)
	}
}
