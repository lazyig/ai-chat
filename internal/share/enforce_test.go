package share

import (
	"slices"
	"strings"
	"testing"

	"ai-chat/internal/provider"
)

func TestGuestEnforceable(t *testing.T) {
	for _, tool := range []string{ToolWebSearch, ToolWebFetch, ToolCodeExecution} {
		if !GuestEnforceable("anthropic", tool) {
			t.Errorf("anthropic %s", tool)
		}
		for _, p := range []string{"google-aistudio", "google-agent-platform", "openai", "openai-compat-x", "mock"} {
			if GuestEnforceable(p, tool) {
				t.Errorf("%s %s must be off for guests", p, tool)
			}
		}
	}
}

func TestGuestCaps(t *testing.T) {
	p := DefaultPolicy("anthropic", "a")
	caps := provider.Capabilities{Images: true, PDF: true, GIF: true, ThinkingDisplay: true, WebSearch: true, WebSearchDynamic: true,
		WebFetch: true, CodeExecution: true, Efforts: []string{"low", "medium", "high", "max"}, Attach: provider.AttachCaps{Text: true, ContainerFiles: true}}
	c := GuestCaps(p, "anthropic", caps)
	if !c.WebSearch || !c.WebFetch || !c.CodeExecution || c.WebSearchDynamic || !c.Attach.ContainerFiles || slices.Contains(c.Efforts, "max") {
		t.Fatalf("%+v", c)
	}
	// Gemini: no tools for guests, the model itself stays.
	g := GuestCaps(p, "google-aistudio", caps)
	if g.WebSearch || g.CodeExecution || g.Attach.ContainerFiles || !g.Images || !g.ThinkingDisplay {
		t.Fatalf("%+v", g)
	}
	// OpenAI text-only guest path: hosted tools and non-text input are off.
	o := GuestCaps(p, "openai", caps)
	if o.Images || o.GIF || o.PDF || o.Audio || o.Video || o.Attach.ContainerFiles || o.WebSearch || o.CodeExecution || o.ClientTools || !o.Attach.Text || !o.ThinkingDisplay {
		t.Fatalf("OpenAI guest caps: %+v", o)
	}
	// Policy cuts.
	p.Features.AttachmentTypes = []string{AttachText}
	p.Features.ShowThinking = false
	p.Features.MaxEffort = ""
	c = GuestCaps(p, "anthropic", caps)
	if c.Images || c.PDF || !c.Attach.Text || c.Attach.ContainerFiles || c.ThinkingDisplay || len(c.Efforts) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestGuestCapsFast(t *testing.T) {
	p := DefaultPolicy("anthropic", "a")
	caps := provider.Capabilities{Fast: true}
	if GuestCaps(p, "anthropic", caps).Fast {
		t.Fatal("fast offered by the default policy")
	}
	p.Features.Fast = true
	if !GuestCaps(p, "anthropic", caps).Fast || GuestCaps(p, "anthropic", provider.Capabilities{}).Fast {
		t.Fatal("fast must follow policy and model")
	}
}

func TestEffortAllowed(t *testing.T) {
	if !EffortAllowed("high", "medium") || EffortAllowed("high", "max") || EffortAllowed("", "low") || !EffortAllowed("", "") {
		t.Fatal("effort ordering")
	}
}

func TestTokens(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		lid := NewLID()
		if !ValidLID(lid) || seen[lid] {
			t.Fatalf("lid %q", lid)
		}
		seen[lid] = true
	}
	for _, bad := range []string{"", "ABCDEFGHIJKL", "abcdefghijk1", "abcdefghijk", "abcdefghijklm", "abcdefghij/a"} {
		if ValidLID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	s := NewSecret()
	if len(s) != SecretLen || !ValidSecret(s) || strings.ContainsAny(s, "=+/") {
		t.Fatalf("secret %q", s)
	}
	if ValidSecret(s[:42]) || ValidSecret(s+"A") {
		t.Fatal("bad length accepted")
	}
	h := Hash(s)
	if !HashMatches(s, h) || HashMatches(NewSecret(), h) || HashMatches(s, h[:31]) {
		t.Fatal("hash comparison")
	}
}

func TestGuestMediaDenied(t *testing.T) {
	p := DefaultPolicy("anthropic", "a")
	c := GuestCaps(p, "anthropic", provider.Capabilities{Audio: true, Video: true})
	if c.Audio || c.Video || p.Features.AllowsAttachment(GroupOfKind(provider.AttachAudio)) ||
		p.Features.AllowsAttachment(GroupOfKind(provider.AttachVideo)) {
		t.Fatal("guest media must stay disabled")
	}
}
