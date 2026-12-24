// Package provider abstracts LLM backends behind a streaming interface.
package provider

import (
	"context"
	"encoding/json"
	"sort"
)

// Model describes a model offered by a provider.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Caps is filled by the API for /api/models (nil = no attachments,
	// thinking display or effort).
	Caps *Capabilities `json:"caps,omitempty"`
}

// Capabilities describes what a model accepts and offers
// (docs/multimodal-design.md 4.6).
type Capabilities struct {
	Images          bool `json:"images"`
	PDF             bool `json:"pdf"`
	Audio           bool `json:"audio,omitempty"`
	Video           bool `json:"video,omitempty"`
	GIF             bool `json:"gif"`
	ThinkingDisplay bool `json:"thinking_display"`
	// Efforts lists the app-level effort values ("low", "medium", "high",
	// "max") the model supports; empty = no effort control.
	Efforts          []string `json:"efforts"`
	WebSearch        bool     `json:"web_search"`
	WebSearchDynamic bool     `json:"-"`
	WebFetch         bool     `json:"web_fetch"`
	CodeExecution    bool     `json:"code_execution"`
	Fast             bool     `json:"fast"` // fast mode (speed "fast", premium price)
	// ClientTools: the model takes function tools this app runs (MCP
	// connectors).
	ClientTools bool `json:"client_tools"`
	// MaxInlineBytes > 0: attachments travel inline (base64 in the request),
	// at most this many bytes per request.
	MaxInlineBytes int64 `json:"max_inline_bytes,omitempty"`
	// MaxFileBytes > 0 caps one attachment (Agent Platform inline: 7 MB).
	MaxFileBytes int64 `json:"max_file_bytes,omitempty"`
	// Per-recording upload limits (0 = no provider-specific cap).
	MaxAudioBytes int64 `json:"max_audio_bytes,omitempty"`
	MaxVideoBytes int64 `json:"max_video_bytes,omitempty"`
	// MaxMediaBlocks caps attachment blocks per request (0 = no cap).
	MaxMediaBlocks int `json:"-"`
	// MaxTextBytes > 0 caps the text documents of one request below the
	// server-wide limit (small local models).
	MaxTextBytes int64 `json:"-"`
	// Attach: data/office file support (docs/multimodal-design.md 14).
	Attach AttachCaps `json:"attach"`
}

// AttachCaps tells which non-media attachments a model takes.
type AttachCaps struct {
	// Text: text files (csv, md, json, source code, …) are sent as text
	// documents (every provider).
	Text bool `json:"text"`
	// ContainerFiles: binary office/data files (xlsx, xls, docx, pptx) can
	// be uploaded into the code execution container — usable only while
	// code execution is on. With it, the container is separate from the
	// context (Anthropic container_upload), so text files are uploaded
	// there too and large ones only there.
	ContainerFiles bool `json:"container_files"`
}

// Attachment kinds (blob.Kind*; repeated here so adapters need not import
// the storage package).
const (
	AttachImage = "image"
	AttachPDF   = "pdf"
	AttachAudio = "audio"
	AttachVideo = "video"
	AttachText  = "text"
	AttachFile  = "file"
)

// FileLimit returns the tighter of the generic and kind-specific upload
// limits (0 = neither is set).
func (c Capabilities) FileLimit(kind string) int64 {
	var specific int64
	switch kind {
	case AttachAudio:
		specific = c.MaxAudioBytes
	case AttachVideo:
		specific = c.MaxVideoBytes
	}
	if c.MaxFileBytes == 0 || specific > 0 && specific < c.MaxFileBytes {
		return specific
	}
	return c.MaxFileBytes
}

// Supports reports whether the model accepts an attachment of this MIME
// type and kind (office/data files: only into the code execution
// container, see AttachCaps.ContainerFiles; the caller checks the tool).
func (c Capabilities) Supports(mime string) bool {
	return c.SupportsKind(mime, "")
}

