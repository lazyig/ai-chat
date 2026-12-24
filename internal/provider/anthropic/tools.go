package anthropic

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/param"

	"ai-chat/internal/provider"
)

// Server tools (docs/multimodal-design.md 4.7, Phase B): web search and web
// fetch, raw response frames for exact re-sending, pause_turn continuation.

// Defaults for Options.WebSearchMaxUses / WebFetchMaxUses / PauseTurnMax.
const (
	DefaultWebSearchMaxUses = 5
	DefaultWebFetchMaxUses  = 3
	DefaultPauseTurnMax     = 5
	toolFallbackTTL         = time.Hour
	maxSources              = 100
	maxSourceTitle          = 300
	maxSourceURL            = 2048
)

// toolOpts are the server tools of one attempt.
type toolOpts struct {
	search bool
	// searchBasic: web_search_20250305 (no dynamic filtering) after the
	// model rejected web_search_20260209 / allowed_callers.
	searchBasic bool
	fetch       bool
	// direct: allowed_callers ["direct"] (the model cannot call the tools
	// from code execution, i.e. no dynamic filtering).
	direct bool
	// code: the code execution tool (code_execution_20260521). With it the
	// web tools are declared direct: one execution environment only (the
	// tool's own), not a second one under the hood for dynamic filtering.
	code bool
	// searchMax / fetchMax are the uses of the whole logical turn (the
	// adapter's caps, or the request's override for guests).
	searchMax, fetchMax int64
	// fetchContent > 0: max_content_tokens of web fetch (guests).
	fetchContent int64
	// client are the functions this app runs (MCP connectors).
	client []sdk.BetaToolUnionParam
}

// toolFallback remembers, per model, tool variants it rejected.
type toolFallback struct {
	basicSearch, noFetch, noCode bool
	until                        time.Time
}

// toolsFor picks the tool variants for a request: dynamic filtering when
// the capabilities say the model can call tools from code, direct calls
// otherwise; minus what the model rejected in the last hour.
func (p *Provider) toolsFor(req provider.Request, caps provider.Capabilities) toolOpts {
	t := toolOpts{search: req.Tools.WebSearch && caps.WebSearch}
	t.fetch = t.search && req.Tools.WebFetch && caps.WebFetch
	t.direct = !caps.WebSearchDynamic
	t.code = req.Tools.CodeExecution && caps.CodeExecution
	t.searchMax, t.fetchMax = int64(p.searchMax), int64(p.fetchMax)
	t.fetchContent = int64(req.Tools.WebFetchMaxContentTokens)
	if req.ClientTools != nil {
		for _, d := range req.ClientTools.Defs() {
			t.client = append(t.client, sdk.BetaToolUnionParam{OfTool: &sdk.BetaToolParam{Name: d.Name, Description: sdk.String(d.Description),
				// Sent as it is: sdk.BetaToolInputSchema would close every
				// object (additionalProperties false).
				InputSchema: sdk.BetaToolInputSchemaParam{ExtraFields: d.Schema}}})
		}
	}
	if n := req.Tools.WebSearchMaxUses; n > 0 {
		t.searchMax = int64(n)
	}
	if n := req.Tools.WebFetchMaxUses; n > 0 {
		t.fetchMax = int64(n)
	}
	p.mu.Lock()
	if fb, ok := p.toolFallbacks[req.Model]; ok && time.Now().Before(fb.until) {
		t.searchBasic = fb.basicSearch
		if fb.noFetch {
			t.fetch = false
		}
		if fb.noCode {
			t.code = false
		}
	}
	p.mu.Unlock()
	if t.searchBasic || t.code || req.Tools.ForceDirect {
		t.direct = true
	}
	return t
}

// dynamic reports whether the tools may run code under the hood (they then
// share a container across pause_turn continuations and turns).
func (t toolOpts) dynamic() bool { return (t.search || t.fetch) && !t.direct && !t.searchBasic }

