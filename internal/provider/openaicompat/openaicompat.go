// Package openaicompat is a provider for OpenAI-compatible chat servers
// (Ollama, llama.cpp server, LM Studio, vLLM, ...). It talks to the
// /models and /chat/completions endpoints directly over HTTP (no SDK), and
// tolerates the usual dialect differences between those servers:
//
//   - "data:" with or without a space, comment and "event:" lines;
//   - a role-only first chunk; reasoning deltas (reasoning_content /
//     reasoning), which are not shown;
//   - usage in a separate chunk with empty choices, in the last choice chunk,
//     or missing entirely;
//   - a missing "data: [DONE]" after a finish_reason;
//   - streamed tool calls with or without index and id, whatever the
//     finish_reason says;
//   - error objects ({"error":{"message":...}}, {"error":"..."} or
//     {"object":"error","message":...}) as HTTP bodies or mid-stream chunks.
package openaicompat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"ai-chat/internal/provider"
)

// Options configures one endpoint.
type Options struct {
	// Name is the endpoint name from the config (UI label, error prefix).
	Name string
	// BaseURL is the API root, e.g. http://localhost:11434/v1 (a trailing
	// slash is tolerated).
	BaseURL string
	// APIKey is optional; when set it is sent as "Authorization: Bearer".
	APIKey string
	// Models are configured model ids: the static fallback list, and listed
	// first (in this order) once the server's listing is loaded.
	Models []string
	// HTTPClient overrides the HTTP client (tests). The default has no
	// overall timeout (streams are long) but bounded dial/TLS/header waits.
	HTTPClient *http.Client
	// MaxTokens is the default max_tokens (0 = not sent: server default).
	MaxTokens int
	// VisionModels lists the models that accept images: exact ids, or a
	// prefix ending in "*".
	VisionModels []string
}

// Provider implements provider.Provider for one OpenAI-compatible endpoint.
type Provider struct {
	name       string
	baseURL    string // without trailing slash
	host       string // host[:port] for messages (never the raw base_url: userinfo, query)
	apiKey     string
	configured []string
	vision     []string
	client     *http.Client
	maxTokens  int
	models     *provider.ModelCache

	mu sync.Mutex
	// noTools: models (or their chat template) that refused function tools,
	// not asked again until then.
	noTools map[string]time.Time
}

const (
	maxErrorBody = 4 << 10  // bytes of a non-2xx body that are read
	maxLine      = 16 << 20 // longest accepted SSE line
	maxListBody  = 8 << 20  // longest accepted /models body
)

// IDFor returns the provider id of the endpoint called name.
func IDFor(name string) string { return "openai-compat-" + name }

// New returns a provider for one endpoint. It does no network I/O.
func New(o Options) *Provider {
	base := strings.TrimRight(strings.TrimSpace(o.BaseURL), "/")
	host := "(invalid base_url)" // never the raw URL: it may hold credentials
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		host = u.Host
	}
	var client *http.Client
	if o.HTTPClient != nil {
		c := *o.HTTPClient
		client = &c
	} else {
		client = defaultClient()
	}
	// Never follow redirects (see httpError): a 3xx is reported as an error.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p := &Provider{
		name:      o.Name,
		baseURL:   base,
		host:      host,
		apiKey:    o.APIKey,
		client:    client,
		maxTokens: o.MaxTokens,
		vision:    o.VisionModels,
	}
	seen := map[string]bool{}
	var fallback []provider.Model
	for _, m := range o.Models {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		p.configured = append(p.configured, m)
		fallback = append(fallback, provider.Model{ID: m, Name: m})
	}
	p.models = provider.NewModelCache(p.ID(), fallback, p.listModels)
	return p
}

// defaultClient has no overall Timeout (it would cut long streams) but
// bounds connection setup and the wait for response headers. The header
// timeout is generous: a local server may load the model first.
func defaultClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
		ExpectContinueTimeout: time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          10,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr}
}

func (p *Provider) ID() string       { return IDFor(p.name) }
func (p *Provider) Name() string     { return p.name }
func (p *Provider) FullName() string { return "OpenAI-compatible: " + p.name }

// RecommendedModel is the first configured model ("" if none).
func (p *Provider) RecommendedModel() string {
	if len(p.configured) > 0 {
		return p.configured[0]
	}
	return ""
}

