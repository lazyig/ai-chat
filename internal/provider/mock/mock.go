// Package mock is a fake provider that streams a canned markdown answer.
// Useful for UI development and tests without API keys.
//
// Magic phrases in the last user message:
//   - "[error]"  emits an error event halfway through the answer;
//   - "[short]"  answers with a single short sentence;
//   - "[long]"   repeats the canned answer three times (to test scrolling);
//   - "[wide]"   long code line, long URL and a wide table (layout checks);
//   - "[huge]"   20 canned answers plus the wide content, streamed 5x
//     faster (rendering performance while streaming);
//   - "[think]"  thinking only, no answer (an error), when thinking is shown;
//   - "[nousage]" no usage events at all (guest settlement charges the
//     whole reservation);
//   - "[mcp:search QUERY]" and "[mcp:call SERVER TOOL {json}]" call the
//     connectors' functions, in order, before answering with their output
//     (with connectors on).
//
// With ShowThinking a short thinking part comes first; attachments of the
// last user message are read and listed (name, type, bytes, sha256), and
// the effort is echoed.
package mock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"ai-chat/internal/provider"
)

// Provider implements provider.Provider.
type Provider struct {
	// Delay between words. Zero means no delay (tests).
	Delay time.Duration
}

// New returns a mock provider with a human-ish streaming delay.
func New() *Provider { return &Provider{Delay: 25 * time.Millisecond} }

func (p *Provider) ID() string   { return "mock" }
func (p *Provider) Name() string { return "Mock" }

func (p *Provider) Models() []provider.Model {
	return []provider.Model{
		{ID: "mock-fast", Name: "Mock Fast"},
		{ID: "mock-slow", Name: "Mock Slow"},
	}
}

const canned = "Here is a **mock** answer so you can check rendering.\n\n" +
	"## Code\n\n" +
	"```go\n" +
	"package main\n\n" +
	"import \"fmt\"\n\n" +
	"func main() {\n" +
	"\tfor i := 0; i < 3; i++ {\n" +
	"\t\tfmt.Println(\"hello\", i)\n" +
	"\t}\n" +
	"}\n" +
	"```\n\n" +
	"## Table\n\n" +
	"| Provider | Streaming | Notes |\n" +
	"|---|:---:|---|\n" +
	"| anthropic | yes | Claude models |\n" +
	"| google | yes | Gemini via AI Studio or Vertex |\n" +
	"| mock | yes | *this one* |\n\n" +
	"## Math\n\n" +
	"Inline math like $e^{i\\pi} + 1 = 0$ and $\\sum_{k=1}^{n} k = \\frac{n(n+1)}{2}$ should render, as should a block:\n\n" +
	"$$\n\\int_0^1 x^2\\,dx = \\frac{1}{3}\n$$\n\n" +
	"- [x] GFM task list\n" +
	"- [ ] ~~strikethrough~~ works too\n\n" +
	"> You said: "

const wide = "A long URL: https://example.com/a/very/long/path/that/keeps/going/and/going/without/any/breaks/" +
	"0123456789abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz?query=param&another=value\n\n" +
	"```python\n" +
	"result = some_function_with_a_long_name(argument_one=1, argument_two=2, argument_three=3, argument_four=4, argument_five=5, argument_six=6)\n" +
	"print(result)\n" +
	"```\n\n" +
	"| Column one | Column two | Column three | Column four | Column five | Column six | Column seven | Column eight |\n" +
	"|---|---|---|---|---|---|---|---|\n" +
	"| alpha value | beta value | gamma value | delta value | epsilon value | zeta value | eta value | theta value |\n" +
	"| 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 |\n\n" +
	"Averyveryverylongwordwithoutanyspacesthatcouldbreakthelayoutifnothandledproperlyabcdefghijklmnopqrstuvwxyz.\n\n"

// Caps: the mock accepts every attachment type and shows thinking.
func (p *Provider) Caps(string) provider.Capabilities {
	return provider.Capabilities{Images: true, PDF: true, GIF: true, ThinkingDisplay: true,
		Efforts: append([]string(nil), provider.EffortLevels...), MaxMediaBlocks: 100,
		// Text files yes; office files need code execution, which the mock
		// does not have.
		Attach: provider.AttachCaps{Text: true}, ClientTools: true}
}

var mcpPhrase = regexp.MustCompile(`\[mcp:(search|call) ([^\]{]*)(\{.*?\})?\]`)

// clientCalls are the function calls the magic phrases ask for.
func clientCalls(text string) []provider.ToolUse {
	var out []provider.ToolUse
	for _, m := range mcpPhrase.FindAllStringSubmatch(text, -1) {
		name, in := "mcp_search_tools", map[string]any{"query": strings.TrimSpace(m[2])}
		if m[1] == "call" {
			server, tool, _ := strings.Cut(strings.TrimSpace(m[2]), " ")
			name, in = "mcp_call_tool", map[string]any{"server": server, "tool": strings.TrimSpace(tool), "arguments": m[3]}
		}
		b, _ := json.Marshal(in)
		out = append(out, provider.ToolUse{Name: name, Input: b})
	}
	return out
}