// toolParams builds the tool declarations; searchesLeft / fetchesLeft are
// the remaining uses of the logical turn (max_uses is per request).
func toolParams(t toolOpts, searchesLeft, fetchesLeft int64) []sdk.BetaToolUnionParam {
	var out []sdk.BetaToolUnionParam
	if t.search {
		n := sdk.Int(max(searchesLeft, 1))
		if t.searchBasic {
			out = append(out, sdk.BetaToolUnionParam{OfWebSearchTool20250305: &sdk.BetaWebSearchTool20250305Param{MaxUses: n}})
		} else {
			ws := &sdk.BetaWebSearchTool20260209Param{MaxUses: n}
			if t.direct {
				ws.AllowedCallers = []string{"direct"}
			}
			out = append(out, sdk.BetaToolUnionParam{OfWebSearchTool20260209: ws})
		}
	}
	if t.fetch {
		wf := &sdk.BetaWebFetchTool20260209Param{MaxUses: sdk.Int(max(fetchesLeft, 1))}
		if t.fetchContent > 0 {
			wf.MaxContentTokens = sdk.Int(t.fetchContent)
		}
		if t.direct {
			wf.AllowedCallers = []string{"direct"}
		}
		out = append(out, sdk.BetaToolUnionParam{OfWebFetchTool20260209: wf})
	}
	if t.code {
		out = append(out, sdk.BetaToolUnionParam{OfCodeExecutionTool20260521: &sdk.BetaCodeExecutionTool20260521Param{}})
	}
	return append(out, t.client...)
}

// betaCodeExecution is the beta the Go SDK documentation pairs with
// code_execution_20260521 on Beta Messages (the SDK has no constant for it).
const betaCodeExecution sdk.AnthropicBeta = "code-execution-2025-08-25"

// usesContainer reports whether the declared tools run in a code execution
// container (which then is reused across continuations and turns).
func (t toolOpts) usesContainer() bool { return t.code || t.dynamic() }

var (
	searchUnsupported = regexp.MustCompile(`\bweb_search_20260209\b|\ballowed_callers\b`)
	fetchUnsupported  = regexp.MustCompile(`\bweb_fetch(_20\d{6})?\b`)
	codeUnsupported   = regexp.MustCompile(`\bcode_execution(_20\d{6})?\b`)
	// unsupportedPhrase: the error says the thing is not available, not
	// that a value of it is invalid (e.g. max_uses out of range).
	unsupportedPhrase = regexp.MustCompile(`(?i)not supported|unsupported|does not support|not available|not enabled|unknown tool|invalid tool type|not a valid tool`)
	// messagesPath: the error is about the conversation content (a
	// messages.N... path), i.e. re-sent blocks, not a request parameter.
	messagesPath = regexp.MustCompile(`\bmessages\.\d+`)
)

// replayPathError reports a 400 about a messages.* path.
func replayPathError(err error) bool {
	var apierr *sdk.Error
	return errors.As(err, &apierr) && apierr.StatusCode == http.StatusBadRequest && messagesPath.MatchString(apiMessage(apierr.RawJSON()))
}

// isContextTooLong reports a request-too-long error.
func isContextTooLong(err error) bool {
	var apierr *sdk.Error
	if !errors.As(err, &apierr) {
		return false
	}
	return apierr.StatusCode == http.StatusRequestEntityTooLarge || provider.IsContextTooLong(apiMessage(apierr.RawJSON()))
}

// unsupportedTool classifies a 400 that names a tool variant the model does
// not accept (targeted: only these identifiers, design 4.7). It returns
// the fallback to apply, or ok=false.
func unsupportedTool(err error, t toolOpts) (fb toolFallback, ok bool) {
	var apierr *sdk.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != http.StatusBadRequest {
		return fb, false
	}
	m := apiMessage(apierr.RawJSON())
	if messagesPath.MatchString(m) || !unsupportedPhrase.MatchString(m) {
		return fb, false
	}
	if t.search && !t.searchBasic && searchUnsupported.MatchString(m) {
		fb.basicSearch = true
		// allowed_callers is rejected on both tools.
		if t.fetch && strings.Contains(m, "allowed_callers") {
			fb.noFetch = true
		}
		ok = true
	}
	if t.fetch && fetchUnsupported.MatchString(m) {
		fb.noFetch, ok = true, true
	}
	if t.code && codeUnsupported.MatchString(m) {
		fb.noCode, ok = true, true
	}
	return fb, ok
}