// SupportsKind is Supports with the attachment kind known (text and file
// kinds are not told by the MIME alone).
func (c Capabilities) SupportsKind(mime, kind string) bool {
	switch kind {
	case AttachText:
		return c.Attach.Text
	case AttachFile:
		return c.Attach.ContainerFiles && c.CodeExecution
	}
	switch mime {
	case "image/png", "image/jpeg", "image/webp":
		return c.Images
	case "image/gif":
		return c.Images && c.GIF
	case "application/pdf":
		return c.PDF
	case "audio/wav", "audio/mpeg", "audio/mp4", "audio/webm", "audio/ogg":
		return c.Audio
	case "video/mp4":
		return c.Video
	}
	return false
}

// CapsProvider is implemented by providers that know model capabilities.
// Providers without it get zero Capabilities (text only).
type CapsProvider interface {
	Caps(model string) Capabilities
}

// CapsOf returns p's capabilities for model.
func CapsOf(p Provider, model string) Capabilities {
	if cp, ok := p.(CapsProvider); ok {
		return cp.Caps(model)
	}
	return Capabilities{}
}

// App-level effort values (conversation settings).
const (
	EffortLow    = "low"
	EffortMedium = "medium"
	EffortHigh   = "high"
	EffortMax    = "max"
)

// EffortLevels is the app-level effort scale, lowest first.
var EffortLevels = []string{EffortLow, EffortMedium, EffortHigh, EffortMax}

// NearestEffort maps an app-level effort to the closest one in supported
// (ties go up); "" when effort is "" or nothing is supported.
func NearestEffort(effort string, supported []string) string {
	if effort == "" || len(supported) == 0 {
		return ""
	}
	want := effortRank(effort)
	if want < 0 {
		return ""
	}
	best, bestD := "", 99
	for _, s := range supported {
		r := effortRank(s)
		if r < 0 {
			continue
		}
		d := r - want
		if d < 0 {
			d = -d*2 + 1 // prefer the higher level on a tie
		} else {
			d *= 2
		}
		if d < bestD {
			best, bestD = s, d
		}
	}
	return best
}

func effortRank(e string) int {
	for i, l := range EffortLevels {
		if l == e {
			return i
		}
	}
	return -1
}

// Attachment is a user attachment sent with a message.
type Attachment struct {
	ID, MIME, Name string
	Size           int64
	Width, Height  int
	// Kind is one of the Attach* constants.
	Kind string
	// Container: also upload it into the code execution container (code
	// execution is on and the model has a separate container,
	// AttachCaps.ContainerFiles).
	Container bool
	// ContainerOnly: deliver it only into the container, not as a document
	// (office files; text files above the context threshold). Adapters
	// that cannot (the tool was dropped) send a visible placeholder or, for
	// text, the document instead.
	ContainerOnly bool
	// FallbackDocument (a ContainerOnly text file): if the container is
	// unavailable after all (the code execution tool was dropped), it may
	// be sent as a document — the request's text budget has room for it.
	// Otherwise it becomes a visible placeholder (and is reported).
	FallbackDocument bool
}

// IsText reports a text attachment (sent as a text document).
func (a Attachment) IsText() bool { return a.Kind == AttachText }

// Message is one turn of the conversation sent upstream. Role is "user" or
// "assistant"; the system prompt travels separately in Request.System.
type Message struct {
	Role    string
	Content string
	// Attachments of a user message (already filtered to what the model
	// accepts; omitted ones are placeholders in Content).
	Attachments []Attachment
	// Raw is the provider's exact response for re-sending (Phase B).
	Raw []byte
}

// Tools are the server tools enabled for a request (Phases B/C).
type Tools struct {
	WebSearch, WebFetch, CodeExecution bool
	// WebSearchMaxUses / WebFetchMaxUses > 0 override the adapter's
	// per-turn caps (guest turns: the reserved S and F, design 3.3).
	WebSearchMaxUses, WebFetchMaxUses int
	// ForceDirect declares web search/fetch without dynamic filtering
	// (guests: dynamic filtering runs code execution under the hood).
	ForceDirect bool
	// WebFetchMaxContentTokens > 0 caps the text content of one fetched
	// page (guests). It does not apply to binary documents (PDF); see
	// Request.StepInputBound.
	WebFetchMaxContentTokens int
}

