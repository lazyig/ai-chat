package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"

	"ai-chat/internal/provider"
)

// CountInput counts the first request's input tokens exactly with the
// token counting API (guest turns, design 3.3): the same system prompt,
// messages, tools, thinking and effort parameters as Stream's first
// request. Attachments are uploaded (or their cached Files API ids reused)
// exactly as the stream will reference them.
func (p *Provider) CountInput(ctx context.Context, req provider.Request) (int, error) {
	if len(req.Messages) == 0 {
		return 0, errors.New("anthropic: no messages to count")
	}
	caps := p.Caps(req.Model)
	o := p.initialOpts(req, caps, mapEffort(req.Effort, p.capsWithMarker(req.Model)))
	o.omitted = map[string]provider.OmittedItem{}
	params, err := p.buildParams(ctx, req, o)
	if err != nil {
		return 0, err
	}
	body, err := countTokensBody(params)
	if err != nil {
		return 0, err
	}
	res, err := p.client.Beta.Messages.CountTokens(ctx, sdk.BetaMessageCountTokensParams{Betas: params.Betas},
		option.WithRequestBody("application/json", body))
	// Re-sent thinking blocks can be refused here too (on Claude 5.6 a
	// changed history is a 400 unless block binding says drop_block, and
	// that is not sent without the thinking parameter). Stream falls back
	// to text projections then, so count those.
	if err != nil && len(o.replay.msgs) > 0 && (replayPathError(err) || rawRejected(err)) {
		slog.WarnContext(ctx, "anthropic: re-sent response content rejected by token counting; counting text", "model", req.Model, "err", p.logErr(err))
		o.replay = replay{}
		o.thinking = o.canThink && req.ShowThinking
		if params, err = p.buildParams(ctx, req, o); err != nil {
			return 0, err
		}
		if body, err = countTokensBody(params); err != nil {
			return 0, err
		}
		res, err = p.client.Beta.Messages.CountTokens(ctx, sdk.BetaMessageCountTokensParams{Betas: params.Betas},
			option.WithRequestBody("application/json", body))
	}
	if err != nil {
		return 0, p.userError(ctx, err)
	}
	return int(res.InputTokens), nil
}

// countTokensBody is the count_tokens request for a Messages request: the
// fields that count toward the input (generation-only ones are dropped).
func countTokensBody(params sdk.BetaMessageNewParams) ([]byte, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, k := range []string{"model", "messages", "system", "thinking", "tools", "tool_choice", "output_config", "mcp_servers", "context_management"} {
		if v, ok := all[k]; ok {
			out[k] = v
		}
	}
	return json.Marshal(out)
}

// buildOpts are the per-attempt choices of buildParams.
type buildOpts struct {
	effort   sdk.BetaOutputConfigEffort
	fast     bool // speed "fast" (fast mode)
	thinking bool // send adaptive thinking (with block binding)
	canThink bool // the model takes adaptive thinking (continuations may turn it on)
	display  bool // summarized (else omitted)
	// stale file ids are uploaded again (reuploadAll: every attachment).
	stale       []string
	reuploadAll bool
	tools       toolOpts
	replay      replay
	// container to reuse for code execution ("" = a new one).
	container string
	// omitted collects attachments buildParams sent as placeholders (the
	// stream reports them once in an attachments_omitted notice).
	omitted map[string]provider.OmittedItem
}