// rememberToolFallback records fb for model (merged, an hour).
func (p *Provider) rememberToolFallback(model string, fb toolFallback) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur := p.toolFallbacks[model]
	if time.Now().After(cur.until) {
		cur = toolFallback{}
	}
	cur.basicSearch = cur.basicSearch || fb.basicSearch
	cur.noFetch = cur.noFetch || fb.noFetch
	cur.noCode = cur.noCode || fb.noCode
	cur.until = time.Now().Add(toolFallbackTTL)
	p.toolFallbacks[model] = cur
}

// toolsNotice describes tools that apply differently than requested
// (notice tools_effective); nil when they apply as requested.
func toolsNotice(req provider.Request, caps provider.Capabilities, t toolOpts) map[string]any {
	d := map[string]any{}
	if t.searchBasic {
		d["web_search"] = "basic"
	}
	if req.Tools.WebFetch && req.Tools.WebSearch && caps.WebFetch && !t.fetch {
		d["web_fetch"] = false
	}
	if req.Tools.CodeExecution && caps.CodeExecution && !t.code {
		d["code_execution"] = false
	}
	if len(d) == 0 {
		return nil
	}
	return d
}

// --- raw frames ---------------------------------------------------------

// rawVersion is the provider_raw format version (design 2.3).
// rawVersionClient marks answers whose frames carry client tool results: an
// older binary, which would re-send them without the results, does not know
// the version and uses the text projection.
const (
	rawVersion       = 1
	rawVersionClient = 2
)

type rawEnvelope struct {
	V        int        `json:"v"`
	Provider string     `json:"provider"`
	Account  string     `json:"account"`
	Model    string     `json:"model"`
	Frames   []rawFrame `json:"frames"`
}

type rawFrame struct {
	Blocks     []json.RawMessage `json:"blocks"`
	StopReason string            `json:"stop_reason"`
	// Results are the tool_result blocks sent back after this frame (a user
	// message), when it ended in calls of client tools.
	Results   []json.RawMessage `json:"results,omitempty"`
	Container *rawContainer     `json:"container,omitempty"`
}

type rawContainer struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// replayMsg is a stored answer that can be re-sent verbatim.
type replayMsg struct {
	frames    []rawFrame
	container *rawContainer
}

// frameMessages are the messages that re-send frames: the blocks of
// consecutive frames form one assistant message, and a frame's client tool
// results the user message after it.
func frameMessages(frames []rawFrame) ([]sdk.BetaMessageParam, error) {
	var out []sdk.BetaMessageParam
	var blocks []json.RawMessage
	flush := func() error {
		if len(blocks) == 0 {
			return nil
		}
		mp, err := rawMessage("assistant", blocks)
		out, blocks = append(out, mp), nil
		return err
	}
	for _, f := range frames {
		blocks = append(blocks, f.Blocks...)
		if len(f.Results) == 0 {
			continue
		}
		if err := flush(); err != nil {
			return nil, err
		}
		mp, err := rawMessage("user", f.Results)
		if err != nil {
			return nil, err
		}
		out = append(out, mp)
	}
	return out, flush()
}

func framesHaveThinking(frames []rawFrame) bool {
	for _, f := range frames {
		if blocksHaveThinking(f.Blocks) {
			return true
		}
	}
	return false
}

// replay holds the re-sendable answers of a request (by message index).
type replay struct {
	msgs        map[int]replayMsg
	hasThinking bool
	// container of the most recent re-sent answer that used one.
	container *rawContainer
	// fileIDs are the Files API ids inside the re-sent blocks (generated
	// files of code execution results).
	fileIDs map[string]bool
}

