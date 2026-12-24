package openai

import (
	"context"
	"encoding/json"

	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"

	"ai-chat/internal/provider"
)

// OutputLimit reports each currently supported model's documented 128K
// maximum generated tokens, including hidden reasoning tokens.
func (p *Provider) OutputLimit(model string) int64 {
	for _, m := range supportedModels {
		if m.ID == model {
			return 128000
		}
	}
	return 0
}

// validateGuest restricts billed guest requests to exactly countable
// inputs. Hosted tools have additional fees and can grow their context
// within a response; they are not covered by the guest reservation yet.
func (p *Provider) validateGuest(req provider.Request) error {
	if req.OutputBudget <= 0 || req.MaxTokens <= 0 || req.MaxTokens > req.OutputBudget ||
		req.StepInputBound != 0 || req.ToolStepLimit != 0 ||
		req.Tools.WebSearch || req.Tools.WebFetch || req.Tools.CodeExecution ||
		req.ClientTools != nil || req.Fast || p.OutputLimit(req.Model) == 0 ||
		int64(req.MaxTokens) > p.OutputLimit(req.Model) {
		return p.failure(0, "guest request exceeds supported quota controls")
	}
	for _, m := range req.Messages {
		for _, a := range m.Attachments {
			if !a.IsText() || a.Container || a.ContainerOnly {
				return provider.NewError(provider.KindAttachment, p.Name(), 0, "guest requests support only text attachments")
			}
		}
	}
	return nil
}

// CountInput calls the official Responses input-token endpoint using the
// same model, input items, instructions and reasoning settings as generation.
// Its result includes message framing. Output-only settings are excluded,
// as required by the API. The API layer reserves this exact number before
// dispatch; no character-estimate fallback is permitted for OpenAI guests.
func (p *Provider) CountInput(ctx context.Context, req provider.Request) (int, error) {
	if err := p.validateGuest(req); err != nil {
		return 0, err
	}
	body, err := p.responseRequest(ctx, req)
	if err != nil {
		return 0, err
	}
	for _, field := range []string{"stream", "store", "max_output_tokens", "include"} {
		delete(body, field)
	}
	data, err := json.Marshal(body)
	if err != nil {
		return 0, p.failure(0, "could not encode input count request")
	}
	if int64(len(data)) > requestLimit(req) {
		return 0, p.failure(0, "request is too large")
	}
	res, err := p.sdk.Responses.InputTokens.Count(ctx, responses.InputTokenCountParams{}, option.WithRequestBody("application/json", data))
	if err != nil {
		return 0, p.streamError(err)
	}
	if res == nil || res.InputTokens <= 0 || res.InputTokens > 2_000_000 {
		return 0, p.failure(0, "invalid input token count")
	}
	return int(res.InputTokens), nil
}

var _ provider.InputCounter = (*Provider)(nil)
var _ provider.OutputLimiter = (*Provider)(nil)