// Continuation describes the next request of a paused tool run
// (Anthropic pause_turn) before it is sent (design 3.3).
type Continuation struct {
	Frame int // number of the next frame (1 = the first continuation)
	// InputBound bounds the next request's input: the previous frame's
	// exact input plus the bytes of the assistant blocks it re-sends.
	InputBound int
	// InputSoFar is the billed input of the finished frames; StepsLeft
	// the server tool calls the turn may still make (Request.ToolStepLimit).
	InputSoFar    int
	StepsLeft     int
	OutputSoFar   int
	SearchesSoFar int
	FetchesSoFar  int
}

// ContinuationGate reserves what a continuation may use; an error means
// it must not be sent (the turn ends with pause_limit, reason quota).
type ContinuationGate func(ctx context.Context, c Continuation) error

// InputCounter is implemented by providers that count a request's input
// tokens exactly before it is sent (guest turns reserve that count).
type InputCounter interface {
	// CountInput returns the exact input tokens of req as the provider
	// would bill its first request.
	CountInput(ctx context.Context, req Request) (int, error)
}

// OutputLimiter is implemented by providers that know a model's output
// token cap (0 = unknown).
type OutputLimiter interface {
	OutputLimit(model string) int64
}

// Request is a chat completion request.
type Request struct {
	Model     string
	System    string
	Messages  []Message
	MaxTokens int // 0 = provider default

	// Files serves the attachments (nil = none can be read).
	Files FileSource
	Tools Tools
	// ClientTools are the functions this app runs for the model (MCP
	// connectors; nil = none, always nil for guests).
	ClientTools ClientTools
	// ShowThinking asks for displayable thinking summaries.
	ShowThinking bool
	// Effort is the app-level effort ("" = provider default).
	Effort string
	// Fast asks for fast mode (only where Capabilities.Fast).
	Fast bool
	// Container: Anthropic code execution container to reuse (the one of the
	// latest stored answer of this provider, see ContainerReuser); the
	// adapter retries without it when the API says it expired.
	Container string
	// FreshContainer: start code execution in a new container (a regenerate
	// or edit must not see the files and state of the output it replaces);
	// no container of the history is reused.
	FreshContainer bool
	// TurnBudget bounds the bytes the turn may accumulate (0 = none).
	TurnBudget int64
	// OutputBudget > 0 bounds the output tokens of the whole turn, all
	// continuations together (guests: the reserved M_out).
	OutputBudget int
	// Gate, if set, is asked before each continuation of a paused tool run
	// (guests: reserves its input); nil = continue freely (owner).
	Gate ContinuationGate
	// MaxContinuations >= 0 with a Gate caps the continuations of the
	// turn below the adapter's own cap.
	MaxContinuations int
	// StepInputBound > 0 (guests) bounds one sampling step's context: a
	// server tool loop re-reads its growing context inside one request, so
	// the adapter aborts the request once the frame's input plus what was
	// streamed since (tool results, generated blocks; a token is at least
	// one byte of text) exceeds it, or when a fetch returns a binary
	// document (PDF: its tokens are not bounded by its bytes). ToolStepLimit
	// > 0 caps the server tool calls of the turn (all frames) the same way.
	// The turn then ends as pause_limit (reason input_budget, binary_fetch
	// or tool_steps) with its usage not final.
	StepInputBound int
	ToolStepLimit  int
}

// EventType distinguishes stream events.
type EventType string