// prepareReplay validates the raw frames of the request's assistant
// messages: same format version, provider and API key account; anything
// else is sent as its text projection.
func (p *Provider) prepareReplay(req provider.Request) replay {
	r := replay{msgs: map[int]replayMsg{}, fileIDs: map[string]bool{}}
	acct := provider.Account(p.apiKey)
	for i, m := range req.Messages {
		if m.Role != "assistant" || len(m.Raw) == 0 {
			continue
		}
		var env rawEnvelope
		if json.Unmarshal(m.Raw, &env) != nil || env.V != rawVersion && env.V != rawVersionClient || env.Provider != "anthropic" || env.Account != acct || len(env.Frames) == 0 {
			continue
		}
		rm := replayMsg{frames: env.Frames}
		var blocks []json.RawMessage
		clientTools := false
		for _, f := range env.Frames {
			blocks = append(blocks, f.Blocks...)
			clientTools = clientTools || len(f.Results) > 0
			if f.Container != nil && f.Container.ID != "" {
				rm.container = f.Container
			}
		}
		// Tool calls can only be re-sent while the functions are declared.
		if len(blocks) == 0 || clientTools && req.ClientTools == nil {
			continue
		}
		for _, b := range blocks {
			switch t := blockType(b); t {
			case "thinking", "redacted_thinking":
				r.hasThinking = true
			case "bash_code_execution_tool_result", "code_execution_tool_result":
				for _, id := range fileIDPattern.FindAllString(string(b), -1) {
					r.fileIDs[id] = true
				}
			}
		}
		if rm.container != nil {
			r.container = rm.container
		}
		r.msgs[i] = rm
	}
	return r
}

// blocksHaveThinking reports thinking / redacted_thinking blocks.
func blocksHaveThinking(blocks []json.RawMessage) bool {
	for _, b := range blocks {
		if t := blockType(b); t == "thinking" || t == "redacted_thinking" {
			return true
		}
	}
	return false
}

func blockType(b json.RawMessage) string {
	var v struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(b, &v)
	return v.Type
}

// rawMessage is a message with exactly these content blocks (param.SetJSON:
// sent byte for byte, unknown fields included).
func rawMessage(role string, blocks []json.RawMessage) (sdk.BetaMessageParam, error) {
	raw, err := json.Marshal(struct {
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}{role, blocks})
	var mp sdk.BetaMessageParam
	if err != nil {
		return mp, err
	}
	param.SetJSON(raw, &mp)
	return mp, nil
}