// Models returns the cached /models listing, or the configured models.
func (p *Provider) Models() []provider.Model { return p.models.Models() }

// ModelCache exposes the cache (tuning and synchronous refresh).
func (p *Provider) ModelCache() *provider.ModelCache { return p.models }

func (p *Provider) newRequest(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	return p.newRequestReader(ctx, method, path, rd)
}

// newRequestReader is newRequest with a streamed body (nil = none).
func (p *Provider) newRequestReader(ctx context.Context, method, path string, rd io.Reader) (*http.Request, error) {
	u, err := url.JoinPath(p.baseURL, path)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid base_url", p.name)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid base_url", p.name)
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	return req, nil
}

// listModels fetches GET /models. Order: configured models first (in config
// order, kept even if the server does not list them, e.g. aliases), then the
// remaining listed ids sorted alphabetically. Name = id.
func (p *Provider) listModels(ctx context.Context) ([]provider.Model, error) {
	req, err := p.newRequest(ctx, http.MethodGet, "models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, p.transportError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, p.httpError(ctx, resp, "")
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxListBody)).Decode(&body); err != nil {
		return nil, fmt.Errorf("%s: invalid /models response", p.name)
	}
	seen := map[string]bool{}
	out := make([]provider.Model, 0, len(p.configured)+len(body.Data))
	for _, id := range p.configured {
		seen[id] = true
		out = append(out, provider.Model{ID: id, Name: id})
	}
	var rest []string
	for _, d := range body.Data {
		if d.ID != "" && !seen[d.ID] {
			seen[d.ID] = true
			rest = append(rest, d.ID)
		}
	}
	sort.Strings(rest)
	for _, id := range rest {
		out = append(out, provider.Model{ID: id, Name: id})
	}
	if len(body.Data) == 0 {
		// Nothing served: report failure so the cache keeps the fallback
		// (the configured list) and retries later.
		return nil, fmt.Errorf("%s: the server lists no models", p.name)
	}
	return out, nil
}

// chatMessage content is a string, or content parts for a message with
// images.
type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
	// ToolCalls of an assistant message; ToolCallID of a "tool" message.
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // function
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type toolDef struct {
	Type     string `json:"type"` // function
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type chatRequest struct {
	Model         string        `json:"model"`
	Messages      []chatMessage `json:"messages"`
	Stream        bool          `json:"stream"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	MaxTokens  int       `json:"max_tokens,omitempty"`
	Tools      []toolDef `json:"tools,omitempty"`
	ToolChoice string    `json:"tool_choice,omitempty"`
}

// chunk is one streamed chat.completion.chunk (or an error object).
type chunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
			// reasoning_content / reasoning are deliberately not decoded.
			ToolCalls []toolCallDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error   json.RawMessage `json:"error"`
	Object  string          `json:"object"`
	Message string          `json:"message"`
}

// toolCallDelta is a fragment of a tool call: the first one has the id and
// name, the following ones more of the arguments.
type toolCallDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"` // a string; an object on some servers
	} `json:"function"`
}

// Bounds on the tool calls of one response.
const (
	maxToolCalls = 32
	maxToolInput = 1 << 20
)

// round is what one response (of the requests of a turn) produced.
type round struct {
	prev  provider.Usage // of the earlier responses
	usage provider.Usage // prev plus this response
	index int            // display part index of the response's text
	text  strings.Builder
	tools bool // function tools were declared
	calls []toolCall
	slots map[int]int // delta index -> calls index
}

// addCall merges a tool call fragment; false = over a bound.
func (r *round) addCall(d toolCallDelta) bool {
	k := len(r.calls) - 1
	if d.Index != nil {
		if s, ok := r.slots[*d.Index]; ok {
			k = s
		} else {
			k = -1
		}
	}
	// Some servers send several complete calls under one index (or none):
	// another id starts another call.
	if k < 0 || d.ID != "" && r.calls[k].ID != "" && d.ID != r.calls[k].ID || d.Index == nil && d.ID == "" && d.Function.Name != "" {
		if len(r.calls) == maxToolCalls {
			return false
		}
		k = len(r.calls)
		r.calls = append(r.calls, toolCall{Type: "function"})
		if d.Index != nil {
			if r.slots == nil {
				r.slots = map[int]int{}
			}
			r.slots[*d.Index] = k
		}
	}
	c := &r.calls[k]
	if d.ID != "" {
		c.ID = d.ID
	}
	if c.Function.Name == "" {
		c.Function.Name = d.Function.Name
	}
	var s string
	if a := d.Function.Arguments; len(a) > 0 && string(a) != "null" && json.Unmarshal(a, &s) != nil {
		s = string(a)
	}
	c.Function.Arguments += s
	return len(c.Function.Arguments) <= maxToolInput
}