const (
	EventDelta     EventType = "delta"      // Text holds the next chunk of the text part Index
	EventUsage     EventType = "usage"      // Usage holds (possibly cumulative) token counts
	EventError     EventType = "error"      // Err holds the failure; terminal
	EventDone      EventType = "done"       // normal completion; terminal
	EventPartStart EventType = "part_start" // Part (type only) starts at Index
	EventPartDelta EventType = "part_delta" // Text appends to the (thinking) part Index
	EventPartEnd   EventType = "part_end"   // Part is the final state of Index (may come without a start)
	EventNotice    EventType = "notice"     // Notice for the UI
	// EventFile: File is a generated file (code execution output) belonging
	// to part Index (an Anthropic code_result, or a Gemini file part that
	// the API creates once the file is stored).
	EventFile EventType = "file"
)

// ContainerReuser is implemented by providers whose code execution runs in
// a reusable container (Anthropic): ReusableContainer returns the container
// recorded in a stored raw response (messages.provider_raw) if it is still
// usable with the current API key, else "".
type ContainerReuser interface {
	ReusableContainer(raw []byte) string
}

// Part is a display part as produced by an adapter (see db.Part for the
// stored form). Extra holds the part's other fields as a JSON object
// (tool_call: tool, input, error; sources: web, search_queries, ...; text:
// cites). On EventPartEnd it replaces the part's previous extra fields.
// Keys starting with "_" are stored but never sent to clients (e.g.
// sources._search_entry_point, the Gemini Search Suggestions HTML).
type Part struct {
	Type   string          `json:"type"`
	Text   string          `json:"text,omitempty"`
	Status string          `json:"status,omitempty"`
	Extra  json.RawMessage `json:"-"`
}

// SearchEntryPointKey is the server-only sources part field with the Gemini
// Search Suggestions HTML (searchEntryPoint.renderedContent), served by
// GET /api/messages/{id}/search-suggestion and never sent with messages.
const SearchEntryPointKey = "_search_entry_point"

// Notice kinds.
const (
	NoticeAttachmentsOmitted = "attachments_omitted"
	NoticeToolsEffective     = "tools_effective"
	NoticePauseLimit         = "pause_limit"
	// NoticeFilesFailed: generated files could not be stored (detail.count).
	NoticeFilesFailed = "files_failed"
)

// OmittedItem is one entry of an attachments_omitted notice (the same shape
// as the API's own: id, filename, reason).
type OmittedItem struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	Reason   string `json:"reason"`
}

// Notice is shown by the UI (SSE notice event).
type Notice struct {
	Kind   string         `json:"kind"`
	Detail map[string]any `json:"detail,omitempty"`
}

// Usage holds token counts. Later usage events supersede earlier ones.
// The server-only fields are not sent to clients (SSE usage keeps its
// shape) and drive guest settlement (design 3.4).
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	// ToolInputTokens: Gemini ToolUsePromptTokenCount (0 for guests: their
	// Gemini tools are off).
	ToolInputTokens int `json:"-"`
	// WebSearches / WebFetches: Anthropic usage.server_tool_use summed over
	// the frames.
	WebSearches int `json:"-"`
	WebFetches  int `json:"-"`
	// InputFinal: the input of every frame so far is known exactly.
	InputFinal bool `json:"-"`
	// Final: the final usage of every frame (output and tools included) is
	// known and no frame follows.
	Final bool `json:"-"`
	// Speed: the speed the API applied (Anthropic usage.speed, "fast" or
	// "standard"); "" when unknown or not reported (other providers).
	// Logged per turn, not sent to clients.
	Speed string `json:"-"`
}

// Event is one item of a stream.
type Event struct {
	Type       EventType
	Text       string
	Usage      Usage
	Err        error
	StopReason string // optional, on EventDone; normalized lower-case (see StopMaxTokens)
	// Index is the app part index (EventDelta, EventPart*). Adapters assign
	// it in order of first visible output.
	Index  int
	Part   *Part
	Notice *Notice
	File   *GeneratedFile // EventFile
	// Raw (EventDone only) is the provider's exact response for re-sending
	// to the same provider (messages.provider_raw); nil = none.
	Raw []byte
}

