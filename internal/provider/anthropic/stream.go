package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/param"

	"ai-chat/internal/provider"
)

// Stream starts a streaming Messages API request (Beta Messages: adaptive
// thinking with block binding, effort, file blocks, server tools). Attachments
// are uploaded to the Files API (cached per attachment and API key) inside
// the stream goroutine, so Stream returns at once and the upload counts as
// upstream activity.
//
// One logical turn may take several requests: a pause_turn response (the
// server-side tool loop paused) is continued with the accumulated assistant
// content, at most PauseTurnMax times. Completed answers come with their raw
// response frames (EventDone.Raw) for exact re-sending later.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if len(req.Messages) == 0 {
		return nil, errors.New("anthropic: no messages to send")
	}
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, fmt.Errorf("anthropic: unsupported role %q", m.Role)
		}
		if len(m.Attachments) > 0 && req.Files == nil {
			return nil, errors.New("anthropic: attachments without a file source")
		}
	}
	caps := p.Caps(req.Model)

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
		notice := func(detail map[string]any) bool {
			return send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeToolsEffective, Detail: detail}})
		}
		effort := mapEffort(req.Effort, p.capsWithMarker(req.Model))
		if req.Effort != "" && string(effort) != req.Effort {
			applied := string(effort)
			if applied == string(sdk.BetaOutputConfigEffortXhigh) {
				applied = provider.EffortMax
			}
			if applied != req.Effort && !notice(map[string]any{"effort": applied, "requested_effort": req.Effort}) {
				return
			}
		}
		hasFiles := false
		for _, m := range req.Messages {
			hasFiles = hasFiles || len(m.Attachments) > 0
		}
		o := p.initialOpts(req, caps, effort)
		if d := toolsNotice(req, caps, o.tools); d != nil && !notice(d) {
			return
		}
		canThink := o.canThink
		fileRetried, paramRetried, searchRetried, fetchRetried, rawRetried, containerRetried := false, false, false, false, false, false
		codeRetried := false
		reported := map[string]bool{} // attachments already in an omitted notice
		for {
			o.omitted = map[string]provider.OmittedItem{}
			params, err := p.buildParams(ctx, req, o)
			if err != nil {
				if ctx.Err() == nil {
					send(provider.Event{Type: provider.EventError, Err: err})
				}
				return
			}
			var items []any
			for id, it := range o.omitted {
				if !reported[id] {
					reported[id] = true
					items = append(items, it)
				}
			}
			if len(items) > 0 && !send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{
				Kind: provider.NoticeAttachmentsOmitted, Detail: map[string]any{"items": items}}}) {
				return
			}
			emitted, err := p.runTurn(ctx, req, params, o, send)
			if err != nil && !emitted && ctx.Err() == nil {
				// The reused container expired or is unknown: start a fresh
				// one, once (never a capability change).
				if params.Container.OfString.Valid() && !containerRetried && containerError(err) {
					containerRetried = true
					slog.InfoContext(ctx, "anthropic: code execution container rejected; retrying without it", "model", req.Model, "err", p.logErr(err))
					o.container = ""
					continue
				}
				// A file id inside re-sent raw frames (a generated file of an
				// earlier answer) that the API no longer knows: uploading
				// again cannot change it, so send text projections instead,
				// once. A file error naming no id goes the same way when the
				// re-sent frames hold file ids or the uploads were already
				// renewed (otherwise uploads are renewed first).
				rejected := rejectedFileIDs(err)
				inReplay := false
				for _, id := range rejected {
					inReplay = inReplay || o.replay.fileIDs[id]
				}
				if isFileError(err) && len(o.replay.msgs) > 0 && !rawRetried &&
					(inReplay || len(rejected) == 0 && (len(o.replay.fileIDs) > 0 || fileRetried || !hasFiles)) {
					rawRetried = true
					slog.InfoContext(ctx, "anthropic: a re-sent file reference was rejected; using text", "model", req.Model, "err", p.logErr(err))
					o.replay = replay{}
					o.thinking = canThink && req.ShowThinking && !p.paramsUnsupported(req.Model)
					continue
				}
				// A cached file the API no longer knows (deleted, expired
				// early, other workspace): upload it again, once (not for a
				// reference that only re-sent frames hold).
				if hasFiles && !fileRetried && isFileError(err) && !(inReplay && allIn(rejected, o.replay.fileIDs)) {
					fileRetried = true
					if o.stale = rejectedFileIDs(err); len(o.stale) == 0 {
						o.reuploadAll = true
					}
					slog.InfoContext(ctx, "anthropic: file reference rejected; uploading again", "err", p.logErr(err))
					continue
				}
				// Re-sent response content was refused (an error about a
				// messages.* path or replayed block types), or the request
				// is too long with it: send text projections instead, once.
				// Checked first, so a replay error never disables model
				// capabilities.
				if len(o.replay.msgs) > 0 && !rawRetried && (replayPathError(err) || rawRejected(err) || isContextTooLong(err)) {
					rawRetried = true
					slog.WarnContext(ctx, "anthropic: re-sent response content rejected; using text", "model", req.Model, "err", p.logErr(err))
					o.replay = replay{}
					o.thinking = canThink && req.ShowThinking && !p.paramsUnsupported(req.Model)
					continue
				}
				// Only top-level parameter errors may change capabilities.
				if !replayPathError(err) {
					// The model rejects the thinking/effort parameters (the
					// static capability table guessed wrong): retry once
					// without them and remember it for an hour.
					if !paramRetried && (o.thinking || o.effort != "") && isUnsupportedParam(err) {
						paramRetried = true
						p.markUnsupported(req.Model)
						slog.InfoContext(ctx, "anthropic: thinking/effort not supported by the model; retrying without", "model", req.Model, "err", p.logErr(err))
						if o.effort != "" && !notice(map[string]any{"effort": "", "requested_effort": req.Effort}) {
							return
						}
						o.thinking, o.effort, o.canThink = false, "", false
						continue
					}
					// A tool variant the model does not take (dynamic
					// filtering / allowed_callers, web fetch): only that
					// feature goes, before anything was shown; search and
					// fetch fall back independently, once each; remembered
					// for an hour.
					if fb, ok := unsupportedTool(err, o.tools); ok && (fb.basicSearch && !searchRetried || fb.noFetch && !fetchRetried || fb.noCode && !codeRetried) {
						searchRetried = searchRetried || fb.basicSearch
						fetchRetried = fetchRetried || fb.noFetch
						codeRetried = codeRetried || fb.noCode
						p.rememberToolFallback(req.Model, fb)
						slog.InfoContext(ctx, "anthropic: server tool variant not supported; retrying without it", "model", req.Model,
							"basic_search", fb.basicSearch, "no_fetch", fb.noFetch, "no_code", fb.noCode, "err", p.logErr(err))
						o.tools = p.toolsFor(req, caps)
						if d := toolsNotice(req, caps, o.tools); d != nil && !notice(d) {
							return
						}
						continue
					}
				}
			}
			if err != nil && ctx.Err() == nil {
				send(provider.Event{Type: provider.EventError, Err: p.userError(ctx, err)})
			}
			return
		}
	}()
	return ch, nil
}