// Stream starts a streaming chat completion.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("%s: no messages to send", p.name)
	}
	cr := chatRequest{Model: req.Model, Stream: true}
	cr.StreamOptions.IncludeUsage = true
	cr.MaxTokens = req.MaxTokens
	if cr.MaxTokens <= 0 {
		cr.MaxTokens = p.maxTokens
	}
	if strings.TrimSpace(req.System) != "" {
		cr.Messages = append(cr.Messages, chatMessage{Role: "system", Content: req.System})
	}
	var images int64
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, fmt.Errorf("%s: unsupported role %q", p.name, m.Role)
		}
		for _, a := range m.Attachments {
			images += a.Size
		}
		cr.Messages = append(cr.Messages, chatMessage{Role: m.Role, Content: m.Content})
	}
	if images > 0 && req.Files == nil {
		return nil, fmt.Errorf("%s: attachments without a file source", p.name)
	}
	clientTools := req.ClientTools
	if clientTools != nil && p.toolsRejected(req.Model) {
		clientTools = nil
	}
	if clientTools != nil {
		for _, d := range clientTools.Defs() {
			t := toolDef{Type: "function"}
			t.Function.Name, t.Function.Description, t.Function.Parameters = d.Name, d.Description, d.Schema
			cr.Tools = append(cr.Tools, t)
		}
	}
	build := func() (*http.Request, error) {
		body, err := json.Marshal(cr)
		if err != nil {
			return nil, fmt.Errorf("%s: encoding request: %w", p.name, err)
		}
		hreq, err := p.newRequest(ctx, http.MethodPost, "chat/completions", body)
		if err != nil {
			return nil, err
		}
		hreq.Header.Set("Accept", "text/event-stream")
		return hreq, nil
	}
	var hreq *http.Request
	if images == 0 {
		var err error
		if hreq, err = build(); err != nil {
			return nil, err
		}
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
		toolsOff := func() bool {
			return send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeToolsEffective,
				Detail: map[string]any{"connectors": false}}})
		}
		if req.ClientTools != nil && clientTools == nil && !toolsOff() {
			return
		}
		r := &round{tools: clientTools != nil}
		for rounds := 1; ; rounds++ {
			ev, ok := p.complete(ctx, cr, req, hreq, r, send)
			hreq = nil
			if !ok || ctx.Err() != nil {
				return
			}
			if rounds == 1 && r.tools && ev.Type == provider.EventError && len(r.calls) == 0 && r.text.Len() == 0 &&
				toolsRefused(ev.Err) {
				// The model has no tool support: answer without.
				slog.InfoContext(ctx, "openai-compat: the model does not take tools; retrying without", "provider", p.ID(), "model", req.Model)
				p.rejectTools(req.Model)
				cr.Tools, clientTools = nil, nil
				r = &round{}
				if !toolsOff() {
					return
				}
				continue
			}
			// A cut or blocked response is not continued.
			if len(r.calls) == 0 || ev.Type != provider.EventDone || ev.StopReason == provider.StopMaxTokens {
				send(ev)
				return
			}
			if rounds > provider.MaxToolRounds { // called although forbidden
				if send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticePauseLimit,
					Detail: map[string]any{"reason": "tool_rounds"}}}) {
					send(provider.Event{Type: provider.EventDone, StopReason: provider.StopPauseLimit})
				}
				return
			}
			next := &round{prev: r.usage, index: r.index, tools: true}
			if r.text.Len() > 0 {
				next.index++
			}
			var results []chatMessage
			for k := range r.calls {
				c := &r.calls[k]
				if c.ID == "" {
					c.ID = fmt.Sprintf("call_%d_%d", rounds, k)
				}
				o := provider.RunTool(ctx, clientTools, provider.ToolUse{Name: c.Function.Name, Input: json.RawMessage(c.Function.Arguments)}, next.index, send)
				if ctx.Err() != nil {
					return
				}
				next.index++
				if !json.Valid([]byte(c.Function.Arguments)) {
					c.Function.Arguments = "{}" // chat templates parse it
				}
				if rounds == provider.MaxToolRounds {
					o.Text += provider.LastToolRoundNote
				}
				results = append(results, chatMessage{Role: "tool", Content: o.Text, ToolCallID: c.ID})
			}
			cr.Messages = append(cr.Messages, chatMessage{Role: "assistant", Content: r.text.String(), ToolCalls: r.calls})
			cr.Messages = append(cr.Messages, results...)
			if rounds == provider.MaxToolRounds {
				cr.ToolChoice = "none"
			}
			if images == 0 {
				var err error
				if hreq, err = build(); err != nil {
					send(p.errEvent(err))
					return
				}
			}
			r = next
		}
	}()
	return ch, nil
}