// describe reads the attachments and lists them.
func describe(ctx context.Context, files provider.FileSource, as []provider.Attachment) string {
	var b strings.Builder
	for _, a := range as {
		line := fmt.Sprintf("- %s (%s, %d bytes", a.Name, a.MIME, a.Size)
		if files != nil {
			if r, err := files.Open(ctx, a.ID); err != nil {
				line += ", unreadable: " + err.Error()
			} else {
				h := sha256.New()
				n, _ := io.Copy(h, r)
				r.Close()
				line += fmt.Sprintf(", read %d, sha256 %s", n, hex.EncodeToString(h.Sum(nil))[:16])
			}
		}
		b.WriteString(line + ")\n")
	}
	return b.String()
}

// Stream emits the canned answer word by word.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	var last string
	var lastAtt []provider.Attachment
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			last = req.Messages[i].Content
			lastAtt = req.Messages[i].Attachments
			break
		}
	}

	var text string
	switch {
	case strings.Contains(last, "[short]"):
		text = "This is a short mock reply."
	case strings.Contains(last, "[huge]"):
		text = strings.Repeat(canned+quote(last)+"\n\n---\n\n", 20) + wide
	case strings.Contains(last, "[long]"):
		text = strings.Repeat(canned+quote(last)+"\n\n---\n\n", 3)
	case strings.Contains(last, "[wide]"):
		text = wide + canned + quote(last)
	default:
		text = canned + quote(last)
	}
	if len(lastAtt) > 0 {
		text = "Attachments:\n" + describe(ctx, req.Files, lastAtt) + "\n" + text
	}
	if req.Effort != "" {
		text = "Effort: " + req.Effort + "\n\n" + text
	}
	thinkOnly := strings.Contains(last, "[think]") && req.ShowThinking
	if thinkOnly {
		text = ""
	}
	failAt := -1
	chunks := splitKeepSpace(text)
	if strings.Contains(last, "[error]") {
		failAt = len(chunks) / 2
	}

	delay := p.Delay
	if req.Model == "mock-slow" && delay > 0 {
		delay *= 4
	}
	if strings.Contains(last, "[huge]") {
		delay /= 5
	}

	inTokens := len(strings.Fields(req.System))
	for _, m := range req.Messages {
		inTokens += len(strings.Fields(m.Content))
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
		var timer *time.Timer
		if delay > 0 {
			timer = time.NewTimer(delay)
			defer timer.Stop()
		}
		noUsage := strings.Contains(last, "[nousage]")
		if !noUsage && !send(provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: inTokens, InputFinal: true}}) {
			return
		}
		textIdx := 0
		if req.ShowThinking {
			textIdx = 1
			if !send(provider.Event{Type: provider.EventPartStart, Index: 0, Part: &provider.Part{Type: "thinking"}}) {
				return
			}
			for _, w := range splitKeepSpace("Let me think about this mock question carefully. ") {
				if timer != nil {
					timer.Reset(delay)
					select {
					case <-timer.C:
					case <-ctx.Done():
						return
					}
				}
				if !send(provider.Event{Type: provider.EventPartDelta, Index: 0, Text: w}) {
					return
				}
			}
		}
		if req.ClientTools != nil {
			for _, use := range clientCalls(last) {
				r := provider.RunTool(ctx, req.ClientTools, use, textIdx, send)
				if ctx.Err() != nil {
					return
				}
				textIdx++
				if !send(provider.Event{Type: provider.EventDelta, Index: textIdx, Text: "Tool said: " + provider.Truncate(r.Text, 300) + "\n\n"}) {
					return
				}
				textIdx++
			}
		}
		for i, c := range chunks {
			if i == failAt {
				send(provider.Event{Type: provider.EventError, Err: errors.New("mock: simulated upstream error")})
				return
			}
			if timer != nil {
				timer.Reset(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					return
				}
			} else if ctx.Err() != nil {
				return
			}
			if !send(provider.Event{Type: provider.EventDelta, Index: textIdx, Text: c}) {
				return
			}
		}
		if !noUsage && !send(provider.Event{Type: provider.EventUsage, Usage: provider.Usage{InputTokens: inTokens, OutputTokens: len(chunks),
			InputFinal: true, Final: true}}) {
			return
		}
		send(provider.Event{Type: provider.EventDone, StopReason: "end_turn"})
	}()
	return ch, nil
}

// CountInput implements provider.InputCounter for guest checks: a
// quarter of the request's bytes (system prompt and messages), at least the
// number of words the stream reports.
func (p *Provider) CountInput(ctx context.Context, req provider.Request) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n, words := len(req.System), len(strings.Fields(req.System))
	for _, m := range req.Messages {
		n += len(m.Content)
		words += len(strings.Fields(m.Content))
	}
	return max(n/4, words), nil
}

// OutputLimit implements provider.OutputLimiter.
func (p *Provider) OutputLimit(string) int64 { return 8192 }

func quote(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(nothing)"
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return strings.ReplaceAll(s, "\n", " ")
}

// splitKeepSpace splits text into word chunks, each carrying its trailing whitespace.
func splitKeepSpace(s string) []string {
	var out []string
	start := 0
	inSpace := false
	for i, r := range s {
		isSpace := r == ' ' || r == '\n' || r == '\t'
		if inSpace && !isSpace {
			out = append(out, s[start:i])
			start = i
		}
		inSpace = isSpace
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