// initialOpts are the first attempt's choices for req (Stream and
// CountInput build the same request).
func (p *Provider) initialOpts(req provider.Request, caps provider.Capabilities, effort sdk.BetaOutputConfigEffort) buildOpts {
	rp := p.prepareReplay(req)
	// Adaptive thinking (with block binding) is sent to show thinking,
	// and whenever re-sent answers carry thinking blocks: the binding
	// then decides what happens to blocks that no longer match their
	// conversation (drop_block instead of a 400). Otherwise the model's
	// own default applies (Phase A, design 13.7 #7).
	canThink := caps.ThinkingDisplay
	o := buildOpts{effort: effort, fast: req.Fast && caps.Fast, thinking: canThink && (req.ShowThinking || len(rp.msgs) > 0 && rp.hasThinking),
		canThink: canThink, display: req.ShowThinking, tools: p.toolsFor(req, caps), replay: rp}
	// The code execution container to reuse: the latest stored answer's
	// (the API's choice), else the latest re-sent one's while it lives.
	o.container = req.Container
	if c := rp.container; o.container == "" && c != nil && time.Until(c.ExpiresAt) > time.Minute {
		o.container = c.ID
	}
	if req.FreshContainer {
		o.container = ""
	}
	return o
}

// runTurn runs one logical turn: the request and its pause_turn
// continuations. emitted reports whether any event reached the consumer
// (then a retry would duplicate output).
func (p *Provider) runTurn(ctx context.Context, req provider.Request, params sdk.BetaMessageNewParams, o buildOpts,
	send func(provider.Event) bool) (emitted bool, err error) {
	out := func(ev provider.Event) bool {
		emitted = true
		return send(ev)
	}
	t := newTurnState()
	t.code = o.tools.code
	base := params.Messages
	for {
		res, err := p.runFrame(ctx, req, params, t, out)
		if err != nil || res.ended {
			return emitted, err
		}
		if res.abort != "" {
			// A guest bound cut the request: not continued, usage not final
			// (settled from the reservation).
			slog.InfoContext(ctx, "anthropic: request cut by a guest bound", "model", req.Model, "reason", res.abort, "tool_calls", t.toolCalls)
			if !out(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticePauseLimit,
				Detail: map[string]any{"continuations": t.frame, "reason": res.abort}}}) {
				return true, nil
			}
			out(provider.Event{Type: provider.EventDone, StopReason: provider.StopPauseLimit})
			return true, nil
		}
		toolUse := res.stop == string(sdk.StopReasonToolUse) && req.ClientTools != nil && len(res.calls) > 0
		if res.stop != string(sdk.StopReasonPauseTurn) && !toolUse {
			if err := stopReasonError(res.stop); err != nil {
				out(provider.Event{Type: provider.EventError, Err: err})
				return true, nil
			}
			ev := provider.Event{Type: provider.EventDone, StopReason: res.stop}
			if res.stop == string(sdk.StopReasonEndTurn) || res.stop == string(sdk.StopReasonStopSequence) {
				ev.Raw = p.rawOf(req.Model, t)
			}
			out(ev)
			return true, nil
		}
		if toolUse && !t.rawDropped && t.rounds < provider.MaxToolRounds {
			// Run the calls and continue with their results. Without the
			// frames the answer cannot be continued (handled below).
			t.rounds++
			if !p.runClientTools(ctx, req, res.calls, t, out) {
				return true, nil
			}
			if t.rounds == provider.MaxToolRounds {
				params.ToolChoice = sdk.BetaToolChoiceUnionParam{OfNone: &sdk.BetaToolChoiceNoneParam{}}
			}
		}
		// pause_turn: continue with everything produced so far as the
		// assistant turn (no extra user message), in the returned container,
		// with the tool uses left for the logical turn.
		// Can it go on? Not past the continuation cap, not without the
		// frames (dropped over the turn budget), and not with a tool whose
		// uses are exhausted: max_uses is per request, so declaring it again
		// would grant more uses, and dropping a tool whose calls are in the
		// re-sent frames is not documented to work.
		stop, reason := "", ""
		switch {
		case t.rawDropped:
			stop, reason = provider.StopPauseTooLarge, "too_large"
		case toolUse && t.frames[len(t.frames)-1].Results == nil:
			stop, reason = provider.StopPauseLimit, "tool_rounds"
		case toolUse:
		case t.pauses+1 > p.pauseMax:
			stop, reason = provider.StopPauseLimit, "continuations"
		case o.tools.search && t.searches >= o.tools.searchMax, o.tools.fetch && t.fetches >= o.tools.fetchMax:
			stop, reason = provider.StopPauseLimit, "tool_quota"
		case req.Gate != nil && t.frame+1 > req.MaxContinuations:
			stop, reason = provider.StopPauseLimit, "quota"
		case req.OutputBudget > 0 && req.OutputBudget-t.usage.OutputTokens < minContinuationOutput:
			// Not enough output budget left for another frame: end as cut at
			// the output limit (every frame's usage is final).
			slog.InfoContext(ctx, "anthropic: paused tool run not continued", "model", req.Model, "reason", "output_budget", "continuations", t.frame)
			t.final = true
			if !out(provider.Event{Type: provider.EventUsage, Usage: t.usageEvent(provider.Usage{})}) {
				return true, nil
			}
			out(provider.Event{Type: provider.EventDone, StopReason: provider.StopMaxTokens})
			return true, nil
		}
		if stop == "" && req.Gate != nil {
			// Reserve the next request's input before sending it: the
			// previous frame's exact input plus the bytes of the blocks
			// re-sent on top of it (a token is at least one byte). An
			// unknown input cannot be bounded: do not continue.
			added := 0
			if n := len(t.frames); n > 0 {
				for _, b := range t.frames[n-1].Blocks {
					added += len(b) + 1
				}
			}
			if !t.lastInputKnown {
				stop, reason = provider.StopPauseLimit, "quota"
			} else {
				c := provider.Continuation{Frame: t.frame + 1, InputBound: t.lastInput + added + continuationSlack,
					InputSoFar: t.usage.InputTokens, StepsLeft: max(0, req.ToolStepLimit-t.toolCalls),
					OutputSoFar: t.usage.OutputTokens, SearchesSoFar: int(t.searches), FetchesSoFar: int(t.fetches)}
				if gerr := req.Gate(ctx, c); gerr != nil {
					if ctx.Err() != nil {
						return true, nil
					}
					slog.InfoContext(ctx, "anthropic: continuation refused by the gate", "model", req.Model, "frame", c.Frame, "err", gerr)
					stop, reason = provider.StopPauseLimit, "quota"
				}
			}
		}
		if stop != "" {
			slog.InfoContext(ctx, "anthropic: paused tool run not continued", "model", req.Model, "reason", reason, "continuations", t.frame)
			// Every frame's final usage is known and no frame follows.
			t.final = true
			if !out(provider.Event{Type: provider.EventUsage, Usage: t.usageEvent(provider.Usage{})}) {
				return true, nil
			}
			if !out(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticePauseLimit,
				Detail: map[string]any{"continuations": t.frame, "reason": reason}}}) {
				return true, nil
			}
			out(provider.Event{Type: provider.EventDone, StopReason: stop})
			return true, nil
		}
		turn, err := frameMessages(t.frames)
		if err != nil {
			return emitted, err
		}
		params.Messages = append(append(make([]sdk.BetaMessageParam, 0, len(base)+len(turn)), base...), turn...)
		if res.container != "" {
			params.Container = sdk.BetaMessageNewParamsContainerUnion{OfString: param.NewOpt(res.container)}
		}
		if tp := toolParams(o.tools, o.tools.searchMax-t.searches, o.tools.fetchMax-t.fetches); len(tp) > 0 {
			params.Tools = tp
		}
		if req.OutputBudget > 0 {
			params.MaxTokens = min(params.MaxTokens, int64(req.OutputBudget-t.usage.OutputTokens))
		}
		// The continuation re-sends this turn's own thinking blocks: bind
		// them even if the turn started without thinking parameters.
		if o.canThink && framesHaveThinking(t.frames) {
			setThinking(&params, o.display)
		}
		if !toolUse {
			t.pauses++
		}
		t.frame++
	}
}