// toolsRefused: the error says the model takes no function tools.
func toolsRefused(err error) bool {
	return err != nil && provider.ClientToolsRejected(provider.StatusOf(err), err.Error())
}

func (p *Provider) toolsRejected(model string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().Before(p.noTools[model])
}

func (p *Provider) rejectTools(model string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.noTools == nil {
		p.noTools = map[string]time.Time{}
	}
	p.noTools[model] = time.Now().Add(time.Hour)
}

// complete runs one request (hreq, or cr with a streamed body if nil) and
// returns its terminal event; ok is false when the stream was abandoned.
func (p *Provider) complete(ctx context.Context, cr chatRequest, req provider.Request, hreq *http.Request, r *round,
	send func(provider.Event) bool) (ev provider.Event, ok bool) {
	// With images the JSON body is streamed: each image is read from
	// storage and base64-encoded straight into the request (constant
	// memory; nothing large is built, so no big-buffer budget is needed).
	var bodyErr chan error
	if hreq == nil {
		pr, pw := io.Pipe()
		bodyErr = make(chan error, 1)
		go func() {
			err := p.writeBody(ctx, pw, cr, req)
			bodyErr <- err
			pw.CloseWithError(err)
		}()
		defer pr.Close()
		var err error
		if hreq, err = p.newRequestReader(ctx, http.MethodPost, "chat/completions", pr); err != nil {
			return p.errEvent(err), true
		}
		hreq.Header.Set("Accept", "text/event-stream")
	}
	// The request runs here, not on the caller's goroutine, so the
	// caller's loop keeps running while a local model loads.
	resp, err := p.client.Do(hreq)
	if err != nil {
		if ctx.Err() == nil {
			if bodyErr != nil {
				select {
				case berr := <-bodyErr:
					if berr != nil {
						err = berr // reading an attachment failed
					}
				default:
				}
			}
			var pe *provider.Error
			if !errors.As(err, &pe) {
				err = p.transportError(ctx, err)
			}
		}
		return p.errEvent(err), ctx.Err() == nil
	}
	defer resp.Body.Close() // with ctx cancelled this aborts the upstream request
	if resp.StatusCode/100 != 2 {
		return p.errEvent(p.httpError(ctx, resp, req.Model)), ctx.Err() == nil
	}
	return p.readStream(ctx, resp.Body, r, send)
}

// writeBody streams the chat request as JSON; messages with attachments
// become content parts with base64 data URLs (images first, then the text),
// encoded while they are read from storage. Base64 needs no JSON escaping.
func (p *Provider) writeBody(ctx context.Context, w io.Writer, cr chatRequest, req provider.Request) error {
	msgs := cr.Messages
	cr.Messages = nil
	head, err := json.Marshal(cr)
	if err != nil {
		return err
	}
	const hole = `"messages":null`
	i := bytes.Index(head, []byte(hole))
	if i < 0 {
		return errors.New("encoding request: messages field not found")
	}
	bw := bufio.NewWriterSize(w, 32<<10)
	bw.Write(head[:i])
	bw.WriteString(`"messages":[`)
	off := 0 // a leading system message
	if len(msgs) > 0 && msgs[0].Role == "system" {
		off = 1
	}
	for k, m := range msgs {
		if k > 0 {
			bw.WriteByte(',')
		}
		var atts []provider.Attachment
		if k >= off && k-off < len(req.Messages) { // then come this turn's tool calls
			atts = req.Messages[k-off].Attachments
		}
		if len(atts) == 0 {
			b, err := json.Marshal(m)
			if err != nil {
				return err
			}
			bw.Write(b)
			continue
		}
		role, _ := json.Marshal(m.Role)
		bw.WriteString(`{"role":` + string(role) + `,"content":[`)
		for n, a := range atts {
			if n > 0 {
				bw.WriteByte(',')
			}
			if a.IsText() {
				if err := p.writeTextPart(ctx, bw, req.Files, a); err != nil {
					return err
				}
				continue
			}
			mime, _ := json.Marshal("data:" + a.MIME + ";base64,")
			bw.WriteString(`{"type":"image_url","image_url":{"url":` + string(mime[:len(mime)-1]))
			if err := p.encodeAttachment(ctx, bw, req.Files, a); err != nil {
				return err
			}
			bw.WriteString(`"}}`)
		}
		if text, _ := m.Content.(string); strings.TrimSpace(text) != "" {
			b, _ := json.Marshal(contentPart{Type: "text", Text: text})
			bw.WriteByte(',')
			bw.Write(b)
		}
		bw.WriteString(`]}`)
	}
	bw.WriteString(`]`)
	bw.Write(head[i+len(hole):])
	return bw.Flush()
}