// rawRejected reports a 400 naming re-sent block content without a
// messages.* path (replayPathError covers those); then the turn is retried
// once with text projections.
func rawRejected(err error) bool {
	var apierr *sdk.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != http.StatusBadRequest {
		return false
	}
	m := strings.ToLower(apiMessage(apierr.RawJSON()))
	for _, s := range []string{"thinking block", "signature", "server_tool_use", "tool_result", "citation", "encrypted"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// --- logical turn state -------------------------------------------------

// turnState is shared by the frames (pause_turn continuations) of one
// logical turn: app indexes stay unique, usage and tool uses add up.
type turnState struct {
	next  int
	index map[int64]int // frame<<32 | block index -> app index
	// afterText: the last indexed block is text; hidden: a block that is not
	// shown followed it. Text that starts then is a paragraph of its own
	// (see startText), unlike the text blocks that citations split.
	afterText, hidden bool

	frame    int
	pauses   int // pause_turn continuations among the frames
	frames   []rawFrame
	rawBytes int64
	// rawDropped: the frames outgrew the turn budget; no raw is kept (and
	// a pause_turn cannot be continued).
	rawDropped bool

	usage             provider.Usage // finished frames
	searches, fetches int64
	speed             string // last usage.speed of the finished frames
	// lastInput is the exact input of the last finished frame
	// (lastInputKnown: its message_start arrived); inputFinal: the input of
	// every finished frame is known; final: the turn's final usage is
	// complete (no frame follows).
	lastInput      int
	lastInputKnown bool
	inputFinal     bool
	final          bool
	// toolCalls counts the server tool calls of the turn (ToolStepLimit).
	toolCalls int
	// rounds counts the rounds of client tool calls.
	rounds int

	tools map[string]*toolCall // by server_tool_use id
	// code: code execution calls are shown (code / code_result parts);
	// codes are those calls by server_tool_use id.
	code      bool
	codes     map[string]*codeCall
	sources   []source
	sourceIdx map[string]int
	sourcesI  int // app index of the sources part (-1 = none yet)
	// srcVer counts source list changes; srcSent is the version last sent
	// (the list is re-sent only when it changed).
	srcVer, srcSent int
}

type toolCall struct {
	i      int
	name   string
	input  map[string]any
	status string
	errMsg string
}

type source struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	PageAge string `json:"page_age,omitempty"`
}

func newTurnState() *turnState {
	return &turnState{index: map[int64]int{}, tools: map[string]*toolCall{}, codes: map[string]*codeCall{}, sourceIdx: map[string]int{}, sourcesI: -1,
		inputFinal: true}
}

// Continuation bounds (guest turns, design 3.3).
const (
	// minContinuationOutput: below this much output budget a paused tool
	// run is not continued (it ends as cut at the output limit).
	minContinuationOutput = 256
	// continuationSlack covers the request structure around the re-sent
	// blocks (role, content array).
	continuationSlack = 64
)

// usageEvent is the turn's usage so far plus the current frame's cur:
// tokens and tool uses of the finished frames are added; the flags tell
// whether the input / the whole usage is final.
func (t *turnState) usageEvent(cur provider.Usage) provider.Usage {
	return provider.Usage{
		InputTokens:  t.usage.InputTokens + cur.InputTokens,
		OutputTokens: t.usage.OutputTokens + cur.OutputTokens,
		WebSearches:  int(t.searches) + cur.WebSearches,
		WebFetches:   int(t.fetches) + cur.WebFetches,
		InputFinal:   cur.InputFinal || (t.final && t.inputFinal),
		Final:        t.final,
		Speed:        speedOr(cur.Speed, t.speed),
	}
}

// speedOr returns s, or prev when s is empty: the last reported speed wins.
func speedOr(s, prev string) string {
	if s != "" {
		return s
	}
	return prev
}

// assign returns the app index of block bi of the current frame, allocating
// it on first use.
func (t *turnState) assign(bi int64) (int, bool) {
	key := int64(t.frame)<<32 | bi
	if i, ok := t.index[key]; ok {
		return i, false
	}
	i := t.alloc()
	t.index[key] = i
	t.afterText, t.hidden = false, false
	return i, true
}

// skip notes a block that is not shown.
func (t *turnState) skip() { t.hidden = t.afterText }

// startText returns the app index of text block bi, and what separates its
// first text from the text before it.
func (t *turnState) startText(bi int64) (i int, sep string) {
	hidden := t.hidden
	i, isNew := t.assign(bi)
	if isNew && hidden {
		sep = "\n\n"
	}
	t.afterText = true
	return i, sep
}

func (t *turnState) alloc() int {
	i := t.next
	t.next++
	return i
}

// addSource adds a web source (http/https only, deduplicated by URL) and
// returns its index, or -1 if it was not added.
func (t *turnState) addSource(url, title, pageAge string) int {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return -1
	}
	if i, ok := t.sourceIdx[url]; ok {
		if t.sources[i].Title == "" && title != "" {
			t.sources[i].Title = provider.Clip(title, maxSourceTitle)
			t.srcVer++
		}
		return i
	}
	if len(t.sources) >= maxSources {
		return -1
	}
	if len(url) > maxSourceURL {
		return -1
	}
	t.srcVer++
	t.sources = append(t.sources, source{URL: url, Title: provider.Clip(title, maxSourceTitle), PageAge: pageAge})
	t.sourceIdx[url] = len(t.sources) - 1
	return len(t.sources) - 1
}

// emitSources sends the sources part if it changed since it was last sent;
// false = the consumer is gone.
func (t *turnState) emitSources(out func(provider.Event) bool) bool {
	if t.srcVer == t.srcSent || len(t.sources) == 0 {
		return true
	}
	t.srcSent = t.srcVer
	i, part := t.sourcesPart()
	return out(provider.Event{Type: provider.EventPartEnd, Index: i, Part: part})
}

