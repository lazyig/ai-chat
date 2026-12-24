package api

import (
	"encoding/json"
	"fmt"
	"strings"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// HistoryOptions tell BuildHistory which attachments can be sent. The
// attachments of this turn's user message (the last message) are never
// evicted to fit the request — per occurrence, so the same attachment in
// an older message is still evictable — and only they are reported as
// omitted.
type HistoryOptions struct {
	// Disabled: attachment storage is unavailable; every attachment becomes
	// a placeholder.
	Disabled bool
	// Missing lists attachments whose object is gone from storage.
	Missing map[string]bool
	// Provider is the id of the provider the history is sent to: complete
	// assistant answers of that provider carry their raw response frames
	// (provider.Message.Raw; the adapter re-checks the API key account and
	// falls back to the text projection). Other providers get the text.
	Provider string
	// Model: raw frames are re-sent only to the model that produced them
	// (thinking blocks are model-bound, and code execution blocks of
	// dynamic filtering need the same tool surface).
	Model string
	// CodeExecution: the code execution tool is on for this request
	// (setting and model). Office/data files need it (and
	// AttachCaps.ContainerFiles); text files then also go into the
	// container.
	CodeExecution bool
	// TextBudget caps the text documents of the request (bytes; 0 = none,
	// caps.MaxTextBytes may lower it). TextContextMax: with a separate
	// container, text files above it go only into the container.
	TextBudget     int64
	TextContextMax int64
}

// BuildHistory converts stored messages into the upstream conversation for
// a model with capabilities caps.
//
// Policy:
//   - inclusion follows db.HasVisibleOutput: user messages with text or
//     attachments; assistant messages that are complete, or interrupted with
//     visible output (the user saw that partial answer and may refer to it);
//     assistant messages with status error or streaming are skipped (errors
//     are not model output; streaming ones belong to a concurrent/crashed
//     run), as is thinking-only output;
//   - assistant messages are sent as their text projection (text, code and
//     output summaries, sources; thinking dropped); a complete answer of the
//     target provider also carries its raw response frames (Message.Raw),
//     which the adapter re-sends verbatim instead;
//   - stored "system" rows are skipped (the system prompt is per conversation);
//   - consecutive same-role turns are merged with a blank line, and leading
//     assistant turns are dropped, so every provider gets a strictly
//     alternating user-first sequence;
//   - attachments that cannot be sent (storage disabled, object missing,
//     type or size not accepted by the model) become visible placeholders;
//     when the whole request exceeds the model's media block count or inline
//     byte budget, the oldest attachments that are not this turn's become
//     placeholders first (deterministic, also inside a merged last message).
//     If this turn's attachments alone do not fit, the request fails with a
//     KindAttachment error before anything is sent;
//   - text files (csv, md, source code) are text documents and count against
//     the text budget; with code execution in a separate container
//     (AttachCaps.ContainerFiles) they are also uploaded there, and large
//     ones (or ones over the budget) only there;
//   - office/data files (xlsx, docx, …) are usable only with code execution
//     in a container: otherwise they are placeholders in older messages, and
//     in this turn's message the request fails (KindAttachment) — the
//     send/edit handlers already refuse such a turn before it starts
//     (needsCodeError), so this covers regenerate after the setting changed.
//
// omitted lists this turn's attachments that were replaced by placeholders
// (SSE notice; history items are not reported again on every turn).
func BuildHistory(msgs []db.HistoryMessage, caps provider.Capabilities, o HistoryOptions) (out []provider.Message, omitted []OmittedAttachment, err error) {
	// prot[i][k]: attachment k of out[i] belongs to this turn's message.
	var prot [][]bool
	// Only the last db.ProviderRawKeep assistant answers may be re-sent
	// raw (the database keeps no more); older ones go as text.
	rawFrom, seen := 0, 0
	for mi := len(msgs) - 1; mi >= 0; mi-- {
		if msgs[mi].Role == db.RoleAssistant {
			if seen++; seen == db.ProviderRawKeep {
				rawFrom = mi
				break
			}
		}
	}
	containerOK := caps.Attach.ContainerFiles && o.CodeExecution
	var needCode []string
	for mi, m := range msgs {
		current := mi == len(msgs)-1 && m.Role == db.RoleUser
		report := func(a db.AttachmentMeta, reason string) {
			if current {
				omitted = append(omitted, OmittedAttachment{ID: a.ID, Filename: a.Filename, Reason: reason})
			}
		}
		var pm provider.Message
		switch m.Role {
		case db.RoleUser:
			if strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0 {
				continue
			}
			pm = provider.Message{Role: m.Role, Content: m.Content}
			var notes []string
			for _, a := range m.Attachments {
				kind := blob.KindOf(a.MimeType)
				fileLimit := caps.FileLimit(kind)
				switch {
				case o.Disabled:
					notes = append(notes, placeholder(a, "사용할 수 없음"))
					report(a, "unavailable")
				case o.Missing[a.ID]:
					notes = append(notes, placeholder(a, "파일을 찾을 수 없음"))
					report(a, "missing")
				case kind == blob.KindFile && !containerOK:
					reason := "코드 실행이 꺼져 있어 생략됨 (코드 실행을 켜야 사용할 수 있는 파일)"
					if !caps.Attach.ContainerFiles {
						reason = "이 모델은 이 파일을 코드 실행 환경에 올릴 수 없어 생략됨"
					}
					notes = append(notes, placeholder(a, reason))
					report(a, "needs_code_execution")
					if current {
						needCode = append(needCode, a.Filename)
					}
				case !caps.SupportsKind(a.MimeType, kind):
					notes = append(notes, placeholder(a, unsupportedReason(a.MimeType)))
					report(a, "unsupported")
				case fileLimit > 0 && a.SizeBytes > fileLimit:
					notes = append(notes, placeholder(a, fmt.Sprintf("이 모델에 보내기에는 파일이 너무 커서(최대 %.0f MB) 생략됨", float64(fileLimit)/1e6)))
					report(a, "too_large")
				default:
					pa := toProviderAttachment(a)
					if containerOK && (kind == blob.KindText || kind == blob.KindFile) {
						pa.Container = true
						pa.ContainerOnly = kind == blob.KindFile || (o.TextContextMax > 0 && a.SizeBytes > o.TextContextMax)
					}
					pm.Attachments = append(pm.Attachments, pa)
				}
			}
			pm.Content = joinNotes(pm.Content, notes)
		case db.RoleAssistant:
			if m.Status != db.StatusComplete && m.Status != db.StatusInterrupted {
				continue
			}
			if !db.HasVisibleOutputRaw(m.Content, m.Parts, m.FileCount) {
				continue
			}
			pm = provider.Message{Role: m.Role, Content: assistantProjection(m.Message)}
			// Raw frames only for a cleanly completed answer of the same
			// provider: interrupted / pause_limit / cut answers may hold
			// tool calls without results (design 2.3).
			if o.Provider != "" && m.Provider == o.Provider && (o.Model == "" || m.Model == o.Model) && mi >= rawFrom &&
				m.Status == db.StatusComplete && m.Error == "" && len(m.ProviderRaw) > 0 {
				pm.Raw = m.ProviderRaw
			}
		default:
			continue
		}
		if len(out) == 0 && pm.Role != db.RoleUser {
			continue
		}
		flags := make([]bool, len(pm.Attachments))
		for k := range flags {
			flags[k] = current
		}
		if n := len(out); n > 0 && out[n-1].Role == pm.Role {
			prev := &out[n-1]
			prev.Content = joinBlocks(prev.Content, pm.Content)
			prev.Attachments = append(prev.Attachments, pm.Attachments...)
			// A merged message is sent as text: raw frames describe one
			// response each.
			prev.Raw = nil
			prot[n-1] = append(prot[n-1], flags...)
			continue
		}
		out = append(out, pm)
		prot = append(prot, flags)
	}
	if len(needCode) > 0 {
		return out, omitted, needsCodeError(needCode)
	}
	err = fitAttachments(out, caps, prot, textBudget(caps, o.TextBudget))
	return out, omitted, err
}

// needsCodeError: office/data files of this turn need code execution.
func needsCodeError(names []string) error {
	return provider.NewError(provider.KindAttachment, "", 0, "이 파일은 코드 실행을 켜야 사용할 수 있습니다: "+strings.Join(names, ", "))
}

// textBudget is the effective text document budget of a request.
func textBudget(caps provider.Capabilities, server int64) int64 {
	if caps.MaxTextBytes > 0 && (server <= 0 || caps.MaxTextBytes < server) {
		return caps.MaxTextBytes
	}
	return server
}

// CurrentAttachments returns the attachment ids of the turn's user message
// (the last history message when it is a user message).
func CurrentAttachments(hist []db.HistoryMessage) map[string]bool {
	cur := map[string]bool{}
	if n := len(hist); n > 0 && hist[n-1].Role == db.RoleUser {
		for _, a := range hist[n-1].Attachments {
			cur[a.ID] = true
		}
	}
	return cur
}

// OmittedAttachment is an attachment sent as a placeholder.
type OmittedAttachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	Reason   string `json:"reason"` // unsupported | too_large | request_limit | missing | unavailable | needs_code_execution
}