// writeTextPart writes a text file as a text content part, wrapped in a
// <file name="…"> element so the model knows its name and where it ends
// (a "</file" in the contents is written as "<\/file")
// (text files are at most a few MiB; the request text budget bounds them).
func (p *Provider) writeTextPart(ctx context.Context, w io.Writer, files provider.FileSource, a provider.Attachment) error {
	body, err := files.Open(ctx, a.ID)
	if err != nil {
		return err
	}
	defer body.Close()
	name := strings.NewReplacer(`&`, "&amp;", `"`, "&quot;", `<`, "&lt;", `>`, "&gt;").Replace(a.Name)
	head, _ := json.Marshal("<file name=\"" + name + "\">\n")
	if _, err := io.WriteString(w, `{"type":"text","text":`+string(head[:len(head)-1])); err != nil {
		return err
	}
	// The contents are escaped while they stream from storage (constant
	// memory, like the images): nothing is built in memory.
	n, err := writeJSONText(w, bufio.NewReaderSize(io.LimitReader(body, a.Size+1), 32<<10))
	if err == nil && n != a.Size {
		err = fmt.Errorf("read %d bytes, expected %d", n, a.Size)
	}
	if err != nil {
		return provider.NewError(provider.KindAttachment, p.name, 0, "reading "+a.Name+" failed: "+err.Error())
	}
	provider.NoteActivity(ctx)
	_, err = io.WriteString(w, `\n</file>"}`)
	return err
}

// writeJSONText writes r's bytes as the inside of a JSON string ('"', '\\'
// and control bytes escaped; the stored text is valid UTF-8, so other
// bytes pass through), with every "</file" (any case) written as "<\\/file"
// so the contents cannot fake the end of the <file> element. It returns
// the number of bytes read.
func writeJSONText(w io.Writer, r *bufio.Reader) (int64, error) {
	bw, ok := w.(*bufio.Writer)
	if !ok {
		bw = bufio.NewWriterSize(w, 32<<10)
		defer bw.Flush()
	}
	const hexd = "0123456789abcdef"
	var n int64
	for {
		c, err := r.ReadByte()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		n++
		switch {
		case c == '"':
			bw.WriteString(`\"`)
		case c == '\\':
			bw.WriteString(`\\`)
		case c == '\n':
			bw.WriteString(`\n`)
		case c == '\r':
			bw.WriteString(`\r`)
		case c == '\t':
			bw.WriteString(`\t`)
		case c < 0x20:
			bw.WriteString(`\u00`)
			bw.WriteByte(hexd[c>>4])
			bw.WriteByte(hexd[c&0xF])
		case c == '<':
			if next, _ := r.Peek(5); len(next) == 5 && next[0] == '/' && strings.EqualFold(string(next[1:]), "file") {
				bw.WriteString(`<\\`) // "<\" in the text, then "/file" follows as is
				continue
			}
			bw.WriteByte(c)
		default:
			bw.WriteByte(c)
		}
	}
}

