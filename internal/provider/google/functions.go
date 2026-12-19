package google

import (
	"context"
	"encoding/json"
	"errors"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// Function calling (MCP connectors): the functions are declared next to
// the built-in tools; a response with function calls is sent back as it
// came (thought signatures included), followed by the results.

// fnCall is a function call of the model and its display part index.
type fnCall struct {
	i    int
	call *genai.FunctionCall
}

// runFunctions runs the calls in order and returns their response parts.
func (p *Provider) runFunctions(ctx context.Context, req provider.Request, calls []fnCall, last bool, out func(provider.Event) bool) []*genai.Part {
	var parts []*genai.Part
	for _, c := range calls {
		args := c.call.Args
		if args == nil {
			args = map[string]any{}
		}
		in, _ := json.Marshal(args)
		r := provider.RunTool(ctx, req.ClientTools, provider.ToolUse{Name: c.call.Name, Input: in}, c.i, out)
		if ctx.Err() != nil {
			return nil
		}
		if last {
			r.Text += provider.LastToolRoundNote
		}
		key := "output"
		if r.IsError {
			key = "error"
		}
		parts = append(parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: c.call.ID, Name: c.call.Name, Response: map[string]any{key: r.Text}}})
	}
	return parts
}

// appendPart collects a response's parts for sending back. Text chunks are
// joined, except around a thought signature, which belongs to its part.
func appendPart(parts []*genai.Part, part *genai.Part) []*genai.Part {
	if n := len(parts); n > 0 && plainText(part) && plainText(parts[n-1]) && parts[n-1].Thought == part.Thought {
		joined := *parts[n-1]
		joined.Text += part.Text
		parts[n-1] = &joined
		return parts
	}
	return append(parts, part)
}

func plainText(p *genai.Part) bool {
	return p.Text != "" && len(p.ThoughtSignature) == 0 && p.FunctionCall == nil && p.InlineData == nil
}

// builtinsOff records the built-in tools the request gives up.
func builtinsOff(req provider.Request, detail map[string]any) {
	if req.Tools.WebSearch {
		detail["web_search"] = false
	}
	if req.Tools.CodeExecution {
		detail["code_execution"] = false
	}
}

// functionsRefused reports an API error saying that functions, or their
// combination with built-in tools, are not supported.
func functionsRefused(err error) bool {
	var apierr genai.APIError
	return errors.As(err, &apierr) && provider.ClientToolsRejected(apierr.Code, apierr.Message)
}
