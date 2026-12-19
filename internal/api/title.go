package api

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// Auto title: after a turn completes in a conversation whose title was
// never set (it still shows the provisional title derived from the first
// user message), a cheap model writes a short title in the background. The
// job runs after the turn is persisted and the lease is released, has its
// own bounded context, and writes only if the title is still the same
// provisional one, still not set, and the first user message was not
// replaced by an edit meanwhile (db.SetAutoTitle). Failures are logged at
// Warn, at most once per provider/model every titleWarnEvery (details of
// every failure at debug level); the provisional title stays and the next
// completed turn tries again. The client learns about it from "title_pending" in the done
// event and re-reads the conversation shortly after.

const (
	titleMaxRunes     = 30
	titleTimeout      = 20 * time.Second
	titleInputRunes   = 2000 // first user message sent to the title model
	titleReplyRunes   = 1000 // start of the answer sent to the title model
	titleOutputTokens = 1024 // generous: some models think before answering
	titleWarnEvery    = 10 * time.Minute
)

// TitleOff disables auto titles (Options.TitleModel).
const TitleOff = "off"

// titleModel picks the provider/model for titles: the configured
// TITLE_MODEL ("provider:model"; TitleOff disables), else the cheapest
// suitable model among the enabled cloud providers. ok is false when none
// is available.
func (s *Server) titleModel() (p provider.Provider, model string, ok bool) {
	switch cfg := strings.TrimSpace(s.opts.TitleModel); {
	case strings.EqualFold(cfg, TitleOff):
		return nil, "", false
	case cfg != "":
		pid, m, _ := strings.Cut(cfg, ":")
		p, found := s.providers.Get(pid)
		if !found || m == "" {
			return nil, "", false
		}
		return p, m, true
	}
	return autoTitleModel(s.providers)
}

// autoTitleModel prefers a stable Gemini Flash-Lite, then Claude Haiku, then
// a stable Gemini Flash, in provider registration order and each provider's
// own list order (newest first). Local (openai-compat) and mock providers
// are only used when configured explicitly via TITLE_MODEL.
func autoTitleModel(r *provider.Registry) (provider.Provider, string, bool) {
	var (
		best      provider.Provider
		bestModel string
		bestScore int
	)
	for _, p := range r.List() {
		if p.ID() == "mock" || strings.HasPrefix(p.ID(), "openai-compat") {
			continue
		}
		for _, m := range p.Models() {
			if sc := titleScore(m.ID); sc > bestScore {
				best, bestModel, bestScore = p, m.ID, sc
			}
		}
	}
	return best, bestModel, best != nil
}

func titleScore(model string) int {
	id := strings.ToLower(model)
	if strings.Contains(id, "preview") || strings.Contains(id, "-exp") {
		return 0
	}
	switch {
	case strings.Contains(id, "flash-lite"):
		return 3
	case strings.Contains(id, "haiku"):
		return 2
	case strings.Contains(id, "flash"):
		return 1
	}
	return 0
}

// maybeStartTitle launches the title job for a completed turn if the title
// is still provisional. It reports whether a job was started.
func (s *Server) maybeStartTitle(rctx context.Context, conv db.Conversation, history []db.HistoryMessage, saved db.Message) bool {
	if conv.IsGuest() {
		return false // guest auto titles are off in v1 (design 3.6): a background call outside any reservation
	}
	reply := TextProjection(saved)
	if conv.TitleSet || strings.TrimSpace(reply) == "" {
		return false
	}
	var first, firstID string
	for _, m := range history {
		if m.Role == db.RoleUser {
			first, firstID = TextProjection(m.Message), m.ID
			break
		}
	}
	if strings.TrimSpace(first) == "" {
		return false
	}
	p, model, ok := s.titleModel()
	if !ok {
		return false
	}
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		ctx, cancel := context.WithTimeout(withRequestID(s.bgCtx, requestIDFrom(rctx)), titleTimeout)
		defer cancel()
		title, err := generateTitle(ctx, p, model, first, reply)
		if err != nil {
			s.warnTitle(ctx, p.ID(), model, "auto title failed", err)
			return
		}
		applied, err := s.store.SetAutoTitle(ctx, conv.ID, conv.Title, firstID, title)
		switch {
		case err != nil:
			s.warnTitle(ctx, p.ID(), model, "auto title not saved", err)
		case !applied:
			slog.DebugContext(ctx, "auto title skipped: title changed meanwhile", "conversation", conv.ID)
		default:
			slog.DebugContext(ctx, "auto title set", "conversation", conv.ID, "provider", p.ID(), "model", model)
		}
	}()
	return true
}