func toProviderAttachment(a db.AttachmentMeta) provider.Attachment {
	pa := provider.Attachment{ID: a.ID, MIME: a.MimeType, Name: a.Filename, Size: a.SizeBytes, Kind: blob.KindOf(a.MimeType)}
	if a.Width != nil {
		pa.Width = *a.Width
	}
	if a.Height != nil {
		pa.Height = *a.Height
	}
	return pa
}

func unsupportedReason(mime string) string {
	if mime == "image/gif" {
		return "이 모델은 GIF를 지원하지 않아 생략됨"
	}
	if strings.HasPrefix(mime, "image/") {
		return "이 모델은 이미지를 지원하지 않아 생략됨"
	}
	return "이 모델은 이 형식을 지원하지 않아 생략됨"
}

func placeholder(a db.AttachmentMeta, reason string) string {
	return fmt.Sprintf("[첨부: %s (%s) — %s]", a.Filename, a.MimeType, reason)
}

func joinNotes(content string, notes []string) string {
	if len(notes) == 0 {
		return content
	}
	return joinBlocks(content, strings.Join(notes, "\n"))
}

func joinBlocks(a, b string) string {
	switch {
	case strings.TrimSpace(a) == "":
		return b
	case strings.TrimSpace(b) == "":
		return a
	}
	return a + "\n\n" + b
}