// buildParams converts the request, uploading attachments as needed.
func (p *Provider) buildParams(ctx context.Context, req provider.Request, o buildOpts) (sdk.BetaMessageNewParams, error) {
	params := sdk.BetaMessageNewParams{
		Model:     req.Model,
		MaxTokens: p.MaxTokensFor(req.Model, req.MaxTokens),
		Messages:  make([]sdk.BetaMessageParam, 0, len(req.Messages)),
	}
	if strings.TrimSpace(req.System) != "" {
		params.System = []sdk.BetaTextBlockParam{{Text: req.System}}
	}
	if o.thinking {
		setThinking(&params, o.display)
	}
	if o.effort != "" {
		params.OutputConfig = sdk.BetaOutputConfigParam{Effort: o.effort}
	}
	if o.fast {
		// GA on Opus 5.5 and Fable 5.2: no beta header (fast-mode-2026-02-01 is only
		// for the older preview models).
		params.Speed = sdk.BetaMessageNewParamsSpeedFast
	}
	if tp := toolParams(o.tools, o.tools.searchMax, o.tools.fetchMax); len(tp) > 0 {
		params.Tools = tp
		if o.tools.code {
			params.Betas = append(params.Betas, betaCodeExecution)
		}
		// The code execution container of the last answer, while it lives
		// (code execution, or dynamic filtering running code under the
		// hood): files and state carry over.
		if o.container != "" && o.tools.usesContainer() {
			params.Container = sdk.BetaMessageNewParamsContainerUnion{OfString: param.NewOpt(o.container)}
		}
	}
	// One upload per attachment per attempt, even if several messages use
	// it: a second forced upload would queue the first file for deletion
	// while this request still references it.
	resolved := map[string]string{}
	for mi, m := range req.Messages {
		if rm, ok := o.replay.msgs[mi]; ok {
			mps, err := frameMessages(rm.frames)
			if err == nil {
				params.Messages = append(params.Messages, mps...)
				continue
			}
		}
		var blocks []sdk.BetaContentBlockParamUnion
		for _, a := range m.Attachments {
			if dropped := droppedWithoutContainer(a, o.tools.code); dropped != "" {
				// The code execution tool was dropped (fallback): an office
				// file has nowhere to go, and a container-only text file
				// would exceed the text budget as a document.
				text := "[첨부: " + a.Name + " (" + a.MIME + ") — 코드 실행을 사용할 수 없어 생략됨]"
				if dropped == omitRequestLimit {
					text = "[첨부: " + a.Name + " (" + a.MIME + ") — 요청 한도를 넘어 생략됨]"
				}
				blocks = append(blocks, sdk.NewBetaTextBlock(text))
				if o.omitted != nil {
					o.omitted[a.ID] = provider.OmittedItem{ID: a.ID, Filename: a.Name, Reason: dropped}
				}
				continue
			}
			id, ok := resolved[a.ID]
			if !ok {
				var err error
				if id, err = p.fileID(ctx, req.Files, a, o); err != nil {
					return params, err
				}
				resolved[a.ID] = id
			}
			blocks = append(blocks, attachmentBlocks(a, id, o.tools.code)...)
		}
		if strings.TrimSpace(m.Content) != "" || len(blocks) == 0 {
			text := m.Content
			if strings.TrimSpace(text) == "" {
				text = "(empty)"
			}
			blocks = append(blocks, sdk.NewBetaTextBlock(text))
		}
		if m.Role == "user" {
			params.Messages = append(params.Messages, sdk.NewBetaUserMessage(blocks...))
		} else {
			params.Messages = append(params.Messages, sdk.BetaMessageParam{Role: sdk.BetaMessageParamRoleAssistant, Content: blocks})
		}
	}
	return params, nil
}

// attachmentBlocks are the content blocks of one uploaded attachment
// (docs 14): images and PDFs as before; a text file as a document block
// titled with its name (uploaded as text/plain, which document blocks
// take) unless it goes only into the container; with code execution, text
// and office files also as a container_upload block (the file appears in
// the container's input directory under its name) plus a short note naming
// it when it is not in the context. code: the code execution tool is
// declared in this request (container_upload needs it).
func attachmentBlocks(a provider.Attachment, id string, code bool) []sdk.BetaContentBlockParamUnion {
	switch a.Kind {
	case provider.AttachText, provider.AttachFile:
		var out []sdk.BetaContentBlockParamUnion
		toContainer := a.Container && code
		if a.Kind == provider.AttachText && (!a.ContainerOnly || !toContainer && a.FallbackDocument) {
			doc := sdk.NewBetaDocumentBlock(sdk.BetaFileDocumentSourceParam{FileID: id})
			doc.OfDocument.Title = param.NewOpt(a.Name)
			out = append(out, doc)
		}
		if toContainer {
			out = append(out, sdk.NewBetaContainerUploadBlock(id))
			if a.ContainerOnly {
				out = append(out, sdk.NewBetaTextBlock("[첨부: "+a.Name+" — 코드 실행 환경의 입력 디렉터리에 업로드됨. 내용은 코드로 읽으세요]"))
			}
		}
		return out
	}
	if a.MIME == "application/pdf" {
		return []sdk.BetaContentBlockParamUnion{sdk.NewBetaDocumentBlock(sdk.BetaFileDocumentSourceParam{FileID: id})}
	}
	return []sdk.BetaContentBlockParamUnion{sdk.NewBetaImageBlock(sdk.BetaFileImageSourceParam{FileID: id})}
}