// encodeAttachment writes a's bytes as base64, checking the length.
func (p *Provider) encodeAttachment(ctx context.Context, w io.Writer, files provider.FileSource, a provider.Attachment) error {
	body, err := files.Open(ctx, a.ID)
	if err != nil {
		return err
	}
	defer body.Close()
	enc := base64.NewEncoder(base64.StdEncoding, w)
	n, err := io.Copy(enc, io.LimitReader(body, a.Size+1))
	if err == nil {
		err = enc.Close()
	}
	if err == nil && n != a.Size {
		err = fmt.Errorf("read %d bytes, expected %d", n, a.Size)
	}
	if err != nil {
		return provider.NewError(provider.KindAttachment, p.name, 0, "reading "+a.Name+" failed: "+err.Error())
	}
	provider.NoteActivity(ctx)
	return nil
}

// textMaxBytes caps the text files of one request.
const textMaxBytes = 1 << 20

// Caps: images (inline, at most 8 MiB per request) for the configured
// vision models; text files for all; PDFs and office files are never sent
// (placeholders).
func (p *Provider) Caps(model string) provider.Capabilities {
	// Text files go into the message as text parts (every model); local
	// models have small contexts, so at most textMaxBytes per request.
	c := provider.Capabilities{Efforts: []string{}, Attach: provider.AttachCaps{Text: true}, MaxTextBytes: textMaxBytes,
		ClientTools: !p.toolsRejected(model)}
	for _, v := range p.vision {
		if v == model || (strings.HasSuffix(v, "*") && strings.HasPrefix(model, strings.TrimSuffix(v, "*"))) {
			c.Images, c.GIF = true, true
			c.MaxInlineBytes = 8 << 20
			c.MaxMediaBlocks = 20
			break
		}
	}
	return c
}

var _ provider.CapsProvider = (*Provider)(nil)

// readStream parses the SSE body, sending deltas and usage, and returns the
// terminal event. ok is false when the stream was abandoned (send failed:
// ctx cancelled), in which case no terminal event is due.
//
// SSE framing per the HTML spec: lines end with "\r\n", "\n" or "\r"; a
// leading BOM is dropped; an event's "data:" lines are joined with "\n" and
// dispatched at the blank line that ends the event (or at EOF); comments and
// other fields are ignored. Each event's data is one JSON chunk or [DONE].
func (p *Provider) readStream(ctx context.Context, body io.Reader, r *round, send func(provider.Event) bool) (ev provider.Event, ok bool) {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	sc.Split(scanSSELines)
	var (
		finish  string   // last finish_reason seen
		data    []string // data lines of the event being assembled
		sawData bool
		raw     strings.Builder // body text while no data line was seen (bare JSON errors)
		first   = true
	)
	// dispatch handles one assembled event; done reports a terminal event.
	dispatch := func() (ev provider.Event, done, ok bool) {
		payload := strings.TrimSpace(strings.Join(data, "\n"))
		data = data[:0]
		switch payload {
		case "":
			return provider.Event{}, false, true
		case "[DONE]":
			if finish == "" {
				finish = "stop"
			}
			return p.finishEvent(finish), true, true
		}
		var c chunk
		if err := json.Unmarshal([]byte(payload), &c); err != nil {
			slog.WarnContext(ctx, "openai-compat: undecodable stream chunk", "provider", p.ID(), "err", err)
			return p.errEvent(p.err(provider.KindProvider, 0, "the server sent a malformed stream chunk")), true, true
		}
		if msg, isErr := c.errorMessage(); isErr {
			return p.errEvent(p.messageError(ctx, msg)), true, true
		}
		if len(c.Choices) > 0 {
			ch0 := c.Choices[0]
			if ch0.Delta.Content != "" {
				if r.tools {
					r.text.WriteString(ch0.Delta.Content)
				}
				if !send(provider.Event{Type: provider.EventDelta, Index: r.index, Text: ch0.Delta.Content}) {
					return provider.Event{}, true, false
				}
			}
			if r.tools {
				for _, d := range ch0.Delta.ToolCalls {
					if !r.addCall(d) {
						return p.errEvent(p.err(provider.KindProvider, 0, "the server sent too many or too large tool calls")), true, true
					}
				}
			}
			if ch0.FinishReason != nil && *ch0.FinishReason != "" {
				finish = strings.ToLower(*ch0.FinishReason)
			}
		}
		if c.Usage != nil {
			// The usage chunk comes after the finish reason: final (design 3.4).
			// A response that ended in tool calls is followed by another.
			last := len(r.calls) == 0
			r.usage = provider.Usage{InputTokens: r.prev.InputTokens + c.Usage.PromptTokens, OutputTokens: r.prev.OutputTokens + c.Usage.CompletionTokens,
				InputFinal: last, Final: last}
			if !send(provider.Event{Type: provider.EventUsage, Usage: r.usage}) {
				return provider.Event{}, true, false
			}
		}
		return provider.Event{}, false, true
	}
	for sc.Scan() {
		// Any line (comments/keep-alives and reasoning deltas included)
		// is upstream activity.
		provider.NoteActivity(ctx)
		line := sc.Text()
		if first {
			line = strings.TrimPrefix(line, "\uFEFF")
			first = false
		}
		if !sawData && raw.Len() < maxErrorBody {
			raw.WriteString(line)
			raw.WriteByte('\n')
		}
		switch {
		case line == "":
			if len(data) == 0 {
				continue
			}
			if ev, done, ok := dispatch(); done || !ok {
				return ev, ok
			}
		case strings.HasPrefix(line, ":"):
			// comment / keep-alive
		case line == "data" || strings.HasPrefix(line, "data:"):
			v := strings.TrimPrefix(strings.TrimPrefix(line, "data"), ":")
			data = append(data, strings.TrimPrefix(v, " "))
			sawData = true
		}
	}
	if ctx.Err() != nil {
		return provider.Event{}, false
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return p.errEvent(p.err(provider.KindProvider, 0, "the server sent an oversized stream line")), true
		}
		return p.errEvent(p.err(provider.KindProvider, 0, "reading the response stream failed: "+p.redact(err.Error()))), true
	}
	if len(data) > 0 { // last event without its terminating blank line
		if ev, done, ok := dispatch(); done || !ok {
			return ev, ok
		}
	}
	if finish != "" { // some servers omit [DONE]
		return p.finishEvent(finish), true
	}
	if !sawData {
		// A 200 response that is not SSE at all, e.g. a (pretty-printed)
		// JSON error body.
		var c chunk
		if json.Unmarshal([]byte(strings.TrimSpace(raw.String())), &c) == nil {
			if msg, isErr := c.errorMessage(); isErr {
				return p.errEvent(p.messageError(ctx, msg)), true
			}
		}
	}
	return p.errEvent(p.err(provider.KindProvider, 0, "the response stream ended unexpectedly")), true
}