// fitAttachments enforces the request-wide limits: media block count,
// inline bytes and text document bytes (textMax, 0 = none). While a limit
// is exceeded, unprotected attachments that count against it become
// placeholders, oldest first, wherever they are (a failed answer merges
// user messages, so older attachments can sit in the last message). Text
// files that also go into a code execution container leave the context
// first instead (container only), oldest first, this turn's last. It
// fails if the protected ones (this turn's) alone exceed a limit.
func fitAttachments(msgs []provider.Message, caps provider.Capabilities, prot [][]bool, textMax int64) error {
	count, bytes, text := 0, int64(0), int64(0)
	inText := func(a provider.Attachment) bool { return a.IsText() && !a.ContainerOnly }
	for _, m := range msgs {
		for _, a := range m.Attachments {
			count++
			bytes += a.Size
			if inText(a) {
				text += a.Size
			}
		}
	}
	countOver := func() bool { return caps.MaxMediaBlocks > 0 && count > caps.MaxMediaBlocks }
	bytesOver := func() bool { return caps.MaxInlineBytes > 0 && bytes > caps.MaxInlineBytes }
	textOver := func() bool { return textMax > 0 && text > textMax }
	over := func() bool { return countOver() || bytesOver() || textOver() }
	if !over() {
		markFallbackDocuments(msgs, prot, text, textMax)
		return nil
	}
	// Text that can stay in the container leaves the context first.
	for _, protected := range []bool{false, true} {
		for i := range msgs {
			for k := range msgs[i].Attachments {
				a := &msgs[i].Attachments[k]
				if textOver() && prot[i][k] == protected && inText(*a) && a.Container {
					a.ContainerOnly = true
					text -= a.Size
				}
			}
		}
	}
	for i := range msgs {
		if !over() {
			break
		}
		m := &msgs[i]
		var keep []provider.Attachment
		var keepProt []bool // the protection flags move with the attachments
		var notes []string
		for k, a := range m.Attachments {
			helps := countOver() || bytesOver() || (textOver() && inText(a))
			if !helps || prot[i][k] {
				keep = append(keep, a)
				keepProt = append(keepProt, prot[i][k])
				continue
			}
			count--
			bytes -= a.Size
			if inText(a) {
				text -= a.Size
			}
			notes = append(notes, fmt.Sprintf("[첨부: %s (%s) — 요청 한도를 넘어 생략됨]", a.Name, a.MIME))
		}
		m.Attachments = keep
		prot[i] = keepProt
		m.Content = joinNotes(m.Content, notes)
	}
	markFallbackDocuments(msgs, prot, text, textMax)
	switch {
	case bytesOver():
		return provider.NewError(provider.KindAttachment, "", 0,
			fmt.Sprintf("the attachments of this message exceed what this model accepts in one request (%d MiB)", caps.MaxInlineBytes>>20))
	case textOver():
		return provider.NewError(provider.KindAttachment, "", 0,
			fmt.Sprintf("the text files of this message exceed what fits in one request (%s)", sizeLabel(textMax)))
	case countOver():
		return provider.NewError(provider.KindAttachment, "", 0, "too many attachments for this model in one request")
	}
	return nil
}

// markFallbackDocuments decides which container-only text files may become
// documents if the adapter cannot use the container after all (the code
// execution tool dropped by a fallback): this turn's first, then newest
// first, while the text budget (with text, the bytes already in the
// context) has room. The others become placeholders in that case, so a
// dropped tool never pushes the request over the budget.
func markFallbackDocuments(msgs []provider.Message, prot [][]bool, text, textMax int64) {
	for _, protected := range []bool{true, false} {
		for i := len(msgs) - 1; i >= 0; i-- {
			for k := range msgs[i].Attachments {
				a := &msgs[i].Attachments[k]
				if !a.IsText() || !a.ContainerOnly || prot[i][k] != protected {
					continue
				}
				if textMax <= 0 || text+a.Size <= textMax {
					a.FallbackDocument = true
					text += a.Size
				}
			}
		}
	}
}

