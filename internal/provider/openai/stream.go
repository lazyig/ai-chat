package openai

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"

	"ai-chat/internal/provider"
)

// Stream starts a stateless Responses generation. Function calls are routed
// exclusively through the app's existing approval-aware ClientTools.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if len(req.Messages) == 0 {
		return nil, p.failure(0, "no messages to send")
	}
	// Defense in depth: the API layer performs the exact input reservation.
	if req.Gate != nil || req.OutputBudget > 0 || req.StepInputBound > 0 {
		if err := p.validateGuest(req); err != nil {
			return nil, err
		}
	}
	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		t := &turn{sourceIDs: map[string]int{}, sourceIndex: -1, files: map[string]bool{}, containers: map[string]bool{}, send: func(e provider.Event) bool {
			select {
			case ch <- e:
				return true
			case <-ctx.Done():
				return false
			}
		}}
		body, err := p.responseRequest(ctx, req)
		if err != nil {
			t.error(err)
			return
		}
		seenCalls := map[string]bool{}
		for round := 1; ; round++ {
			res, stop, err := p.round(ctx, body, req, t)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				t.error(err)
				return
			}
			var calls []item
			for _, raw := range res.Output {
				var it item
				if json.Unmarshal(raw, &it) != nil {
					t.error(p.failure(0, "invalid response item"))
					return
				}
				if it.Type == "function_call" {
					calls = append(calls, it)
				}
			}
			last := len(calls) == 0 || stop != ""
			if res.Usage != nil {
				t.usage.InputTokens += res.Usage.Input
				t.usage.OutputTokens += res.Usage.Output
				t.usage.InputFinal, t.usage.Final = last, last
				if !t.send(provider.Event{Type: provider.EventUsage, Usage: t.usage}) {
					return
				}
			}
			if last {
				t.send(provider.Event{Type: provider.EventDone, StopReason: stop})
				return
			}
			if req.ClientTools == nil || round > provider.MaxToolRounds || len(calls) > 32 {
				t.send(provider.Event{Type: provider.EventDone, StopReason: provider.StopPauseLimit})
				return
			}
			declared := map[string]bool{}
			for _, d := range req.ClientTools.Defs() {
				declared[d.Name] = true
			}
			input := body["input"].([]any)
			for _, raw := range res.Output {
				input = append(input, raw)
			}
			for _, call := range calls {
				if seenCalls[call.CallID] || call.CallID == "" || !declared[call.Name] || len(call.Arguments) > 1<<20 {
					t.error(p.failure(0, "invalid function call"))
					return
				}
				seenCalls[call.CallID] = true
			}
			for _, call := range calls {
				out := provider.RunTool(ctx, req.ClientTools, provider.ToolUse{Name: call.Name, Input: json.RawMessage(call.Arguments)}, t.alloc(), t.send)
				if ctx.Err() != nil {
					return
				}
				if round == provider.MaxToolRounds {
					out.Text += provider.LastToolRoundNote
				}
				input = append(input, object{"type": "function_call_output", "call_id": call.CallID, "output": out.Text})
			}
			if round == provider.MaxToolRounds {
				body["tool_choice"] = "none"
			}
			body["input"] = input
		}
	}()
	return ch, nil
}