// scanSSELines is a bufio.SplitFunc for SSE lines, which may end with
// "\r\n", "\n" or a bare "\r". A final line without an ending is returned
// at EOF.
func scanSSELines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		switch b {
		case '\n':
			return i + 1, data[:i], nil
		case '\r':
			if i+1 < len(data) {
				if data[i+1] == '\n' {
					return i + 2, data[:i], nil
				}
				return i + 1, data[:i], nil
			}
			if atEOF {
				return i + 1, data[:i], nil
			}
			return 0, nil, nil // need one more byte to tell "\r" from "\r\n"
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (p *Provider) errEvent(err error) provider.Event {
	return provider.Event{Type: provider.EventError, Err: err}
}

// finishEvent maps a finish_reason to the terminal event.
func (p *Provider) finishEvent(finish string) provider.Event {
	switch finish {
	case "length":
		return provider.Event{Type: provider.EventDone, StopReason: provider.StopMaxTokens}
	case "content_filter":
		return p.errEvent(p.err(provider.KindProvider, 0, "the response was blocked by the server's content filter"))
	}
	return provider.Event{Type: provider.EventDone, StopReason: finish}
}

// errorMessage reports whether the chunk is an error object and its message.
func (c *chunk) errorMessage() (string, bool) {
	if len(c.Error) > 0 && string(c.Error) != "null" {
		return errorText(c.Error), true
	}
	if c.Object == "error" {
		return c.Message, true
	}
	return "", false
}

// errorText extracts the message of an "error" value: an object with
// "message" or a plain string.
func errorText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &o) == nil && o.Message != "" {
		return o.Message
	}
	return string(raw)
}

