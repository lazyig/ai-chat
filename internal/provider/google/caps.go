package google

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// applyEffort sets the thinking level (Gemini 3+) or budget (2.5) for an
// app-level effort and returns the app-level value actually applied ("" =
// model default).
func applyEffort(tc *genai.ThinkingConfig, model, effort string) string {
	applied := provider.NearestEffort(effort, effortsFor(model))
	if applied == "" {
		return ""
	}
	if version(model) >= 3 {
		switch applied {
		case provider.EffortLow:
			tc.ThinkingLevel = genai.ThinkingLevelLow
		case provider.EffortMedium:
			tc.ThinkingLevel = genai.ThinkingLevelMedium
		default:
			tc.ThinkingLevel = genai.ThinkingLevelHigh
		}
		return applied
	}
	budget := int32(24576)
	switch applied {
	case provider.EffortLow:
		budget = 1024
	case provider.EffortMedium:
		budget = 8192
	default:
		if strings.Contains(model, "pro") {
			budget = 32768
		}
	}
	tc.ThinkingBudget = &budget
	return applied
}

// effortsFor lists the app-level efforts a model supports: Gemini 3+
// thinkingLevel (gemini-3-pro-preview only low/high; "max" maps to HIGH and
// is not offered), Gemini 2.5 thinkingBudget.
func effortsFor(model string) []string {
	switch {
	case !thinks(model):
		return nil
	case strings.HasPrefix(model, "gemini-3-pro-preview"):
		// Design 4.6: Gemini 3 Pro preview takes only LOW/HIGH.
		return []string{provider.EffortLow, provider.EffortHigh}
	default:
		return []string{provider.EffortLow, provider.EffortMedium, provider.EffortHigh}
	}
}

// Caps returns a model's capabilities. The listing has little capability
// information, so this is a verified table: images and PDFs everywhere, no
// GIF; thinking display from 2.5; Agent Platform takes attachments inline
// (8 MiB per request). Google Search grounding everywhere (verified live on
// AI Studio and Agent Platform express); code execution on AI Studio and
// express (verified live in Phase C, design 13.11).
func (p *Provider) Caps(model string) provider.Capabilities {
	c := provider.Capabilities{
		Images: true, PDF: true,
		ThinkingDisplay: thinks(model),
		Efforts:         effortsFor(model),
		MaxMediaBlocks:  3000,
	}
	if c.Efforts == nil {
		c.Efforts = []string{}
	}
	c.WebSearch, c.ClientTools = true, true
	c.CodeExecution = !p.codeRejected(model)
	// Text files as text/plain or text/csv parts (the code execution
	// sandbox gets them as input files too). Office/data files: no — code
	// execution rejects their types (verified live: xlsx/xls/zip/
	// octet-stream are 400 "not supported for code execution" on AI
	// Studio; express answers 400 or 500).
	c.Attach = provider.AttachCaps{Text: true}
	if p.vertex {
		c.MaxInlineBytes, c.MaxFileBytes = InlineRequestBytes, InlineFileBytes
	}
	return c
}

var (
	codeToolName      = regexp.MustCompile(`(?i)\bcode[_ ]?execution\b|\bcodeExecution\b`)
	unsupportedPhrase = regexp.MustCompile(`(?i)not supported|unsupported|does not support|not available|not enabled|is not allowed`)
)

// unsupportedCodeTool reports a 400 that names the code execution tool as
// unsupported (e.g. for this model or in this tool combination).
func unsupportedCodeTool(err error) bool {
	var apierr genai.APIError
	if !errors.As(err, &apierr) || apierr.Code != http.StatusBadRequest {
		return false
	}
	return codeToolName.MatchString(apierr.Message) && unsupportedPhrase.MatchString(apierr.Message)
}

// noMixedTools: the model refused built-in tools together with functions
// within the last hour.
func (p *Provider) noMixedTools(model string) bool { return p.codeRejected(mixedKey + model) }

func (p *Provider) markNoMixed(model string) { p.markNoCode(mixedKey + model) }

// mixedKey prefixes a model in noCode.
const mixedKey = "mixed:"

func (p *Provider) markNoCode(model string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.noCode == nil {
		p.noCode = map[string]time.Time{}
	}
	p.noCode[model] = time.Now().Add(time.Hour)
}

func (p *Provider) codeRejected(model string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.noCode[model]
	return ok && time.Now().Before(t)
}

// InlineRequestBytes caps the inline attachment bytes of one Agent Platform
// request; InlineBudgetFactor x that is reserved from the big-buffer budget
// (8 MiB -> 64 MiB of the default 96 MiB).
// InlineFileBytes is Agent Platform's limit for one inline image (7 MB).
const (
	InlineRequestBytes = 8 << 20
	InlineBudgetFactor = 8
	InlineFileBytes    = 7_000_000
)