// Reasons for attachments the adapter itself sends as placeholders.
const (
	omitNeedsCode    = "needs_code_execution"
	omitRequestLimit = "request_limit"
)

// droppedWithoutContainer reports why an attachment cannot be sent when
// the code execution tool is not declared ("" = it can): office files need
// the container; container-only text files go as documents only if the
// text budget allowed it (FallbackDocument).
func droppedWithoutContainer(a provider.Attachment, code bool) string {
	if code || !a.Container && a.Kind != provider.AttachFile {
		return ""
	}
	switch {
	case a.Kind == provider.AttachFile:
		return omitNeedsCode
	case a.Kind == provider.AttachText && a.ContainerOnly && !a.FallbackDocument:
		return omitRequestLimit
	}
	return ""
}

// setThinking sends adaptive thinking with block binding: a re-sent thinking
// block that no longer matches its conversation (system prompt or tools
// changed, ...) is dropped instead of failing the request. Display is
// always explicit.
func setThinking(params *sdk.BetaMessageNewParams, display bool) {
	if params.Thinking.OfAdaptive != nil {
		return
	}
	adaptive := sdk.BetaThinkingConfigAdaptiveParam{
		Display:      sdk.BetaThinkingConfigAdaptiveDisplayOmitted,
		BlockBinding: sdk.BetaThinkingBlockBindingParam{PrefixMismatchBehavior: sdk.BetaThinkingPrefixMismatchBehaviorDropBlock},
	}
	if display {
		adaptive.Display = sdk.BetaThinkingConfigAdaptiveDisplaySummarized
	}
	params.Thinking = sdk.BetaThinkingConfigParamUnion{OfAdaptive: &adaptive}
	params.Betas = append(params.Betas, sdk.AnthropicBetaThinkingBindingControls2026_08_01)
}

// binaryDocument reports a fetch result carrying a binary document (a PDF
// as base64): its token cost is not bounded by its size or by
// max_content_tokens.
func binaryDocument(raw string) bool {
	return strings.Contains(raw, `"application/pdf"`) || strings.Contains(raw, `"type":"base64"`)
}

// mapEffort maps the app-level effort to the closest one the model
// supports ("" = omit). The app's "max" uses max, else xhigh.
func mapEffort(effort string, caps provider.Capabilities) sdk.BetaOutputConfigEffort {
	e := provider.NearestEffort(effort, caps.Efforts)
	switch e {
	case provider.EffortLow:
		return sdk.BetaOutputConfigEffortLow
	case provider.EffortMedium:
		return sdk.BetaOutputConfigEffortMedium
	case provider.EffortHigh:
		return sdk.BetaOutputConfigEffortHigh
	case provider.EffortMax:
		if slices.Contains(caps.Efforts, effortXhighOnly) {
			return sdk.BetaOutputConfigEffortXhigh
		}
		return sdk.BetaOutputConfigEffortMax
	}
	return ""
}

// effortXhighOnly marks (internally, in Capabilities.Efforts) a model whose
// top level is xhigh rather than max; it is removed before the caps leave
// the adapter.
const effortXhighOnly = "_xhigh"