// bodyMessage extracts a human-readable message from a non-2xx body: the
// OpenAI {"error":{"message"}}, {"error":"..."}, vLLM {"message"} or
// FastAPI {"detail":"..."} shapes, else the trimmed raw text.
func bodyMessage(b []byte) string {
	var body struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Detail  json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(b, &body) == nil {
		switch {
		case len(body.Error) > 0 && string(body.Error) != "null":
			return errorText(body.Error)
		case body.Message != "":
			return body.Message
		case len(body.Detail) > 0:
			return errorText(body.Detail)
		}
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// err builds a *provider.Error for this endpoint.
func (p *Provider) err(kind string, status int, detail string) error {
	return provider.NewError(kind, p.name, status, detail)
}

// httpError maps a non-2xx response to a short user-facing error. model is
// the requested model ("" for the listing).
func (p *Provider) httpError(ctx context.Context, resp *http.Response, model string) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	// Redact the full text before truncating, so a key crossing the cut
	// cannot leak its prefix.
	msg := provider.Truncate(p.redact(bodyMessage(b)), 300)
	status := resp.StatusCode
	slog.WarnContext(ctx, "openai-compat api error", "provider", p.ID(), "status", status, "message", msg)
	detail := ""
	if msg != "" {
		detail = ": " + msg
	}
	e := func(kind, text string) error { return p.err(kind, status, text) }
	switch {
	case status/100 == 3:
		// Redirects are not followed: they could carry the API key to
		// another host, and a POST would be replayed as a GET.
		return e(provider.KindProvider, fmt.Sprintf("the server answered with a redirect (%d), which is not followed; check base_url", status))
	case status == http.StatusUnauthorized:
		return e(provider.KindAuth, "invalid or missing API key (401)")
	case status == http.StatusForbidden:
		return e(provider.KindAuth, "permission denied (403)"+detail)
	case status == http.StatusTooManyRequests:
		return e(provider.KindRateLimit, "rate limit exceeded or server busy (429); wait a moment and try again")
	case provider.IsContextTooLong(msg):
		return e(provider.KindContextTooLong, provider.ContextTooLongDetail)
	case status == http.StatusNotFound && model != "":
		return e(provider.KindProvider, fmt.Sprintf("model %q not found (404); check the model name and base_url%s", model, detail))
	case status == http.StatusNotFound:
		return e(provider.KindProvider, "not found (404); check base_url")
	case status == http.StatusRequestEntityTooLarge:
		return e(provider.KindContextTooLong, "request too large (413)")
	case status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout:
		return e(provider.KindTimeout, fmt.Sprintf("the request timed out upstream (%d); try again", status))
	case status == http.StatusServiceUnavailable:
		return e(provider.KindOverloaded, fmt.Sprintf("server error (%d)%s", status, detail))
	case status >= 500:
		return e(provider.KindProvider, fmt.Sprintf("server error (%d)%s", status, detail))
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return e(provider.KindProvider, fmt.Sprintf("invalid request (%d)%s", status, detail))
	default:
		return e(provider.KindProvider, fmt.Sprintf("error %d%s", status, detail))
	}
}

// messageError maps a mid-stream error message.
func (p *Provider) messageError(ctx context.Context, msg string) error {
	msg = provider.Truncate(p.redact(msg), 300)
	slog.WarnContext(ctx, "openai-compat stream error", "provider", p.ID(), "message", msg)
	if provider.IsContextTooLong(msg) {
		return p.err(provider.KindContextTooLong, 0, provider.ContextTooLongDetail)
	}
	if msg == "" {
		msg = "unknown error"
	}
	return p.err(provider.KindProvider, 0, msg)
}

// transportError maps a failed request (no HTTP response) to a user-facing
// error. It names only the host, never the URL (userinfo, query).
func (p *Provider) transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", p.name, ctx.Err())
	}
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		return p.err(provider.KindTimeout, 0, "timed out waiting for "+p.host)
	}
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &opErr) || errors.As(err, &dnsErr) {
		return p.err(provider.KindProvider, 0, "cannot reach "+p.host)
	}
	// Other failures (TLS, protocol): the url.Error text holds the full
	// URL, so report only the underlying cause.
	var uerr *url.Error
	if errors.As(err, &uerr) {
		err = uerr.Err
	}
	return p.err(provider.KindProvider, 0, fmt.Sprintf("request to %s failed: %s", p.host, provider.Truncate(p.redact(err.Error()), 300)))
}

// redact removes the API key from s. Keys of any length are redacted; a
// very short key could match unrelated text, which only over-redacts.
func (p *Provider) redact(s string) string { return provider.Redact(s, p.apiKey) }

var (
	_ provider.Provider    = (*Provider)(nil)
	_ provider.Recommender = (*Provider)(nil)
	_ provider.FullNamer   = (*Provider)(nil)
)
