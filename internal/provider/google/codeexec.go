package google

import (
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// Code execution (docs/multimodal-design.md 4.7, Phase C2): executableCode
// parts become code parts, codeExecutionResult parts code_result parts and
// inline data (generated images) EventFile, which the API stores and turns
// into a file part.

const (
	maxCodeText   = 64 << 10
	maxCodeOutput = 64 << 10
	// maxInlineFiles bounds the generated files of one answer.
	maxInlineFiles = 20
)

// codeParts tracks the code parts of one stream. It keeps no code text: a
// code part is sent once, complete (Gemini delivers code whole), with
// status done, and the UI shows it running until its result arrives; only
// the index of the latest code part and the indexes of calls awaiting a
// result (bounded) are kept.
type codeParts struct {
	lastCode int            // app index of the latest code part (-1 = none)
	byID     map[string]int // executableCode id -> app index, until its result
	files    int
	dropped  bool // the files_failed notice for files over the cap was sent
}

// maxOpenCalls bounds the remembered call ids awaiting a result.
const maxOpenCalls = 64

func newCodeParts() *codeParts {
	return &codeParts{lastCode: -1, byID: map[string]int{}}
}

func codePart(code, lang string) *provider.Part {
	extra := map[string]any{"language": lang, "code": code, "tool": "python"}
	if len(code) > maxCodeText {
		extra["code"], extra["truncated"] = provider.Clip(code, maxCodeText), true
	}
	b, _ := json.Marshal(extra)
	return &provider.Part{Type: "code", Status: "done", Extra: b}
}

// events converts a code execution part (nil for any other part).
func (c *codeParts) events(part *genai.Part, newIndex func(string) int) []provider.Event {
	switch {
	case part.ExecutableCode != nil:
		ec := part.ExecutableCode
		i := newIndex("code")
		lang := strings.ToLower(string(ec.Language))
		if lang == "" || lang == "language_unspecified" {
			lang = "python"
		}
		c.lastCode = i
		if ec.ID != "" && len(c.byID) < maxOpenCalls {
			c.byID[ec.ID] = i
		}
		return []provider.Event{{Type: provider.EventPartEnd, Index: i, Part: codePart(ec.Code, lang)}}
	case part.CodeExecutionResult != nil:
		r := part.CodeExecutionResult
		ci := c.lastCode
		if j, ok := c.byID[r.ID]; ok && r.ID != "" {
			ci = j
			delete(c.byID, r.ID)
		}
		i := newIndex("code_result")
		m := map[string]any{"code_i": ci}
		out, cut := r.Output, false
		if len(out) > maxCodeOutput {
			out, cut = provider.Clip(out, maxCodeOutput), true
		}
		switch r.Outcome {
		case genai.OutcomeOK:
			m["outcome"], m["stdout"], m["return_code"] = "ok", out, 0
		case genai.OutcomeDeadlineExceeded:
			m["outcome"], m["stderr"], m["return_code"] = "timeout", out, 1
		default:
			m["outcome"], m["stderr"], m["return_code"] = "failed", out, 1
		}
		if cut {
			m["truncated"] = true
		}
		b, _ := json.Marshal(m)
		return []provider.Event{{Type: provider.EventPartEnd, Index: i, Part: &provider.Part{Type: "code_result", Extra: b}}}
	case part.InlineData != nil && len(part.InlineData.Data) > 0 && !part.Thought:
		if c.files >= maxInlineFiles {
			if c.dropped {
				return []provider.Event{} // handled (no event)
			}
			c.dropped = true
			return []provider.Event{{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeFilesFailed, Detail: map[string]any{"count": 1, "reason": "too_many"}}}}
		}
		c.files++
		d := part.InlineData
		name := d.DisplayName
		if name == "" {
			name = fmt.Sprintf("image-%d%s", c.files, extFor(d.MIMEType))
		}
		i := newIndex("file")
		return []provider.Event{{Type: provider.EventFile, Index: i, File: &provider.GeneratedFile{Name: name, MIME: d.MIMEType, Data: d.Data}}}
	}
	return nil
}

func extFor(mime string) string {
	switch mime {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/svg+xml":
		return ".svg"
	case "text/csv":
		return ".csv"
	}
	return ""
}
