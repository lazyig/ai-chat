package google

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// Stream starts a streaming generateContent request. Attachments are
// resolved inside the stream goroutine (Stream returns at once): AI Studio
// uploads them to the Files API (cached per attachment and key, ~47h);
// Agent Platform has no Files API, so they travel inline, read from
// storage only after the big-buffer budget was granted.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("%s: no messages to send", p.name)
	}
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, fmt.Errorf("%s: unsupported role %q", p.name, m.Role)
		}
		if len(m.Attachments) > 0 && req.Files == nil {
			return nil, fmt.Errorf("%s: attachments without a file source", p.name)
		}
	}
	cfg := &genai.GenerateContentConfig{}
	if strings.TrimSpace(req.System) != "" {
		cfg.SystemInstruction = genai.NewContentFromText(req.System, genai.RoleUser)
	}
	var notice *provider.Notice
	if thinks(req.Model) {
		// Thought summaries are always requested: a long reasoning phase then
		// streams chunks (upstream activity for the idle timeout) instead of
		// silence. They are shown only with ShowThinking.
		cfg.ThinkingConfig = &genai.ThinkingConfig{IncludeThoughts: true}
		if applied := applyEffort(cfg.ThinkingConfig, req.Model, req.Effort); req.Effort != "" && applied != req.Effort {
			notice = &provider.Notice{Kind: provider.NoticeToolsEffective, Detail: map[string]any{"effort": applied, "requested_effort": req.Effort}}
		}
	} else if req.Effort != "" {
		// No thinking control below Gemini 2.5: tell the UI the effort is
		// not applied.
		notice = &provider.Notice{Kind: provider.NoticeToolsEffective, Detail: map[string]any{"effort": "", "requested_effort": req.Effort}}
	}
	caps := p.Caps(req.Model)
	if req.Tools.WebSearch && caps.WebSearch {
		cfg.Tools = append(cfg.Tools, &genai.Tool{GoogleSearch: &genai.GoogleSearch{}})
	}
	codeOn := req.Tools.CodeExecution && caps.CodeExecution
	if codeOn {
		cfg.Tools = append(cfg.Tools, &genai.Tool{CodeExecution: &genai.ToolCodeExecution{}})
	}
	builtins := len(cfg.Tools) > 0
	if req.ClientTools != nil {
		// Built-in tools next to functions work from Gemini 3 on the Gemini
		// API only (with the server-side calls in the content, which the
		// next request needs). Elsewhere the connectors win.
		if builtins && (p.vertex || version(req.Model) < 3 || p.noMixedTools(req.Model)) {
			cfg.Tools, codeOn, builtins = nil, false, false
			if notice == nil {
				notice = &provider.Notice{Kind: provider.NoticeToolsEffective, Detail: map[string]any{}}
			}
			builtinsOff(req, notice.Detail)
		}
		if builtins {
			cfg.ToolConfig = &genai.ToolConfig{IncludeServerSideToolInvocations: genai.Ptr(true)}
		}
		fns := &genai.Tool{}
		for _, d := range req.ClientTools.Defs() {
			fns.FunctionDeclarations = append(fns.FunctionDeclarations, &genai.FunctionDeclaration{Name: d.Name, Description: d.Description, ParametersJsonSchema: d.Schema})
		}
		cfg.Tools = append(cfg.Tools, fns)
	}
	if n := req.MaxTokens; n > 0 {
		cfg.MaxOutputTokens = int32(n)
	} else if p.maxTokens > 0 {
		cfg.MaxOutputTokens = int32(p.maxTokens)
	}

	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		send := func(ev provider.Event) bool {
			select {
			case ch <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if notice != nil && !send(provider.Event{Type: provider.EventNotice, Notice: notice}) {
			return
		}
		hasFiles := false
		for _, m := range req.Messages {
			hasFiles = hasFiles || len(m.Attachments) > 0
		}
		codeRetried := false
		for attempt := 0; ; attempt++ {
			contents, release, err := p.contents(ctx, req, attempt > 0)
			if err != nil {
				if ctx.Err() == nil {
					send(provider.Event{Type: provider.EventError, Err: err})
				}
				return
			}
			emitted, err := p.runStream(ctx, req, contents, cfg, send)
			release() // only now: continuation may re-serialize contents until the end
			// The combination of built-in tools and functions, or functions
			// at all, refused before any output: retry with less.
			if err != nil && !emitted && req.ClientTools != nil && ctx.Err() == nil && functionsRefused(err) {
				detail := map[string]any{}
				if builtins {
					builtins, codeOn = false, false
					p.markNoMixed(req.Model)
					builtinsOff(req, detail)
					cfg.ToolConfig = nil
					cfg.Tools = cfg.Tools[len(cfg.Tools)-1:]
				} else {
					req.ClientTools, cfg.Tools = nil, nil
					detail["connectors"] = false
				}
				slog.InfoContext(ctx, "gemini: tools not supported by the model; retrying with less", "provider", p.id, "model", req.Model,
					"err", provider.Truncate(p.redact(err.Error()), 300))
				if !send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeToolsEffective, Detail: detail}}) {
					return
				}
				attempt--
				continue
			}
			// The model does not take the code execution tool (targeted:
			// a 400 naming it as unsupported, before any output): retry
			// once without it, remember it for an hour, tell the UI.
			if err != nil && !emitted && codeOn && !codeRetried && ctx.Err() == nil && unsupportedCodeTool(err) {
				codeRetried = true
				p.markNoCode(req.Model)
				slog.InfoContext(ctx, "gemini: code execution not supported by the model; retrying without it", "provider", p.id, "model", req.Model,
					"err", provider.Truncate(p.redact(err.Error()), 300))
				cfg.Tools = slices.DeleteFunc(slices.Clone(cfg.Tools), func(t *genai.Tool) bool { return t.CodeExecution != nil })
				if len(cfg.Tools) == 0 {
					cfg.Tools = nil
				}
				if !send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeToolsEffective,
					Detail: map[string]any{"code_execution": false}}}) {
					return
				}
				attempt--
				continue
			}
			if err != nil && !emitted && attempt == 0 && hasFiles && !p.vertex && isFileError(err) {
				slog.InfoContext(ctx, "gemini: file reference rejected; uploading again", "provider", p.id, "err", provider.Truncate(p.redact(err.Error()), 300))
				continue
			}
			if err != nil && ctx.Err() == nil {
				send(provider.Event{Type: provider.EventError, Err: p.userError(ctx, err)})
			}
			return
		}
	}()
	return ch, nil
}