// rawOf is the provider_raw of a finished turn (nil if dropped).
func (p *Provider) rawOf(model string, t *turnState) []byte {
	if t.rawDropped || len(t.frames) == 0 {
		return nil
	}
	v := rawVersion
	if t.rounds > 0 {
		v = rawVersionClient
	}
	b, err := json.Marshal(rawEnvelope{V: v, Provider: "anthropic", Account: provider.Account(p.apiKey), Model: model, Frames: t.frames})
	if err != nil {
		return nil
	}
	return b
}

// runClientTools runs the calls of the last frame in order and records
// their results in it; false = the consumer is gone.
func (p *Provider) runClientTools(ctx context.Context, req provider.Request, calls []*clientCall, t *turnState, out func(provider.Event) bool) bool {
	f := &t.frames[len(t.frames)-1]
	for _, c := range calls {
		r := provider.RunTool(ctx, req.ClientTools, provider.ToolUse{Name: c.name, Input: c.input}, c.i, out)
		if ctx.Err() != nil {
			return false
		}
		if t.rounds == provider.MaxToolRounds {
			r.Text += provider.LastToolRoundNote
		}
		b, err := json.Marshal(sdk.NewBetaToolResultTextBlockParam(c.id, r.Text, r.IsError))
		if err != nil {
			return false
		}
		f.Results = append(f.Results, b)
		t.rawBytes += int64(len(b))
	}
	return true
}