// sizeLabel formats a byte count as MiB or KiB.
func sizeLabel(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

// Projection limits (docs/multimodal-design.md 2.5).
const (
	projectionMaxBytes  = 64 << 10
	projectionCodeBytes = 2 << 10
)

// storedPart is the full stored form of a part, for projections.
type storedPart struct {
	Type       string `json:"type"`
	Text       string `json:"text"`
	Language   string `json:"language"`
	Code       string `json:"code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ReturnCode int    `json:"return_code"`
	Web        []struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	} `json:"web"`
	AttachmentID string   `json:"attachment_id"`
	Files        []string `json:"files"`
	FilesFailed  int      `json:"files_failed"`
}

// assistantProjection is the text an assistant message is re-sent as: the
// text parts, code and output summaries (2 KiB each) and a source list.
// Thinking is dropped. Rows without parts are their content.
func assistantProjection(m db.Message) string {
	return textProjection(m, false, 0)
}

// TextProjection is the human-readable text of a message (auto-title
// input, exports): text, [첨부: name] lines, code blocks and output
// summaries, and sources; at most 64 KiB. The SPA has the same rules.
func TextProjection(m db.Message) string {
	return textProjection(m, true, projectionMaxBytes)
}

// textProjection builds the projection; maxBytes > 0 caps it (the human
// projection). The history projection is uncapped: the conversation size
// limit already bounds it, and a cut answer would differ from what the
// user saw.
func textProjection(m db.Message, withAttachments bool, maxBytes int) string {
	var b strings.Builder
	var parts []storedPart
	if len(m.Parts) > 0 {
		_ = json.Unmarshal(m.Parts, &parts)
	}
	hasNonText := false
	for _, p := range parts {
		if p.Type != db.PartText && p.Type != db.PartThinking {
			hasNonText = true
			break
		}
	}
	if !hasNonText && !withAttachments && maxBytes == 0 {
		return m.Content // text-only history row: exactly what was shown
	}
	// Generated files by id (an assistant message's attachments).
	named := map[string]string{}
	listed := map[string]bool{}
	if m.Role == db.RoleAssistant {
		for _, a := range m.Attachments {
			named[a.ID] = a.Filename
		}
	}
	fileLine := func(id string) {
		listed[id] = true
		name := named[id]
		if name == "" {
			name = "파일"
		}
		b.WriteString("\n[생성 파일: " + name + "]")
	}
	if !hasNonText {
		b.WriteString(m.Content)
	} else {
		var sources []string
		for _, p := range parts {
			switch p.Type {
			case db.PartText:
				b.WriteString(p.Text)
			case db.PartCode:
				fmt.Fprintf(&b, "\n\n```%s\n%s\n```\n\n", p.Language, clip(p.Code, projectionCodeBytes))
			case db.PartCodeResult:
				out := p.Stdout
				if p.Stderr != "" {
					out = joinBlocks(out, p.Stderr)
				}
				if strings.TrimSpace(out) != "" {
					fmt.Fprintf(&b, "\n\n출력:\n```\n%s\n```\n\n", clip(out, projectionCodeBytes))
				}
				for _, id := range p.Files {
					fileLine(id)
				}
			case db.PartMCPCall:
				// The call itself is not re-sent as text (a model would
				// imitate it); it separates the text around it.
				if s := b.String(); s != "" && !strings.HasSuffix(s, "\n") {
					b.WriteString("\n\n")
				}
			case db.PartSources:
				for _, w := range p.Web {
					if strings.HasPrefix(w.URL, "https://") || strings.HasPrefix(w.URL, "http://") {
						sources = append(sources, fmt.Sprintf("- %s %s", w.Title, w.URL))
					}
				}
			case db.PartFile:
				fileLine(p.AttachmentID)
			}
		}
		if len(sources) > 0 {
			b.WriteString("\n\n출처:\n" + strings.Join(sources, "\n"))
		}
	}
	for _, a := range m.Attachments {
		switch {
		case m.Role == db.RoleAssistant && !listed[a.ID]:
			fileLine(a.ID)
		case m.Role != db.RoleAssistant && withAttachments:
			b.WriteString("\n[첨부: " + a.Filename + "]")
		}
	}
	out := strings.TrimSpace(b.String())
	if maxBytes > 0 {
		out = truncateUTF8(out, maxBytes)
	}
	return out
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return truncateUTF8(s, n) + "\n…"
}