// CountInput counts the request's input tokens with the countTokens API
// (guest turns, design 3.3): the same contents (inline data and Files API
// references as the stream will send them) and system instruction. Guest
// requests carry no tools on Gemini (design 2.4). The Gemini Developer API
// takes no systemInstruction in countTokens: there it is counted as a
// leading user turn, with a small margin for the role framing.
// [live 확인] Files API references and inline data are counted.
func (p *Provider) CountInput(ctx context.Context, req provider.Request) (int, error) {
	if len(req.Messages) == 0 {
		return 0, fmt.Errorf("%s: no messages to count", p.name)
	}
	contents, release, err := p.contents(ctx, req, false)
	if err != nil {
		return 0, err
	}
	defer release()
	cfg := &genai.CountTokensConfig{}
	margin := 0
	if sys := strings.TrimSpace(req.System); sys != "" {
		if p.vertex {
			cfg.SystemInstruction = genai.NewContentFromText(req.System, genai.RoleUser)
		} else {
			contents = append([]*genai.Content{genai.NewContentFromText(req.System, genai.RoleUser)}, contents...)
			margin = systemFoldMargin
		}
	}
	res, err := p.client.Models.CountTokens(ctx, req.Model, contents, cfg)
	if err != nil {
		return 0, p.userError(ctx, err)
	}
	return int(res.TotalTokens) + margin, nil
}

// systemFoldMargin covers the framing difference of a system instruction
// counted as a user turn.
const systemFoldMargin = 16

// contents converts the messages. release frees the big-buffer budget of
// inline attachments (call it when the stream is over).
func (p *Provider) contents(ctx context.Context, req provider.Request, forceUpload bool) ([]*genai.Content, func(), error) {
	release := func() {}
	var inline int64
	if p.vertex {
		for _, m := range req.Messages {
			for _, a := range m.Attachments {
				inline += a.Size
			}
		}
		if inline > 0 {
			// genai serializes inline data with base64 and JSON copies:
			// about 6.5x the raw bytes at peak (design measurement), ~7.8x
			// RSS including the raw read (measured live: +52.5 MiB for a
			// 6.7 MiB image), so reserve 8x. Take the budget before reading
			// anything.
			rel, err := req.Files.Acquire(ctx, inline*InlineBudgetFactor)
			if err != nil {
				return nil, nil, err
			}
			release = sync.OnceFunc(rel)
		}
	}
	contents := make([]*genai.Content, 0, len(req.Messages))
	// One upload/read per attachment per attempt (see the Anthropic adapter:
	// a second forced upload would queue the first file for deletion while
	// this request still references it).
	resolved := map[string]*genai.Part{}
	for _, m := range req.Messages {
		var role genai.Role = genai.RoleUser
		if m.Role == "assistant" {
			role = genai.RoleModel
		}
		var parts []*genai.Part
		for _, a := range m.Attachments {
			if a.Kind == provider.AttachFile {
				// Never sent here (no container files: the API makes them
				// placeholders); Gemini code execution rejects office types.
				parts = append(parts, genai.NewPartFromText("[첨부: "+a.Name+" ("+a.MIME+") — 이 모델에서는 사용할 수 없어 생략됨]"))
				continue
			}
			if a.IsText() {
				// A file part carries no name: say which file follows.
				parts = append(parts, genai.NewPartFromText("[첨부 파일: "+a.Name+"]"))
			}
			part, ok := resolved[a.ID]
			if !ok {
				var err error
				if part, err = p.attachmentPart(ctx, req.Files, a, forceUpload); err != nil {
					release()
					return nil, nil, err
				}
				resolved[a.ID] = part
			}
			parts = append(parts, part)
		}
		if strings.TrimSpace(m.Content) != "" || len(parts) == 0 {
			parts = append(parts, genai.NewPartFromText(m.Content))
		}
		contents = append(contents, genai.NewContentFromParts(parts, role))
	}
	return contents, release, nil
}