// sourcesPart is the current sources part (allocating its index).
func (t *turnState) sourcesPart() (int, *provider.Part) {
	if t.sourcesI < 0 {
		t.sourcesI = t.alloc()
	}
	extra, _ := json.Marshal(map[string]any{"web": t.sources})
	return t.sourcesI, &provider.Part{Type: "sources", Extra: extra}
}

// part is the display part of a tool call.
func (c *toolCall) part() *provider.Part {
	m := map[string]any{"tool": c.name}
	if len(c.input) > 0 {
		m["input"] = c.input
	}
	if c.errMsg != "" {
		m["error"] = c.errMsg
	}
	extra, _ := json.Marshal(m)
	return &provider.Part{Type: "tool_call", Status: c.status, Extra: extra}
}

// displayInput keeps the input fields the UI shows (search query, URL).
func displayInput(raw []byte) map[string]any {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return nil
	}
	out := map[string]any{}
	for _, k := range []string{"query", "url"} {
		if s, ok := in[k].(string); ok && s != "" {
			out[k] = provider.Clip(s, 2000)
		}
	}
	return out
}

// toolResult is a web_search_tool_result / web_fetch_tool_result block.
type toolResult struct {
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

// applyResult closes the tool call of a result block and merges its
// sources; it reports whether sources changed.
func (t *turnState) applyResult(kind string, raw []byte) (call *toolCall, sourcesChanged bool) {
	var r toolResult
	if json.Unmarshal(raw, &r) != nil {
		return nil, false
	}
	call = t.tools[r.ToolUseID]
	if call == nil {
		return nil, false
	}
	n := len(t.sources)
	c := r.Content
	switch {
	case len(c) > 0 && c[0] == '[': // web search results
		var results []struct {
			URL     string `json:"url"`
			Title   string `json:"title"`
			PageAge string `json:"page_age"`
		}
		_ = json.Unmarshal(c, &results)
		for _, res := range results {
			t.addSource(res.URL, res.Title, res.PageAge)
		}
		call.status = "done"
	default:
		var obj struct {
			Type      string `json:"type"`
			ErrorCode string `json:"error_code"`
			URL       string `json:"url"`
			Content   struct {
				Title string `json:"title"`
			} `json:"content"`
		}
		_ = json.Unmarshal(c, &obj)
		if obj.ErrorCode != "" || strings.HasSuffix(obj.Type, "_error") {
			call.status, call.errMsg = "error", obj.ErrorCode
			if call.errMsg == "" {
				call.errMsg = "error"
			}
		} else {
			call.status = "done"
			if kind == "web_fetch_tool_result" {
				t.addSource(obj.URL, obj.Content.Title, "")
			}
		}
	}
	return call, len(t.sources) != n
}

// clientCall is a call of a client tool (tool_use block), run once the
// frame is complete.
type clientCall struct {
	i        int
	id, name string
	input    []byte
}

// maxClientInput bounds the arguments of one client tool call.
const maxClientInput = 1 << 20

// textBlock tracks a text block of the current frame (for citations).
type textBlock struct {
	text  []byte
	cites []int // source indexes
}

// citesExtra is the text part's extra fields: one cite at the block's end
// (UTF-16 offset in the part text) listing its sources.
func (b *textBlock) citesExtra() json.RawMessage {
	if len(b.cites) == 0 {
		return nil
	}
	seen := map[int]bool{}
	var web []int
	for _, c := range b.cites {
		if !seen[c] {
			seen[c] = true
			web = append(web, c)
		}
	}
	extra, _ := json.Marshal(map[string]any{"cites": []map[string]any{{"end": utf16Len(b.text), "web": web}}})
	return extra
}

func utf16Len(b []byte) int {
	n := 0
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		b = b[size:]
		n += utf16.RuneLen(r) // invalid UTF-8 decodes to U+FFFD (1)
	}
	return n
}