// round uses the SDK's SSE decoder while retaining raw JSON for fields that
// are introduced before SDK code generation catches up (e.g. video).
func (p *Provider) round(ctx context.Context, body object, req provider.Request, t *turn) (response, string, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return response{}, "", p.failure(0, "could not encode request")
	}
	limit := requestLimit(req)
	if int64(len(data)) > limit {
		return response{}, "", p.failure(0, "request is too large")
	}
	stream := p.sdk.Responses.NewStreaming(ctx, responses.ResponseNewParams{}, option.WithRequestBody("application/json", data))
	defer stream.Close()
	parts := map[partKey]*partState{}
	finished := map[int]bool{}
	used := int64(0)
	part := func(key partKey) *partState {
		if ps := parts[key]; ps != nil {
			return ps
		}
		ps := &partState{index: t.alloc()}
		parts[key] = ps
		return ps
	}
	delta := func(key partKey, text string) bool {
		if text == "" {
			return true
		}
		ps, has := parts[key]
		if !has {
			ps = part(key)
			if key.kind == "thinking" && !t.send(provider.Event{Type: provider.EventPartStart, Index: ps.index, Part: &provider.Part{Type: "thinking"}}) {
				return false
			}
		}
		ps.text.WriteString(text)
		typ := provider.EventDelta
		if key.kind == "thinking" {
			typ = provider.EventPartDelta
		}
		return t.send(provider.Event{Type: typ, Index: ps.index, Text: text})
	}
	for stream.Next() {
		provider.NoteActivity(ctx)
		raw := stream.Current().RawJSON()
		used += int64(len(raw))
		if used > limit*4 {
			return response{}, "", p.failure(0, "response stream is too large")
		}
		var ev streamEvent
		if json.Unmarshal([]byte(raw), &ev) != nil {
			return response{}, "", p.failure(0, "malformed response event")
		}
		key := partKey{ev.OutputIndex, ev.ContentIndex, "text"}
		switch ev.Type {
		case "response.output_text.delta", "response.refusal.delta":
			if !delta(key, ev.Delta) {
				return response{}, "", ctx.Err()
			}
		case "response.reasoning_summary_text.delta":
			if req.ShowThinking && !delta(partKey{ev.OutputIndex, ev.SummaryIndex, "thinking"}, ev.Delta) {
				return response{}, "", ctx.Err()
			}
		case "response.output_item.added":
			if req.Tools.CodeExecution && ev.Item.Type == "code_interpreter_call" && containerIDPattern.MatchString(ev.Item.ContainerID) {
				t.containers[ev.Item.ContainerID] = true
			}
			switch ev.Item.Type {
			case "web_search_call", "video_read_call":
				ps := part(partKey{ev.OutputIndex, 0, "tool_call"})
				if !t.part(ps.index, "tool_call", "running", object{"tool": strings.TrimSuffix(ev.Item.Type, "_call")}) {
					return response{}, "", ctx.Err()
				}
			}
		case "response.output_item.done":
			if finished[ev.OutputIndex] {
				continue
			}
			finished[ev.OutputIndex] = true
			switch ev.Item.Type {
			case "message":
				for n, c := range ev.Item.Content {
					if c.Type != "output_text" && c.Type != "refusal" {
						continue
					}
					k := partKey{ev.OutputIndex, n, "text"}
					txt := c.Text
					if c.Type == "refusal" {
						txt = c.Refusal
					}
					ps := parts[k]
					if ps == nil {
						if !delta(k, txt) {
							return response{}, "", ctx.Err()
						}
						ps = parts[k]
					}
					if ps != nil && (!t.annotations(ps.index, txt, c.Annotations) || !p.recoverSandboxFiles(ctx, t, txt, c.Annotations)) {
						return response{}, "", ctx.Err()
					}
				}
			case "reasoning":
				if req.ShowThinking {
					for n, s := range ev.Item.Summary {
						k := partKey{ev.OutputIndex, n, "thinking"}
						if parts[k] == nil && !delta(k, s.Text) {
							return response{}, "", ctx.Err()
						}
						if ps := parts[k]; ps != nil && !t.send(provider.Event{Type: provider.EventPartEnd, Index: ps.index, Part: &provider.Part{Type: "thinking", Status: "done", Text: ps.text.String()}}) {
							return response{}, "", ctx.Err()
						}
					}
				}
			case "web_search_call", "video_read_call":
				ps := part(partKey{ev.OutputIndex, 0, "tool_call"})
				if !t.part(ps.index, "tool_call", "done", object{"tool": strings.TrimSuffix(ev.Item.Type, "_call"), "input": object{"query": ev.Item.Action.Query}}) {
					return response{}, "", ctx.Err()
				}
			case "code_interpreter_call":
				if req.Tools.CodeExecution && containerIDPattern.MatchString(ev.Item.ContainerID) {
					t.containers[ev.Item.ContainerID] = true
				}
				i := t.alloc()
				if !t.part(i, "code", "done", object{"language": "python", "tool": "python", "code": provider.Clip(ev.Item.Code, 64<<10)}) {
					return response{}, "", ctx.Err()
				}
				var logs strings.Builder
				for _, o := range ev.Item.Outputs {
					if o.Type == "logs" {
						logs.WriteString(o.Logs)
					}
				}
				outcome := "ok"
				if ev.Item.Status == "failed" || ev.Item.Status == "incomplete" {
					outcome = "failed"
				}
				if !t.part(t.alloc(), "code_result", "", object{"code_i": i, "outcome": outcome, "stdout": provider.Clip(logs.String(), 64<<10)}) {
					return response{}, "", ctx.Err()
				}
			}
		case "response.completed":
			return ev.Response, "", nil
		case "response.incomplete":
			if ev.Response.Incomplete.Reason == "max_output_tokens" {
				return ev.Response, provider.StopMaxTokens, nil
			}
			return ev.Response, "", p.failure(0, "response incomplete")
		case "response.failed", "error":
			return ev.Response, "", p.failure(0, "OpenAI reported a failed response")
		}
	}
	if ctx.Err() != nil {
		return response{}, "", ctx.Err()
	}
	if err := stream.Err(); err != nil {
		return response{}, "", p.streamError(err)
	}
	return response{}, "", p.failure(0, "response stream ended unexpectedly")
}

// requestLimit bounds serialized body and SDK output buffering.
func requestLimit(req provider.Request) int64 {
	if req.TurnBudget > 0 {
		return req.TurnBudget
	}
	return 8 << 20
}