// runStream runs one answer: a generateContent stream, and a further one
// after each round of function calls. emitted reports whether any event
// reached the consumer.
func (p *Provider) runStream(ctx context.Context, req provider.Request, contents []*genai.Content, cfg *genai.GenerateContentConfig,
	send func(provider.Event) bool) (emitted bool, err error) {
	out := func(ev provider.Event) bool {
		emitted = true
		return send(ev)
	}
	var (
		usage  provider.Usage
		finish genai.FinishReason
		next   = -1 // current app part index
		kind   string
	)
	// partIndex returns the app index for a part of kind k: a new index
	// whenever the kind changes (thought -> text -> ...).
	partIndex := func(k string) (int, bool) {
		if k == kind && next >= 0 {
			return next, false
		}
		next++
		kind = k
		return next, true
	}
	// newIndex always starts a new part (each code block, result and file
	// is its own part).
	newIndex := func(k string) int {
		next++
		kind = k
		return next
	}
	var g *grounding
	for _, t := range cfg.Tools {
		if t.GoogleSearch != nil {
			g = newGrounding(req.TurnBudget)
		}
	}
	code := newCodeParts()
	var prev provider.Usage // of the earlier responses
	for round := 1; ; round++ {
		finish = ""
		var (
			mine  []*genai.Part // the response, to send back after function calls
			calls []fnCall
		)
		sctx, tripped := provider.WatchEventLimit(ctx)
		// Leaving the range loop (return) makes the SDK close the response
		// body, which aborts the upstream request.
		// The inline budget is held until the iterator exits (the caller
		// releases it): genai's automatic continuation sends contents again,
		// serializing the inline data once more, on every continuation.
		for resp, err := range p.client.Models.GenerateContentStream(sctx, req.Model, contents, cfg) {
			if ctx.Err() != nil {
				return emitted, nil // cancelled: the consumer records the interruption
			}
			// Every chunk counts as upstream activity, including thought-only
			// and empty ones that produce no event.
			provider.NoteActivity(ctx)
			if err != nil {
				if tripped() {
					return emitted, &provider.ErrEventTooLarge{Limit: provider.GenAIEventLimit}
				}
				return emitted, err
			}
			if fb := resp.PromptFeedback; fb != nil && fb.BlockReason != "" {
				msg := fmt.Sprintf("the prompt was blocked (%s)", fb.BlockReason)
				if fb.BlockReasonMessage != "" {
					msg += ": " + fb.BlockReasonMessage
				}
				out(provider.Event{Type: provider.EventError, Err: provider.NewError(provider.KindProvider, p.name, 0, msg)})
				return true, nil
			}
			if len(resp.Candidates) > 0 {
				c := resp.Candidates[0]
				if c.Content != nil {
					for _, part := range c.Content.Parts {
						if part == nil {
							continue
						}
						if req.ClientTools != nil {
							mine = appendPart(mine, part)
							if part.FunctionCall != nil {
								calls = append(calls, fnCall{newIndex("mcp"), part.FunctionCall})
								continue
							}
						}
						if evs := code.events(part, newIndex); evs != nil {
							for _, ev := range evs {
								if !out(ev) {
									return emitted, nil
								}
							}
							continue
						}
						if part.Text == "" {
							continue
						}
						if part.Thought {
							if g != nil {
								g.addThought()
							}
							if !req.ShowThinking {
								continue
							}
							i, isNew := partIndex("thinking")
							if isNew && !out(provider.Event{Type: provider.EventPartStart, Index: i, Part: &provider.Part{Type: "thinking"}}) {
								return emitted, nil
							}
							if !out(provider.Event{Type: provider.EventPartDelta, Index: i, Text: part.Text}) {
								return emitted, nil
							}
							continue
						}
						i, _ := partIndex("text")
						if g != nil {
							g.addText(i, part.Text)
						}
						if !out(provider.Event{Type: provider.EventDelta, Index: i, Text: part.Text}) {
							return emitted, nil
						}
					}
				}
				if g != nil {
					g.merge(c.GroundingMetadata)
				}
				if c.FinishReason != "" && c.FinishReason != genai.FinishReasonUnspecified {
					finish = c.FinishReason
				}
			}
			if u := resp.UsageMetadata; u != nil {
				n := provider.Usage{
					InputTokens:     prev.InputTokens + int(u.PromptTokenCount),
					OutputTokens:    prev.OutputTokens + int(u.CandidatesTokenCount+u.ThoughtsTokenCount),
					ToolInputTokens: prev.ToolInputTokens + int(u.ToolUsePromptTokenCount),
					// The first usage carries the prompt count; the one of the
					// chunk with the finish reason is final (design 3.4).
					// With functions, further responses may follow.
					InputFinal: req.ClientTools == nil || finish != "" && len(calls) == 0,
					Final:      finish != "" && len(calls) == 0,
				}
				if n != usage {
					usage = n
					if !out(provider.Event{Type: provider.EventUsage, Usage: usage}) {
						return emitted, nil
					}
				}
			}
		}
		if ctx.Err() != nil {
			return emitted, nil
		}
		if err := p.finishError(finish); err != nil {
			out(provider.Event{Type: provider.EventError, Err: err})
			return true, nil
		}
		if len(calls) > 0 && finish != genai.FinishReasonMaxTokens {
			if round > provider.MaxToolRounds { // called although forbidden
				if out(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticePauseLimit, Detail: map[string]any{"reason": "tool_rounds"}}}) {
					out(provider.Event{Type: provider.EventDone, StopReason: provider.StopPauseLimit})
				}
				return true, nil
			}
			results := p.runFunctions(ctx, req, calls, round == provider.MaxToolRounds, out)
			if ctx.Err() != nil {
				return emitted, nil
			}
			contents = append(contents, genai.NewContentFromParts(mine, genai.RoleModel), genai.NewContentFromParts(results, genai.RoleUser))
			if round == provider.MaxToolRounds {
				c, tc := *cfg, genai.ToolConfig{}
				if cfg.ToolConfig != nil {
					tc = *cfg.ToolConfig
				}
				tc.FunctionCallingConfig = &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeNone}
				c.ToolConfig = &tc
				cfg = &c
			}
			if g != nil {
				g.nextResponse()
			}
			prev = usage
			continue
		}
		if g != nil && !g.empty() {
			// Sources (and the Search Suggestions) once the metadata is complete,
			// then each text part's citations.
			i, _ := partIndex("sources")
			if !out(provider.Event{Type: provider.EventPartEnd, Index: i, Part: g.sourcesPart()}) {
				return emitted, nil
			}
			cites := g.cites(ctx)
			if ctx.Err() != nil {
				return emitted, nil
			}
			for _, np := range g.parts {
				if cs := cites[np.appI]; np.appI >= 0 && len(cs) > 0 {
					delete(cites, np.appI)
					extra, _ := json.Marshal(map[string]any{"cites": cs})
					if !out(provider.Event{Type: provider.EventPartEnd, Index: np.appI, Part: &provider.Part{Type: "text", Extra: extra}}) {
						return emitted, nil
					}
				}
			}
		}
		out(provider.Event{Type: provider.EventDone, StopReason: strings.ToLower(string(finish))})
		return true, nil
	}
}

// finishError maps finish reasons that mean "no proper answer" to errors.
func (p *Provider) finishError(f genai.FinishReason) error {
	e := func(text string) error { return provider.NewError(provider.KindProvider, p.name, 0, text) }
	switch f {
	case genai.FinishReasonStop, genai.FinishReasonMaxTokens:
		return nil
	case "":
		// The stream ended without a finish reason. (An error object in an
		// SSE data line arrives as an APIError since genai 1.76.)
		return e("the response stream ended unexpectedly")
	case genai.FinishReasonSafety, genai.FinishReasonProhibitedContent, genai.FinishReasonBlocklist,
		genai.FinishReasonSPII, genai.FinishReasonRecitation:
		return e(fmt.Sprintf("the response was blocked (%s)", f))
	case genai.FinishReasonMalformedFunctionCall, genai.FinishReasonUnexpectedToolCall, genai.FinishReasonTooManyToolCalls:
		return e(fmt.Sprintf("the model stopped unexpectedly (%s)", f))
	}
	return nil // OTHER, LANGUAGE, ...: keep what was generated
}
