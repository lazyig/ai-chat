package anthropic

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"

	"ai-chat/internal/provider"
)

// isUnsupportedParam reports a 400 saying the model does not support the
// thinking or effort parameters.
func isUnsupportedParam(err error) bool {
	var apierr *sdk.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != http.StatusBadRequest {
		return false
	}
	m := strings.ToLower(apiMessage(apierr.RawJSON()))
	param := strings.Contains(m, "thinking") || strings.Contains(m, "effort") || strings.Contains(m, "output_config") || strings.Contains(m, "adaptive")
	unsupported := strings.Contains(m, "not supported") || strings.Contains(m, "unsupported") || strings.Contains(m, "does not support") ||
		strings.Contains(m, "not available") || strings.Contains(m, "extra inputs")
	return param && unsupported
}

// markUnsupported remembers for an hour that model rejects thinking/effort.
func (p *Provider) markUnsupported(model string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.noParams[model] = time.Now().Add(time.Hour)
}

func (p *Provider) paramsUnsupported(model string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paramsUnsupportedLocked(model)
}

func (p *Provider) paramsUnsupportedLocked(model string) bool {
	t, ok := p.noParams[model]
	return ok && time.Now().Before(t)
}

// Caps returns the model's capabilities: from the Models API listing when
// it reported them, else a static table (current models: everything).
func (p *Provider) Caps(model string) provider.Capabilities {
	c := p.capsWithMarker(model)
	c.Efforts = slices.DeleteFunc(slices.Clone(c.Efforts), func(e string) bool { return e == effortXhighOnly })
	return c
}

// capsWithMarker is Caps keeping the internal xhigh marker (for mapEffort).
func (p *Provider) capsWithMarker(model string) provider.Capabilities {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.caps[model]
	if !ok {
		c = staticCaps(model)
	}
	if p.paramsUnsupportedLocked(model) {
		c.ThinkingDisplay, c.Efforts = false, []string{}
	}
	if fb, ok := p.toolFallbacks[model]; ok && time.Now().Before(fb.until) {
		if fb.basicSearch {
			c.WebSearchDynamic = false
		}
		if fb.noFetch {
			c.WebFetch = false
		}
		if fb.noCode {
			c.CodeExecution = false
		}
	}
	c.Fast = supportsFast(model)
	c.ClientTools = true
	// Text files go to every model as documents; office/data files and
	// container copies need the code execution container
	// (container_upload).
	c.Attach = provider.AttachCaps{Text: true, ContainerFiles: c.CodeExecution}
	return c
}

// MaxMediaBlocks: images + documents per request (200k-context limit; the
// 1M-context limit is higher).
const maxMediaBlocks = 100

// supportsFast reports whether the model offers fast mode (speed "fast").
// Hardcoded: the Models API reports no speed capability (swap here once
// it does).
func supportsFast(modelID string) bool {
	return strings.HasPrefix(modelID, "claude-opus-5-5") || modelID == "claude-fable-5-2" || strings.HasPrefix(modelID, "claude-fable-5-2-")
}

func staticCaps(model string) provider.Capabilities {
	c := provider.Capabilities{Images: true, PDF: true, GIF: true, MaxMediaBlocks: maxMediaBlocks}
	if isStatic(model) {
		// Conservative without the Models API: no effort levels (they differ
		// by model); adaptive thinking display is assumed for the current
		// generation and dropped for an hour if a model rejects it.
		c.ThinkingDisplay = true
		c.WebSearch, c.WebFetch, c.CodeExecution = true, true, true
		// Dynamic filtering stays off for Haiku until verified live.
		c.WebSearchDynamic = !strings.Contains(model, "haiku")
	}
	return c
}

// capsFromInfo converts Models API capabilities.
func capsFromInfo(id string, mc sdk.ModelCapabilities) provider.Capabilities {
	c := provider.Capabilities{
		Images:          mc.ImageInput.Supported,
		PDF:             mc.PDFInput.Supported,
		GIF:             mc.ImageInput.Supported,
		ThinkingDisplay: mc.Thinking.Types.Adaptive.Supported,
		WebSearch:       mc.ServerTools.WebSearch.Supported,
		CodeExecution:   mc.ServerTools.CodeExecution.Supported,
		// Programmatic tool calling (top-level code_execution) enables
		// dynamic filtering for web search.
		WebSearchDynamic: mc.CodeExecution.Supported,
		WebFetch:         isStatic(id), // no discovery field; verified table
		MaxMediaBlocks:   maxMediaBlocks,
		Efforts:          []string{},
	}
	if e := mc.Effort; e.Supported {
		for _, l := range []struct {
			ok   bool
			name string
		}{{e.Low.Supported, provider.EffortLow}, {e.Medium.Supported, provider.EffortMedium}, {e.High.Supported, provider.EffortHigh}} {
			if l.ok {
				c.Efforts = append(c.Efforts, l.name)
			}
		}
		switch {
		case e.Max.Supported:
			c.Efforts = append(c.Efforts, provider.EffortMax)
		case e.Xhigh.Supported:
			c.Efforts = append(c.Efforts, provider.EffortMax, effortXhighOnly)
		}
	}
	return c
}