// StopMaxTokens is the normalized stop reason for "the output token limit
// was reached" (Anthropic max_tokens, Gemini MAX_TOKENS): the answer is cut.
const StopMaxTokens = "max_tokens"

// StopPauseLimit (on EventDone) means the server-side tool loop paused more
// often than the adapter continues it (Anthropic pause_turn): the answer is
// incomplete; it is stored as interrupted with error "pause_limit" and
// without raw frames.
const StopPauseLimit = "pause_limit"

// StopPauseTooLarge (on EventDone): a paused tool run could not be continued
// because the accumulated response outgrew the turn budget; stored like
// StopPauseLimit (interrupted, error "pause_too_large", no raw frames).
const StopPauseTooLarge = "pause_too_large"

// Provider is an LLM backend.
//
// Stream starts generation and returns a channel of events. Contract:
//   - the returned error covers failures before streaming begins;
//   - the channel ends with exactly one EventDone or EventError, then is closed;
//   - if ctx is cancelled the provider aborts the upstream request promptly and
//     closes the channel (it may skip the terminal event in that case);
//   - the consumer must drain the channel or cancel ctx.
type Provider interface {
	ID() string
	Name() string
	Models() []Model
	Stream(ctx context.Context, req Request) (<-chan Event, error)
}

// Recommender is optionally implemented by providers that have a preferred
// default model (used for new chats when it is available).
type Recommender interface {
	RecommendedModel() string
}

// FullNamer is optionally implemented by providers whose UI label is a
// short form of a longer official name (shown as a tooltip).
type FullNamer interface {
	FullName() string
}

// Registry holds the enabled providers in registration order.
type Registry struct {
	order []string
	byID  map[string]Provider

	defProvider, defModel string // configured default (DEFAULT_MODEL), optional
}

// NewRegistry builds a registry from the given providers (duplicates panic).
func NewRegistry(ps ...Provider) *Registry {
	r := &Registry{byID: map[string]Provider{}}
	for _, p := range ps {
		r.Register(p)
	}
	return r
}

// Register adds a provider.
func (r *Registry) Register(p Provider) {
	if _, dup := r.byID[p.ID()]; dup {
		panic("provider: duplicate id " + p.ID())
	}
	r.order = append(r.order, p.ID())
	r.byID[p.ID()] = p
}

// Get returns a provider by id.
func (r *Registry) Get(id string) (Provider, bool) {
	p, ok := r.byID[id]
	return p, ok
}

// List returns providers in registration order.
func (r *Registry) List() []Provider {
	out := make([]Provider, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id])
	}
	return out
}

// HasModel reports whether provider id offers model.
func (r *Registry) HasModel(id, model string) bool {
	p, ok := r.byID[id]
	if !ok {
		return false
	}
	for _, m := range p.Models() {
		if m.ID == model {
			return true
		}
	}
	return false
}

// SetDefault configures the preferred default provider/model. It is used by
// Default while that model is available.
func (r *Registry) SetDefault(providerID, model string) {
	r.defProvider, r.defModel = providerID, model
}

// Default returns the model for new chats: the configured default if it is
// available; otherwise the first provider (in registration order) that has
// models, using its recommended model when listed, else its first model.
// Empty strings if no provider has models.
func (r *Registry) Default() (providerID, model string) {
	if r.defProvider != "" && r.HasModel(r.defProvider, r.defModel) {
		return r.defProvider, r.defModel
	}
	for _, id := range r.order {
		p := r.byID[id]
		ms := p.Models()
		if len(ms) == 0 {
			continue
		}
		if rec, ok := p.(Recommender); ok {
			want := rec.RecommendedModel()
			for _, m := range ms {
				if m.ID == want {
					return id, want
				}
			}
		}
		return id, ms[0].ID
	}
	return "", ""
}

// IDs returns the registered ids, sorted (for logging).
func (r *Registry) IDs() []string {
	ids := append([]string(nil), r.order...)
	sort.Strings(ids)
	return ids
}
