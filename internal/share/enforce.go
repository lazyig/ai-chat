package share

import (
	"slices"

	"ai-chat/internal/provider"
)

// GuestNeedsExactInput reports whether a provider requires successful exact
// input counting for every guest request. OpenAI does not have a proven
// fallback bound for provider framing or internal processing.
func GuestNeedsExactInput(providerID string) bool { return providerID == "openai" }

// Guest tools.
const (
	ToolWebSearch     = "web_search"
	ToolWebFetch      = "web_fetch"
	ToolCodeExecution = "code_execution"
)

// GuestEnforceable reports whether a tool's use can be bounded per request
// and settled exactly for guests (design 2.4): only Anthropic web search,
// web fetch (max_uses per request, usage.server_tool_use) and code
// execution (one per turn, charged whenever declared). Gemini grounding and
// code execution cannot be bounded within a request; openai-compat has no
// tools.
func GuestEnforceable(providerID, tool string) bool {
	if providerID != "anthropic" {
		return false
	}
	switch tool {
	case ToolWebSearch, ToolWebFetch, ToolCodeExecution:
		return true
	}
	return false
}

// Tools are the tools a guest turn may declare.
type Tools struct {
	WebSearch, WebFetch, CodeExecution bool
}

// Disabled lists the tools of want that t does not have.
func (t Tools) Disabled(want Tools) []string {
	out := []string{}
	if want.WebSearch && !t.WebSearch {
		out = append(out, ToolWebSearch)
	}
	if want.WebFetch && !t.WebFetch {
		out = append(out, ToolWebFetch)
	}
	if want.CodeExecution && !t.CodeExecution {
		out = append(out, ToolCodeExecution)
	}
	return out
}

// EffectiveTools is policy ∧ model capabilities ∧ guest enforceability
// (quota is applied by the reservation).
func EffectiveTools(p Policy, providerID string, caps provider.Capabilities) Tools {
	t := Tools{
		WebSearch:     p.Features.WebSearch && caps.WebSearch && GuestEnforceable(providerID, ToolWebSearch),
		CodeExecution: p.Features.CodeExecution && caps.CodeExecution && GuestEnforceable(providerID, ToolCodeExecution),
	}
	t.WebFetch = t.WebSearch && p.Features.WebFetch && caps.WebFetch && GuestEnforceable(providerID, ToolWebFetch)
	return t
}

// EffortAllowed reports whether the app-level effort e is within max ("" =
// only the model default is allowed).
func EffortAllowed(maxEffort, e string) bool {
	if e == "" {
		return true
	}
	if maxEffort == "" {
		return false
	}
	return effortRank(e) >= 0 && effortRank(e) <= effortRank(maxEffort)
}

func effortRank(e string) int { return slices.Index(provider.EffortLevels, e) }

// GroupOfKind maps an attachment kind (provider.Attach*) to its policy type
// group.
func GroupOfKind(kind string) string {
	switch kind {
	case provider.AttachImage:
		return AttachImage
	case provider.AttachPDF:
		return AttachPDF
	case provider.AttachText:
		return AttachText
	case provider.AttachFile:
		return AttachOffice
	}
	return ""
}

// GuestCaps cuts a model's capabilities to what the policy and guest
// enforcement allow (the guest /models response; the SPA hides what is
// off).
func GuestCaps(p Policy, providerID string, caps provider.Capabilities) provider.Capabilities {
	t := EffectiveTools(p, providerID, caps)
	c := caps
	c.WebSearch, c.WebFetch, c.CodeExecution = t.WebSearch, t.WebFetch, t.CodeExecution
	c.WebSearchDynamic = false
	c.ClientTools = false // connectors use the owner's accounts
	c.ThinkingDisplay = caps.ThinkingDisplay && p.Features.ShowThinking
	c.Fast = caps.Fast && p.Features.Fast
	c.Efforts = []string{}
	for _, e := range caps.Efforts {
		if EffortAllowed(p.Features.MaxEffort, e) {
			c.Efforts = append(c.Efforts, e)
		}
	}
	f := p.Features
	c.Images = caps.Images && f.AllowsAttachment(AttachImage)
	c.GIF = c.Images && caps.GIF
	c.PDF = caps.PDF && f.AllowsAttachment(AttachPDF)
	// Native audio/video input is not yet covered by guest cost bounds.
	c.Audio, c.Video = false, false
	c.Attach.Text = caps.Attach.Text && f.AllowsAttachment(AttachText)
	c.Attach.ContainerFiles = caps.Attach.ContainerFiles && t.CodeExecution && f.AllowsAttachment(AttachOffice)
	// OpenAI guests can use text only until media and hosted-tool costs
	// can be bounded and settled. Text documents are counted with input.
	if GuestNeedsExactInput(providerID) {
		c.Images, c.GIF, c.PDF = false, false, false
		c.Attach.ContainerFiles = false
	}
	return c
}