// frameResult is how one request (frame) ended.
type frameResult struct {
	stop      string
	container string
	// abort: the request was cut by a guest bound (input_budget,
	// binary_fetch, tool_steps); the turn ends as pause_limit.
	abort string
	// calls are the frame's client tool calls, in order.
	calls []*clientCall
	// ended: a terminal event was already sent (or the consumer is gone).
	ended bool
}

// runFrame runs one Messages request of a turn.
func (p *Provider) runFrame(ctx context.Context, req provider.Request, params sdk.BetaMessageNewParams, t *turnState,
	out func(provider.Event) bool) (res frameResult, err error) {
	// NewStreaming sends the request synchronously, including the SDK's
	// retries and their waits, so it must run here and not on the caller's
	// goroutine: the caller's heartbeat/lease loop has to keep running
	// meanwhile. HTTP errors (401, 429, ...) surface as stream.Err().
	stream := p.client.Beta.Messages.NewStreaming(ctx, params)
	defer stream.Close() // closes the response body -> aborts the upstream request
	ended := frameResult{ended: true}
	var (
		frameUsage provider.Usage
		stopped    bool
		acc        sdk.BetaMessage
		accOK      = !t.rawDropped
		calls      = map[int64]*toolCall{}   // block index -> server tool call
		codes      = map[int64]*codeCall{}   // block index -> code execution call
		overflow   = map[int64]bool{}        // block index -> code input over the buffer
		inputs     = map[int64][]byte{}      // block index -> streamed input JSON
		texts      = map[int64]*textBlock{}  // block index -> text block
		clients    = map[int64]*clientCall{} // block index -> client tool call
		searches   int64
		fetches    int64
	)
	inputKnown := false
	// Guest step bound: the frame's first input plus everything streamed
	// since (tool results, generated text/thinking/tool input) estimates
	// the next sampling step's context (a token is at least one byte). It
	// is checked where a new step begins: at a server tool call or result
	// (a plain answer never starts another step).
	var startInput, streamed int
	cut := func(reason string) (frameResult, error) {
		res.abort = reason
		return res, nil
	}
	overBudget := func() bool {
		return req.StepInputBound > 0 && startInput+streamed > req.StepInputBound
	}
	usage := func() provider.Usage {
		return t.usageEvent(provider.Usage{InputTokens: frameUsage.InputTokens, OutputTokens: frameUsage.OutputTokens,
			WebSearches: int(searches), WebFetches: int(fetches), InputFinal: inputKnown && t.inputFinal, Speed: frameUsage.Speed})
	}
	for stream.Next() {
		cur := stream.Current()
		if accOK {
			// Raw frames count against the turn budget; past it they are
			// dropped (the answer is then re-sent as text later).
			t.rawBytes += int64(len(cur.RawJSON()))
			if req.TurnBudget > 0 && t.rawBytes > req.TurnBudget {
				accOK, t.rawDropped, acc = false, true, sdk.BetaMessage{}
			} else if aerr := acc.Accumulate(cur); aerr != nil {
				slog.WarnContext(ctx, "anthropic: cannot accumulate the response; raw frames dropped", "err", aerr)
				accOK, t.rawDropped, acc = false, true, sdk.BetaMessage{}
			}
		}
		switch ev := cur.AsAny().(type) {
		case sdk.BetaRawMessageStartEvent:
			u := ev.Message.Usage
			frameUsage.InputTokens = int(u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens)
			frameUsage.OutputTokens = int(u.OutputTokens)
			frameUsage.Speed = speedOr(string(u.Speed), frameUsage.Speed)
			inputKnown = true
			startInput = frameUsage.InputTokens
			if ev.Message.Container.ID != "" {
				res.container = ev.Message.Container.ID
			}
			if n := len(ev.Message.InputTransformations); n > 0 {
				slog.DebugContext(ctx, "anthropic input transformations", "count", n, "raw", provider.Truncate(ev.Message.JSON.InputTransformations.Raw(), 500))
			}
			if !out(provider.Event{Type: provider.EventUsage, Usage: usage()}) {
				return ended, nil
			}
		case sdk.BetaRawContentBlockStartEvent:
			cb := ev.ContentBlock
			switch cb.Type {
			case "server_tool_use", "web_search_tool_result", "web_fetch_tool_result",
				"bash_code_execution_tool_result", "text_editor_code_execution_tool_result", "code_execution_tool_result":
				if cb.Type == "server_tool_use" {
					t.toolCalls++
					if req.ToolStepLimit > 0 && t.toolCalls > req.ToolStepLimit {
						return cut("tool_steps")
					}
				} else {
					raw := cb.RawJSON()
					streamed += len(raw)
					if req.StepInputBound > 0 && cb.Type == "web_fetch_tool_result" && binaryDocument(raw) {
						return cut("binary_fetch")
					}
				}
				if overBudget() {
					return cut("input_budget")
				}
			}
			switch cb.Type {
			case "server_tool_use":
				if isCodeTool(cb.Name) && t.code {
					i, _ := t.assign(ev.Index)
					c := newCodeCall(i, cb.Name)
					codes[ev.Index] = c
					t.codes[cb.ID] = c
					if !out(provider.Event{Type: provider.EventPartStart, Index: i, Part: c.part()}) {
						return ended, nil
					}
					continue
				}
				if cb.Name != "web_search" && cb.Name != "web_fetch" {
					t.skip()
					continue // code execution under the hood (dynamic filtering): raw only
				}
				i, _ := t.assign(ev.Index)
				c := &toolCall{i: i, name: cb.Name, status: "running"}
				calls[ev.Index] = c
				t.tools[cb.ID] = c
				if !out(provider.Event{Type: provider.EventPartStart, Index: i, Part: c.part()}) {
					return ended, nil
				}
			case "tool_use":
				i, _ := t.assign(ev.Index)
				c := &clientCall{i: i, id: cb.ID, name: cb.Name}
				clients[ev.Index] = c
				res.calls = append(res.calls, c)
			case "web_search_tool_result", "web_fetch_tool_result":
				call, changed := t.applyResult(cb.Type, []byte(cb.RawJSON()))
				if call != nil && !out(provider.Event{Type: provider.EventPartEnd, Index: call.i, Part: call.part()}) {
					return ended, nil
				}
				if changed && !t.emitSources(out) {
					return ended, nil
				}
			case "bash_code_execution_tool_result", "text_editor_code_execution_tool_result", "code_execution_tool_result":
				var r toolResult
				_ = json.Unmarshal([]byte(cb.RawJSON()), &r)
				c := t.codes[r.ToolUseID]
				if c == nil {
					continue // not shown (dynamic filtering) or unknown call
				}
				i, _ := t.assign(ev.Index)
				part, files := codeResult(c, []byte(cb.RawJSON()))
				c.status = "done"
				if !out(provider.Event{Type: provider.EventPartEnd, Index: c.i, Part: c.part()}) ||
					!out(provider.Event{Type: provider.EventPartEnd, Index: i, Part: part}) {
					return ended, nil
				}
				for _, id := range files {
					if !out(provider.Event{Type: provider.EventFile, Index: i, File: &provider.GeneratedFile{ProviderFile: id, Account: provider.Account(p.apiKey)}}) {
						return ended, nil
					}
				}
			case "text":
				texts[ev.Index] = &textBlock{}
			case "thinking", "redacted_thinking":
				t.skip() // until its text is shown
			}
		case sdk.BetaRawContentBlockDeltaEvent:
			switch d := ev.Delta.AsAny().(type) {
			case sdk.BetaTextDelta:
				if d.Text == "" {
					continue
				}
				streamed += len(d.Text)
				i, sep := t.startText(ev.Index)
				text := sep + d.Text
				if tb := texts[ev.Index]; tb != nil {
					tb.text = append(tb.text, text...)
				}
				if !out(provider.Event{Type: provider.EventDelta, Index: i, Text: text}) {
					return ended, nil
				}
			case sdk.BetaThinkingDelta:
				streamed += len(d.Thinking)
				// Summaries only arrive with display "summarized"; signature
				// deltas and omitted thinking are activity only.
				if d.Thinking == "" || !req.ShowThinking {
					continue
				}
				i, isNew := t.assign(ev.Index)
				if isNew && !out(provider.Event{Type: provider.EventPartStart, Index: i, Part: &provider.Part{Type: "thinking"}}) {
					return ended, nil
				}
				if !out(provider.Event{Type: provider.EventPartDelta, Index: i, Text: d.Thinking}) {
					return ended, nil
				}
			case sdk.BetaInputJSONDelta:
				streamed += len(d.PartialJSON)
				if c := clients[ev.Index]; c != nil {
					if len(c.input)+len(d.PartialJSON) > maxClientInput {
						out(provider.Event{Type: provider.EventError, Err: provider.NewError(provider.KindProvider, "Anthropic", 0, "the arguments of a tool call are too large")})
						return ended, nil
					}
					c.input = append(c.input, d.PartialJSON...)
					continue
				}
				if calls[ev.Index] != nil && len(inputs[ev.Index]) < 64<<10 ||
					codes[ev.Index] != nil && len(inputs[ev.Index]) < maxCodeInput {
					inputs[ev.Index] = append(inputs[ev.Index], d.PartialJSON...)
				} else if codes[ev.Index] != nil {
					overflow[ev.Index] = true
				}
			case sdk.BetaCitationsDelta:
				tb := texts[ev.Index]
				if tb == nil {
					continue
				}
				var c struct {
					Type  string `json:"type"`
					URL   string `json:"url"`
					Title string `json:"title"`
				}
				_ = json.Unmarshal([]byte(d.Citation.RawJSON()), &c)
				if c.URL == "" {
					continue // document citations are not enabled (design 2.2)
				}
				if si := t.addSource(c.URL, c.Title, ""); si >= 0 {
					tb.cites = append(tb.cites, si)
				}
			}
		case sdk.BetaRawContentBlockStopEvent:
			if c := codes[ev.Index]; c != nil {
				c.applyInput(inputs[ev.Index], overflow[ev.Index])
				delete(inputs, ev.Index)
				if !out(provider.Event{Type: provider.EventPartEnd, Index: c.i, Part: c.part()}) {
					return ended, nil
				}
			}
			if c := calls[ev.Index]; c != nil {
				if in := displayInput(inputs[ev.Index]); len(in) > 0 {
					c.input = in
				}
				if !out(provider.Event{Type: provider.EventPartEnd, Index: c.i, Part: c.part()}) {
					return ended, nil
				}
			}
			if tb := texts[ev.Index]; tb != nil && len(tb.cites) > 0 && len(tb.text) > 0 {
				// The cited sources may be new (not in any search result).
				if !t.emitSources(out) {
					return ended, nil
				}
				i, _ := t.assign(ev.Index)
				if !out(provider.Event{Type: provider.EventPartEnd, Index: i, Part: &provider.Part{Type: "text", Extra: tb.citesExtra()}}) {
					return ended, nil
				}
			}
		case sdk.BetaRawMessageDeltaEvent:
			if ev.Delta.StopReason != "" {
				res.stop = string(ev.Delta.StopReason)
			}
			if ev.Delta.Container.ID != "" {
				res.container = ev.Delta.Container.ID
			}
			u := ev.Usage
			if in := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens; in > 0 {
				frameUsage.InputTokens = int(in)
			}
			frameUsage.OutputTokens = int(u.OutputTokens)
			if u.JSON.ServerToolUse.Valid() {
				searches, fetches = u.ServerToolUse.WebSearchRequests, u.ServerToolUse.WebFetchRequests
			}
			// The SDK's delta usage has no speed field; take it from the raw
			// JSON when the API reports it there too.
			if f, ok := u.JSON.ExtraFields["speed"]; ok {
				var sp string
				if json.Unmarshal([]byte(f.Raw()), &sp) == nil {
					frameUsage.Speed = speedOr(sp, frameUsage.Speed)
				}
			}
			// The frame's final usage; the turn's final one unless the tool
			// run continues (pause_turn).
			continues := res.stop == string(sdk.StopReasonPauseTurn) || res.stop == string(sdk.StopReasonToolUse) && len(res.calls) > 0
			if res.stop != "" && !continues && inputKnown && t.inputFinal {
				t.final = true
			}
			if !out(provider.Event{Type: provider.EventUsage, Usage: usage()}) {
				return ended, nil
			}
		case sdk.BetaRawMessageStopEvent:
			stopped = true
		}
	}
	if ctx.Err() != nil {
		return ended, nil // cancelled: the consumer records the interruption
	}
	if err := stream.Err(); err != nil {
		return res, err
	}
	if !stopped {
		out(provider.Event{Type: provider.EventError, Err: provider.NewError(provider.KindProvider, "Anthropic", 0, "the response stream ended unexpectedly")})
		return ended, nil
	}
	t.usage = provider.Usage{InputTokens: t.usage.InputTokens + frameUsage.InputTokens, OutputTokens: t.usage.OutputTokens + frameUsage.OutputTokens}
	t.speed = speedOr(frameUsage.Speed, t.speed)
	t.searches += searches
	t.fetches += fetches
	// The next request starts from this frame's end context: its first
	// input plus everything streamed since (the frame's billed input sums
	// all its sampling steps and would over-count).
	t.lastInput, t.lastInputKnown = startInput+streamed, inputKnown
	// The next frame's input is final only if this one's whole usage was
	// (message_start and a message_delta with its stop reason).
	t.inputFinal = t.inputFinal && inputKnown && res.stop != ""
	if accOK {
		f := rawFrame{StopReason: res.stop}
		for _, cb := range acc.Content {
			if cb.Type == "text" && cb.Text == "" && len(cb.Citations) == 0 {
				continue // empty text blocks are not re-sent
			}
			f.Blocks = append(f.Blocks, json.RawMessage(cb.RawJSON()))
		}
		if acc.Container.ID != "" {
			f.Container = &rawContainer{ID: acc.Container.ID, ExpiresAt: acc.Container.ExpiresAt}
		}
		t.frames = append(t.frames, f)
	}
	return res, nil
}