// warnTitle logs a failed title job at Warn at most once per provider/model
// every titleWarnEvery (a misconfigured TITLE_MODEL fails on every turn),
// otherwise at debug level.
func (s *Server) warnTitle(ctx context.Context, providerID, model, msg string, err error) {
	key := providerID + ":" + model
	s.titleWarnMu.Lock()
	last, seen := s.titleWarned[key]
	warn := !seen || time.Since(last) >= titleWarnEvery
	if warn {
		s.titleWarned[key] = time.Now()
	}
	s.titleWarnMu.Unlock()
	level := slog.LevelDebug
	if warn {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, msg, "provider", providerID, "model", model, "err", err)
}

const titleSystemPrompt = "You write very short titles for chat conversations. " +
	"Reply with the title only: at most 30 characters (about 2-6 words), " +
	"no quotes, no markdown, no emoji, no trailing punctuation, no prefix like \"Title:\". " +
	"Write it in the same language as the user's message. Describe the topic, do not answer the question."

func generateTitle(ctx context.Context, p provider.Provider, model, userText, reply string) (string, error) {
	sys := titleSystemPrompt
	if hasHangul(userText) {
		sys += " The user wrote in Korean, so the title must be in Korean (예: \"파이썬 리스트 정렬 방법\")."
	}
	prompt := "<conversation>\n<user>\n" + truncateRunes(userText, titleInputRunes) + "\n</user>\n<assistant>\n" +
		truncateRunes(reply, titleReplyRunes) + "\n</assistant>\n</conversation>\n\nWrite the title for this conversation."
	c, err := provider.Complete(ctx, p, provider.Request{
		Model:     model,
		System:    sys,
		Messages:  []provider.Message{{Role: "user", Content: prompt}},
		MaxTokens: titleOutputTokens,
	})
	if err != nil {
		return "", err
	}
	t := cleanTitle(c.Text)
	if t == "" {
		return "", errEmptyTitle
	}
	return t, nil
}

type titleError string

func (e titleError) Error() string { return string(e) }

const errEmptyTitle = titleError("the model returned no usable title")

func hasHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// cleanTitle normalizes model output into a single short line: first
// non-empty line, without markdown, quotes, a "Title:" prefix or trailing
// punctuation, at most titleMaxRunes (cut at a word boundary when possible).
func cleanTitle(s string) string {
	var line string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			line = l
			break
		}
	}
	line = strings.TrimLeft(line, "#>*-• \t")
	line = strings.NewReplacer("**", "", "__", "", "`", "").Replace(line)
	for _, prefix := range []string{"title:", "title -", "제목:", "제목 :"} {
		if len(line) >= len(prefix) && strings.EqualFold(line[:len(prefix)], prefix) {
			line = line[len(prefix):]
		}
	}
	const quotes = "\"'“”‘’「」『』《》«»`"
	const trailing = ".。!！?？:：;；,，…~"
	for {
		before := line
		line = strings.TrimSpace(line)
		line = strings.Trim(line, quotes)
		line = strings.TrimRight(line, trailing)
		if line == before {
			break
		}
	}
	line = strings.Join(strings.Fields(line), " ")
	if utf8.RuneCountInString(line) > titleMaxRunes {
		r := []rune(line)[:titleMaxRunes]
		cut := string(r)
		if i := strings.LastIndex(cut, " "); i >= len(cut)/2 {
			cut = cut[:i]
		}
		line = strings.TrimRight(strings.TrimSpace(cut), trailing)
	}
	return line
}

// titleFrom derives a provisional conversation title from the first user
// message.
func titleFrom(content string) string {
	t := strings.Join(strings.Fields(content), " ")
	const max = 60
	if utf8.RuneCountInString(t) > max {
		r := []rune(t)
		t = strings.TrimSpace(string(r[:max])) + "…"
	}
	return t
}
