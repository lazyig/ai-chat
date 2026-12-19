package providertest

import (
	"context"
	"encoding/json"

	"ai-chat/internal/provider"
)

// Tools is a provider.ClientTools with one function "add" that records its
// calls and answers "sum=3" (an error for invalid JSON).
type Tools struct{ Calls []string }

func (t *Tools) Defs() []provider.ToolDef {
	return []provider.ToolDef{{Name: "add", Description: "Adds numbers.", Schema: map[string]any{
		"type": "object", "properties": map[string]any{"a": map[string]any{"type": "integer"}}, "required": []string{"a"}}}}
}

func (t *Tools) Call(ctx context.Context, use provider.ToolUse, show func(*provider.Part) bool) provider.ToolOutput {
	t.Calls = append(t.Calls, use.Name+string(use.Input))
	show(&provider.Part{Type: "mcp_call", Status: "running"})
	if !json.Valid(use.Input) {
		show(&provider.Part{Type: "mcp_call", Status: "error"})
		return provider.ToolOutput{Text: "invalid arguments", IsError: true}
	}
	show(&provider.Part{Type: "mcp_call", Status: "done"})
	return provider.ToolOutput{Text: "sum=3"}
}
