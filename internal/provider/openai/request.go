package openai

import (
	"context"
	"fmt"
	"io"

	"ai-chat/internal/provider"
)

type object = map[string]any

// responseRequest builds explicit Responses input items. Binary content is
// uploaded through the provider's account-scoped file cache. No response ID
// or container ID from an earlier turn is used (including edits/regenerates).
func (p *Provider) responseRequest(ctx context.Context, req provider.Request) (object, error) {
	caps := p.Caps(req.Model)
	var input []any
	var containerFiles []string
	video := false
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, p.failure(0, "unsupported message role")
		}
		if m.Role == "assistant" {
			input = append(input, object{"role": "assistant", "content": m.Content})
			continue
		}
		var parts []object
		for _, a := range m.Attachments {
			if limit := caps.FileLimit(a.Kind); limit > 0 && a.Size > limit {
				return nil, provider.NewError(provider.KindAttachment, p.Name(), 0, "attachment exceeds the model file limit")
			}
			if req.Files == nil || !caps.SupportsKind(a.MIME, a.Kind) {
				return nil, provider.NewError(provider.KindAttachment, p.Name(), 0, "unsupported attachment")
			}
			var id string
			if a.Kind != provider.AttachText || a.Container {
				var err error
				id, err = p.upload(ctx, req.Files, a)
				if err != nil {
					return nil, err
				}
			}
			if a.Container && req.Tools.CodeExecution {
				containerFiles = append(containerFiles, id)
			}
			if a.ContainerOnly {
				if !req.Tools.CodeExecution {
					return nil, provider.NewError(provider.KindAttachment, p.Name(), 0, "code execution required for attachment")
				}
				continue
			}
			switch a.Kind {
			case provider.AttachText:
				rc, err := req.Files.Open(ctx, a.ID)
				if err != nil {
					return nil, provider.NewError(provider.KindAttachment, p.Name(), 0, "attachment could not be read")
				}
				b, err := io.ReadAll(io.LimitReader(rc, a.Size+1))
				rc.Close()
				if err != nil || int64(len(b)) != a.Size {
					return nil, provider.NewError(provider.KindAttachment, p.Name(), 0, "attachment could not be read")
				}
				parts = append(parts, object{"type": "input_text", "text": fmt.Sprintf("File %q:\n%s", a.Name, b)})
			case provider.AttachImage:
				parts = append(parts, object{"type": "input_image", "file_id": id, "detail": "auto"})
			case provider.AttachAudio:
				parts = append(parts, object{"type": "input_audio", "file_id": id})
			case provider.AttachVideo:
				video = true
				parts = append(parts, object{"type": "input_video_reference", "execution": "server", "file_id": id})
			case provider.AttachPDF:
				parts = append(parts, object{"type": "input_file", "file_id": id})
			case provider.AttachFile:
				return nil, provider.NewError(provider.KindAttachment, p.Name(), 0, "code execution required for attachment")
			}
		}
		if m.Content != "" {
			parts = append(parts, object{"type": "input_text", "text": m.Content})
		}
		if len(parts) == 0 && len(containerFiles) > 0 {
			parts = append(parts, object{"type": "input_text", "text": "Use the attached files in the code execution environment."})
		}
		if len(parts) > 0 {
			input = append(input, object{"role": "user", "content": parts})
		}
	}
	if len(input) == 0 {
		return nil, p.failure(0, "no messages to send")
	}
	body := object{"model": req.Model, "stream": true, "store": false, "input": input}
	if req.System != "" {
		body["instructions"] = req.System
	}
	if n := req.MaxTokens; n > 0 {
		body["max_output_tokens"] = n
	} else if p.maxTokens > 0 {
		body["max_output_tokens"] = p.maxTokens
	}
	var tools []object
	if req.Tools.WebSearch && caps.WebSearch {
		tools = append(tools, object{"type": "web_search"})
		n := p.webSearchMax
		if req.Tools.WebSearchMaxUses > 0 {
			n = req.Tools.WebSearchMaxUses
		}
		if n > 0 {
			body["max_tool_calls"] = n
		}
	}
	if req.Tools.CodeExecution && caps.CodeExecution {
		container := object{"type": "auto"}
		if len(containerFiles) > 0 {
			container["file_ids"] = containerFiles
		}
		tools = append(tools, object{"type": "code_interpreter", "container": container})
		body["include"] = []string{"code_interpreter_call.outputs"}
	}
	if video {
		tools = append(tools, object{"type": "video_read", "execution": "server"})
	}
	// Responses exposes a shared server-tool limit, not one cap per tool.
	if _, ok := body["max_tool_calls"]; !ok && len(tools) > 0 {
		body["max_tool_calls"] = provider.MaxToolRounds
	}
	if req.ClientTools != nil && caps.ClientTools {
		for _, d := range req.ClientTools.Defs() {
			tools = append(tools, object{"type": "function", "name": d.Name, "description": d.Description, "parameters": d.Schema, "strict": false})
		}
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if caps.ThinkingDisplay {
		reasoning := object{}
		if effort := provider.NearestEffort(req.Effort, caps.Efforts); effort != "" {
			if effort == provider.EffortMax && req.Model == "gpt-5.2" {
				effort = "xhigh"
			}
			reasoning["effort"] = effort
		}
		if req.ShowThinking {
			reasoning["summary"] = "auto"
		}
		if len(reasoning) > 0 {
			body["reasoning"] = reasoning
		}
		include, _ := body["include"].([]string)
		body["include"] = append(include, "reasoning.encrypted_content")
	}
	return body, nil
}
