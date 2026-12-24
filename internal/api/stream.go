package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// SSE protocol (each event's data is a single-line JSON object):
//
//	event: message    {"conversation":{...},"user_message":{...}|null,"assistant_message":{...},"build":"..."}
//	event: delta      {"i":N,"text":"..."}       (text of part i; old clients read text only)
//	event: part_start {"i":N,"part":{"type":"thinking"}}
//	event: part_delta {"i":N,"text":"..."}       (thinking text of part i)
//	event: part_end   {"i":N,"part":{...}}       (final state; whole parts may come without a start)
//	event: notice     {"kind":"attachments_omitted|tools_effective|pause_limit|files_failed","detail":{...}}
//	event: file       {"i":N,"attachment":{...}}  (a generated file of part i was stored)
//	event: usage      {"input_tokens":N,"output_tokens":N}
//	event: done       {"assistant_message":{...},"title_pending":bool}   (status complete, persisted)
//	event: error      {"error":"...","kind":"...","assistant_message":{...}|null,"restored":bool}
//
// Generated files (code execution output) are stored while the turn streams
// and finalizes; each stored file is announced with "file" (its part i is
// the code_result listing it in files, or a Gemini file part re-sent with
// part_end) and listed in assistant_message.attachments. Files that could
// not be stored are counted in the code_result's files_failed and told with
// notice files_failed.
//
// assistant_message.parts holds the display parts (thinking, text, tool_call,
// sources, ...) when the answer has more than plain text; null otherwise
// (content is the text). Server-only part fields ("_" keys, e.g. the Gemini
// Search Suggestions HTML) are never sent; sources.suggestion_ref says they
// are served at /api/messages/{id}/search-suggestion.
//
// error.kind pause_limit: the server-side tool loop paused more often than
// PAUSE_TURN_MAX; the answer is stored as interrupted with error
// "pause_limit" (kept if it has visible output, else restored like any
// failed replacement).
//
// title_pending: an auto-title job was started for the conversation (its
// title is still provisional); the client re-reads the conversation shortly.
//
// A complete message whose error field is NoticeMaxTokens ("max_tokens") was
// cut off at the output token limit; the UI shows a note. A turn that ends
// normally but without visible output (db.HasVisibleOutput: e.g. thinking
// only) is stored as an error (kind thinking_only or empty), keeping its
// parts.
//
// The kind is stored with the message (error_kind in the message JSON, also
// after a reload) for every final write that has one.
//
// error.kind is one of the Kind* constants below (provider kinds come from
// provider.Error). With kind output_too_large the answer was cut at
// MAX_OUTPUT_BYTES (visible text) or TURN_MAX_BYTES (everything the turn
// accumulates) and saved as complete with error NoticeOutputTooLarge;
// assistant_message is that saved message. restored: the turn replaced
// messages (regenerate/edit) and, since the new answer failed, they were
// restored and the failed placeholder (and an edit's new user message) was
// deleted; assistant_message is the final state of the deleted placeholder
// and the client should re-read the conversation.
//
// "done" is only sent after the final state was persisted; if that write
// fails, "error" is sent with assistant_message null (kind internal, or
// lease_lost). Comment lines (": ping") are keep-alives.
//
// Generation does not depend on the client: if it disconnects (or stalls),
// the events are dropped and the answer is still generated and stored (the
// client re-reads the conversation, which shows the row as streaming while
// progress is saved). Only a stop (POST .../conversations/{id}/stop) ends
// it early: the message is stored as "interrupted" with the partial content
// and nothing more is sent on the stream.
//
// Concurrency: the database is the source of truth. StartTurn locks the
// conversation row and refuses (409) while a streaming message with a fresh
// heartbeat exists. A running stream renews its lease by writing progress or
// touching updated_at at least every LeaseRenew, from its own goroutine
// (persister) so a slow database never stalls the stream; leases older than
// StaleAfter are expired (crash recovery), so this works across pods during
// a rollout. If renewals keep failing, the stream gives up (lease_lost)
// shortly before its lease could expire, so two streams never both believe
// they own a conversation.

// NoticeMaxTokens marks a complete message truncated at the output token
// limit (stored in the message's error field; status stays complete).
const NoticeMaxTokens = provider.StopMaxTokens

// NoticeOutputTooLarge marks a complete message cut at MaxOutputBytes.
const NoticeOutputTooLarge = KindOutputTooLarge

// SSE error kinds besides the provider's (provider.Kind*).
const (
	KindConversationTooLarge = "conversation_too_large"
	KindLeaseLost            = "lease_lost"
	KindTimeout              = provider.KindTimeout
	KindOutputTooLarge       = "output_too_large"
	KindInternal             = "internal"
	// KindPauseLimit: the server-side tool loop paused too often (stored as
	// interrupted with error "pause_limit"; kept if it has visible output).
	KindPauseLimit = provider.StopPauseLimit
	// KindPauseTooLarge: a paused tool run could not be continued because
	// its accumulated response outgrew TURN_MAX_BYTES (same storage rules).
	KindPauseTooLarge = provider.StopPauseTooLarge
	// KindThinkingOnly: the turn ended normally with thinking but no
	// visible answer (stored as an error, keeping the thinking parts).
	KindThinkingOnly = "thinking_only"
	// KindEmpty: the turn ended normally without any visible answer (no
	// output at all, or only tool calls).
	KindEmpty = "empty"
	// KindOutputLimit: the output token limit was reached before any
	// visible answer (typically a thinking model that spent it reasoning).
	KindOutputLimit = "output_limit"
)

var (
	errConversationDeleted = errors.New("conversation deleted")
	errLeaseLost           = errors.New("stream lease lost")
	errClientStop          = errors.New("stopped by the user")
	errStopped             = errors.New("generation stopped by the server")
	// errSuperseded: a new turn arrived while this stream's client was gone
	// and only its generated files were pending (their saver is cancelled).
	errSuperseded = errors.New("superseded by a new turn")
	errShutdown   = errors.New("server shutting down")
)

const leaseLostMsg = "this response is no longer active (conversation deleted or taken over)"

// offerEvery bounds how often a snapshot of a long stream is serialized
// (structural events offer at once).
const offerEvery = 250 * time.Millisecond

// generate streams the provider output for a started turn as SSE while the
// persister saves progress and renews the lease, then records the final
// status.
//
// Phases: streaming (provider events) -> finalizing (the provider stream is
// over; only the provider context is cancelled, the turn context, lease
// renewal and pings go on while pending work such as saving generated
// files finishes) -> final write (the persister stops,
// then FinishMessage runs at once, with no network work in between).
func (s *Server) generate(w http.ResponseWriter, r *http.Request, turn db.Turn, kind string) {
	start := time.Now()
	conv, asst := turn.Conversation, turn.Assistant
	g := turn.Guest // nil for the owner
	// The turn's context: independent of the request (a client disconnect
	// does not stop the generation), ended by a stop, a hard cause (lease
	// lost, conversation deleted, guest revocation) or the shutdown deadline.
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(r.Context()))
	defer cancel(nil)
	// The generated-file saver's context: ended only by a hard cause (lease
	// lost, conversation deleted, superseded, shutdown), not by a stop
	// (stored files are part of the answer).
	fctx, abortFiles := context.WithCancelCause(context.WithoutCancel(r.Context()))
	defer abortFiles(nil)
	active, release := s.register(conv.ID, asst.ID, g, cancel, abortFiles)
	defer release()
	if g != nil {
		// The revocation watcher runs through finalizing and ends with the
		// handler; it stops the provider and the file saver together.
		wctx, wcancel := context.WithCancel(context.WithoutCancel(r.Context()))
		defer wcancel()
		go s.watchGuest(wctx, g.SessionID, func(cause error) {
			cancel(cause)
			abortFiles(cause)
		})
	}
	loseLease := func() {
		cancel(errLeaseLost)
		abortFiles(errLeaseLost)
	}
	// The provider's own context: ended when the stream is over or must stop
	// (limits, timeouts) while the turn itself still finalizes.
	pctx, pcancel := context.WithCancelCause(ctx)
	defer pcancel(nil)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	if g != nil {
		h.Set("Cache-Control", "no-store, no-transform")
	}
	h.Set("X-Accel-Buffering", "no") // disable nginx buffering
	w.WriteHeader(http.StatusOK)
	sw := newSSEWriter(w, s.opts.WriteTimeout)
	defer sw.close()
	var convJSON any = conv
	if g != nil {
		convJSON = guestConversationView(conv) // never the system prompt
	}
	sw.event("message", map[string]any{"conversation": convJSON, "user_message": turn.User, "assistant_message": asst, "build": s.opts.BuildID})

	// The persister outlives a stop (it is stopped right before the final
	// write): generated files still finalize with the lease held.
	ps := s.startPersister(context.WithoutCancel(ctx), asst.ID)
	defer ps.stop()

	// Upstream activity (any event, keep-alive or thinking) for the idle
	// timeout. It is armed by the first activity: some models (Gemini) send
	// nothing at all while they think before the first chunk, so until then
	// only GenerationTimeout applies.
	var lastActivity atomic.Int64 // UnixNano; 0 = nothing received yet
	touch := func() { lastActivity.Store(time.Now().UnixNano()) }

	var (
		content   strings.Builder
		acc       = newPartsAcc()
		turnBytes int64 // everything accumulated (TurnMaxBytes)
		rev       uint64
		offered   uint64 // rev of the last snapshot handed to the persister
		lastOffer time.Time
		usage     provider.Usage
		haveUsage bool
		status    = db.StatusStreaming
		errMsg    string
		errKind   string
		ttfb      time.Duration
		raw       []byte // provider frames for re-sending (complete turns only)
		// dispatched: the provider was called (guest settlement); errStatus
		// is the HTTP status of a provider error.
		dispatched bool
		errStatus  int
		// fastRequested: fast mode was sent to the provider (turn log).
		fastRequested bool

		saver       *fileSaver          // generated files (nil until the first)
		published   []db.AttachmentMeta // stored generated files, in order
		filesFailed int                 // generated files not stored
		fileResults <-chan fileResult   // saver.results once a saver exists
	)
	fail := func(k, msg string) { status, errKind, errMsg = db.StatusError, k, msg }
	// offer hands the persister a snapshot: at once for structural changes,
	// otherwise at most every offerEvery (parts serialization is O(size)).
	// A skipped snapshot is handed over by the flush tick below.
	flushOffer := func() {
		offered, lastOffer = rev, time.Now()
		ps.offer(snapshot{rev: rev, content: content.String(), parts: acc.marshal()})
	}
	offer := func(structural bool) {
		rev++
		if !structural && acc.nonText && time.Since(lastOffer) < offerEvery {
			return
		}
		flushOffer()
	}
	// budget accounts n more bytes for the turn; false = over TurnMaxBytes
	// (stop like MAX_OUTPUT_BYTES: keep what was produced as complete).
	tooLarge := func() {
		status, errKind, errMsg = db.StatusComplete, KindOutputTooLarge, NoticeOutputTooLarge
		pcancel(errStopped)
	}
	budget := func(n int) bool {
		turnBytes += int64(n)
		return s.opts.TurnMaxBytes <= 0 || turnBytes <= s.opts.TurnMaxBytes
	}

	// fileFailed records a generated file of part index that was not stored.
	fileFailed := func(index int) {
		filesFailed++
		if part := acc.byIdx[index]; part != nil && part.Type == db.PartCodeResult {
			n := 0
			if raw, ok := part.extra["files_failed"]; ok {
				_ = json.Unmarshal(raw, &n)
			}
			part.setField("files_failed", n+1)
			sw.event("part_end", map[string]any{"i": index, "part": partJSON(part)})
			offer(true)
		}
	}
	// applyFile applies a saver result on this goroutine.
	applyFile := func(r fileResult) {
		saver.received(r)
		if r.err != nil {
			if !errors.Is(r.err, context.Canceled) {
				slog.WarnContext(ctx, "generated file not stored", "conversation", conv.ID, "message", asst.ID, "err", provider.Truncate(r.err.Error(), 300))
			}
			fileFailed(r.index)
			return
		}
		published = append(published, r.meta)
		part := acc.byIdx[r.index]
		if part != nil && part.Type == db.PartCodeResult {
			part.setField("files", append(part.listField("files"), r.meta.ID))
		} else {
			// A file of its own (Gemini inline image): the part exists once
			// the file is stored.
			part = acc.get(r.index, db.PartFile)
			part.Type = db.PartFile
			part.setField("attachment_id", r.meta.ID)
		}
		sw.event("part_end", map[string]any{"i": r.index, "part": partJSON(part)})
		sw.event("file", map[string]any{"i": r.index, "attachment": r.meta})
		offer(true)
	}

	var events <-chan provider.Event
	p, found := s.providers.Get(asst.Provider)
	if !found {
		fail(provider.KindProvider, "provider no longer available: "+asst.Provider)
	} else {
		events = s.startProvider(pctx, touch, p, conv, turn, sw, fail, &dispatched, &fastRequested)
	}

	o := s.opts
	// Give up the lease before it can expire (another pod could take the
	// conversation over); DBTimeout of margin covers a write in flight.
	leaseBudget := o.StaleAfter - min(o.DBTimeout, o.StaleAfter/2)
	check := time.NewTicker(max(10*time.Millisecond, min(time.Second, o.LeaseRenew/2, o.UpstreamIdleTimeout/4)))
	defer check.Stop()
	ping := time.NewTicker(o.Heartbeat)
	defer ping.Stop()
	deadline := time.NewTimer(o.GenerationTimeout)
	defer deadline.Stop()
	offerTick := time.NewTicker(offerEvery)
	defer offerTick.Stop()
	// clientFailed / reqDone fire once when the client stalls or goes away
	// (a write fails, or the request ends); the generation goes on (its
	// events are dropped once a write failed).
	clientFailed, reqDone := sw.Failed(), r.Context().Done()
	clientLeft := func() {
		if !active.clientGone.Swap(true) {
			slog.DebugContext(ctx, "client gone; generation continues", "conversation", conv.ID, "message", asst.ID)
		}
	}

loop:
	for status == db.StatusStreaming {
		select {
		case ev, ok := <-events:
			if !ok {
				if ctx.Err() != nil {
					status = db.StatusInterrupted
				} else {
					fail(provider.KindProvider, "stream ended unexpectedly")
				}
				break loop
			}
			touch()
			switch ev.Type {
			case provider.EventDelta:
				if ev.Text == "" {
					continue
				}
				if ttfb == 0 {
					ttfb = time.Since(start)
				}
				text := ev.Text
				if room := o.MaxOutputBytes - content.Len(); len(text) > room {
					text = truncateUTF8(text, room)
					tooLarge()
				}
				if !budget(len(text)) {
					text = ""
					tooLarge()
				}
				if text == "" {
					continue
				}
				part := acc.get(ev.Index, db.PartText)
				part.Text.WriteString(text)
				content.WriteString(text)
				sw.event("delta", map[string]any{"i": ev.Index, "text": text})
				offer(false)
			case provider.EventPartStart:
				if ev.Part == nil {
					continue
				}
				if p0 := acc.byIdx[ev.Index]; len(ev.Part.Extra) > 0 && !budget(len(ev.Part.Extra)-extraSizeOf(p0)) {
					tooLarge() // rejected before anything is kept
					continue
				}
				part := acc.get(ev.Index, ev.Part.Type)
				if ev.Part.Status != "" {
					part.Status = ev.Part.Status
				}
				if len(ev.Part.Extra) > 0 {
					part.setExtra(ev.Part.Extra)
				}
				sw.event("part_start", map[string]any{"i": ev.Index, "part": partJSON(part)})
				offer(true)
			case provider.EventPartDelta:
				if ev.Text == "" {
					continue
				}
				if ttfb == 0 {
					ttfb = time.Since(start)
				}
				if !budget(len(ev.Text)) {
					tooLarge()
					continue
				}
				acc.get(ev.Index, db.PartThinking).Text.WriteString(ev.Text)
				sw.event("part_delta", map[string]any{"i": ev.Index, "text": ev.Text})
				offer(false)
			case provider.EventPartEnd:
				if ev.Part == nil {
					continue
				}
				// Size checks first: rejected metadata or text is never kept.
				p0 := acc.byIdx[ev.Index]
				newText := ev.Part.Text != "" && (p0 == nil || ev.Part.Text != p0.Text.String())
				grow := len(ev.Part.Extra) - extraSizeOf(p0)
				if newText {
					grow += len(ev.Part.Text)
					if p0 != nil {
						grow -= p0.Text.Len() // replaced text: charge the difference
					}
				}
				if !budget(grow) {
					tooLarge()
					continue
				}
				part := acc.get(ev.Index, ev.Part.Type)
				part.Type = ev.Part.Type
				if newText {
					part.Text.Reset()
					part.Text.WriteString(ev.Part.Text)
				}
				part.Status = ev.Part.Status
				part.setExtra(keepAPIFields(part.extra, ev.Part.Extra))
				sw.event("part_end", map[string]any{"i": ev.Index, "part": partJSON(part)})
				offer(true)
			case provider.EventFile:
				if ev.File == nil {
					continue
				}
				if saver == nil && s.AttachmentsEnabled() {
					linkID := ""
					if g != nil {
						linkID = g.LinkID
					}
					saver = s.newFileSaver(fctx, asst.ID, linkID, p)
					fileResults = saver.results
				}
				if saver == nil || !saver.offer(ev.Index, ev.File) {
					fileFailed(ev.Index)
					s.dropProviderFile(ev.File)
				}
			case provider.EventNotice:
				if ev.Notice != nil {
					sw.event("notice", ev.Notice)
				}
			case provider.EventUsage:
				usage, haveUsage = ev.Usage, true
				sw.event("usage", ev.Usage)
			case provider.EventDone:
				if ev.StopReason == provider.StopPauseLimit || ev.StopReason == provider.StopPauseTooLarge {
					// The server-side tool loop did not finish: incomplete,
					// never re-sent as raw frames.
					status, errKind, errMsg = db.StatusInterrupted, ev.StopReason, ev.StopReason
					continue
				}
				status = db.StatusComplete
				if ev.StopReason == provider.StopMaxTokens {
					errMsg = NoticeMaxTokens
				}
				raw = ev.Raw
			case provider.EventError:
				if ev.Err != nil {
					fail(provider.KindOf(ev.Err), ev.Err.Error())
					var pe *provider.Error
					if errors.As(ev.Err, &pe) {
						errStatus = pe.Status
					}
				} else {
					fail(provider.KindProvider, "unknown provider error")
				}
			}
		case <-check.C:
			if la := lastActivity.Load(); la != 0 && time.Since(time.Unix(0, la)) >= o.UpstreamIdleTimeout {
				fail(KindTimeout, fmt.Sprintf("the model sent nothing for %s; try again", o.UpstreamIdleTimeout))
				pcancel(errStopped)
			} else if time.Since(ps.renewedAt()) >= leaseBudget {
				slog.WarnContext(ctx, "stream lease could not be renewed; giving up", "conversation", conv.ID, "message", asst.ID,
					"last_renewal", time.Since(ps.renewedAt()).Round(time.Millisecond).String())
				fail(KindLeaseLost, "the database is unreachable, so this response was stopped; try again shortly")
				loseLease()
			}
		case <-deadline.C:
			fail(KindTimeout, fmt.Sprintf("the response took longer than %s and was stopped", o.GenerationTimeout))
			pcancel(errStopped)
		case <-offerTick.C:
			if rev != offered {
				flushOffer()
			}
		case r := <-fileResults:
			applyFile(r)
		case <-ping.C:
			sw.comment("ping")
		case <-ps.lost:
			fail(KindLeaseLost, leaseLostMsg)
			loseLease()
		case <-clientFailed:
			clientFailed = nil
			clientLeft()
		case <-reqDone:
			reqDone = nil
			clientLeft()
		case <-ctx.Done():
			status = db.StatusInterrupted
			active.clientGone.Store(true)
		}
	}
	// Finalizing: the provider stream is over (stop its goroutine). The turn
	// context stays alive; generated files still being stored are awaited
	// (at most FinalizeTimeout, within GenerationTimeout) while the lease is
	// renewed and pings go on. A client that went away or stopped does not
	// stop it (the files are part of the answer); a lost lease or a deleted
	// conversation cancels the saver, which removes unpublished objects.
	pcancel(errStopped)
	if saver != nil {
		// The window ends FinalizeTimeout from now, but never after the
		// generation deadline (an already expired one ends it at once).
		window := min(o.FinalizeTimeout, time.Until(start.Add(o.GenerationTimeout)))
		if window <= 0 {
			saver.cancel()
			window = time.Millisecond
		}
		finalize := time.NewTimer(window)
		active.finalizing.Store(true)
		select {
		case <-sw.Failed():
			clientLeft()
		case <-r.Context().Done():
			clientLeft()
		default:
		}
		turnDone := ctx.Done() // a stop (or a hard cause)
		lost := ps.lost
		for saver.pending > 0 {
			select {
			case r := <-saver.results:
				applyFile(r)
			case <-check.C:
				if lost != nil && time.Since(ps.renewedAt()) >= leaseBudget {
					lost = nil
					slog.WarnContext(ctx, "stream lease could not be renewed while storing files; giving up", "conversation", conv.ID, "message", asst.ID)
					fail(KindLeaseLost, "the database is unreachable, so this response was stopped; try again shortly")
					loseLease()
					saver.cancel()
				}
			case <-lost:
				lost = nil
				fail(KindLeaseLost, leaseLostMsg)
				loseLease()
				saver.cancel()
			case <-ping.C:
				sw.comment("ping")
			case <-offerTick.C:
				if rev != offered {
					flushOffer()
				}
			case <-finalize.C:
				slog.WarnContext(ctx, "storing generated files timed out", "conversation", conv.ID, "message", asst.ID, "pending", saver.pending)
				saver.cancel()
			case <-clientFailed:
				clientFailed = nil // keep finalizing
				clientLeft()
			case <-reqDone:
				reqDone = nil
				clientLeft()
			case <-turnDone:
				turnDone = nil // keep finalizing (hard causes cancel the saver themselves)
				active.clientGone.Store(true)
			}
		}
		finalize.Stop()
		saver.stop()
	}
	if filesFailed > 0 {
		sw.event("notice", provider.Notice{Kind: provider.NoticeFilesFailed, Detail: map[string]any{"count": filesFailed}})
	}

	visible := db.HasVisibleOutput(content.String(), acc.dbParts(), len(published))
	if status == db.StatusComplete && !visible {
		switch {
		case errMsg == NoticeMaxTokens:
			fail(KindOutputLimit, "the output token limit was reached before any text was produced (thinking models spend output tokens on reasoning); raise ANTHROPIC_MAX_TOKENS / GOOGLE_MAX_TOKENS")
		case errKind == KindOutputTooLarge:
			fail(KindOutputTooLarge, "the response exceeded the size limit before any text was produced")
		case acc.nonText && acc.has(db.PartThinking):
			// E.g. a thinking model that only thought: keep the parts so the
			// error message can show the thinking.
			fail(KindThinkingOnly, "the model only thought and did not produce an answer")
		case acc.nonText:
			fail(KindEmpty, "the model used its tools but did not produce an answer")
		default:
			fail(KindEmpty, "the model returned an empty response")
		}
	}
	deletedConv := errors.Is(context.Cause(ctx), errConversationDeleted) || errors.Is(context.Cause(fctx), errConversationDeleted)
	if status == db.StatusInterrupted && deletedConv {
		errKind = "deleted"
	}
	if k := guestStopKind(context.Cause(ctx)); g != nil && k != "" && status == db.StatusInterrupted {
		// Stopped by revocation, deletion, a session end or the kill switch
		// (or a link state that could not be checked): the client is told.
		errKind, errMsg = k, k
	}
	// Whatever the outcome (cut at max_tokens or the size limit, tool-only
	// error, interrupted), a part still running did not finish.
	acc.interrupt()
	parts := acc.marshal()

	// Raw frames are kept only for a cleanly completed turn and within the
	// turn budget (otherwise the next turn re-sends the text projection).
	if status != db.StatusComplete || errMsg != "" || !budget(len(raw)) {
		raw = nil
	}

	ps.stop() // no progress write may race the final one
	final := db.MessageFinal{Content: content.String(), Status: status, Error: errMsg, ErrorKind: errKind, Parts: parts, ProviderRaw: raw}
	if haveUsage {
		in, out := usage.InputTokens, usage.OutputTokens
		final.InputTokens, final.OutputTokens = &in, &out
	}
	if g != nil {
		// Settled in the final write's transaction (design 3.5).
		st := share.Settle(share.TurnResult{Dispatched: dispatched, HaveUsage: haveUsage, Usage: usage,
			Rejected: status == db.StatusError && rejectedByProvider(errKind, errStatus), Outcome: guestOutcome(status, errKind, errMsg)}, g.Reservation)
		st.UsageID = g.UsageID
		final.Settlement = &st
	}
	saved, restored, err := s.finish(r.Context(), asst.ID, final)
	if err == nil && !restored && len(published) > 0 {
		saved.Attachments = published
	}
	var quota *share.Quota
	if g != nil {
		if errors.Is(err, db.ErrNotStreaming) || errors.Is(err, db.ErrNotFound) {
			s.settleAlone(r.Context(), *final.Settlement)
		} else if err != nil {
			slog.WarnContext(ctx, "guest turn not settled; the janitor charges its reservation", "usage", g.UsageID, "err", err)
		}
		quota = s.quotaAfter(r.Context(), g)
	}
	// withQuota adds the guest's quota to a done/error payload.
	withQuota := func(m map[string]any) map[string]any {
		if g != nil {
			m["quota"] = quota
		}
		return m
	}

	logAttrs := []any{"conversation", conv.ID, "message", asst.ID, "kind", kind, "provider", asst.Provider, "model", asst.Model,
		"status", status, "error_kind", errKind, "chars", content.Len(), "parts", len(acc.parts), "turn_bytes", turnBytes, "raw_bytes", len(raw), "restored", restored,
		"files", len(published), "files_failed", filesFailed,
		"ttfb_ms", ttfb.Milliseconds(), "dur_ms", time.Since(start).Milliseconds(),
		"fast_requested", fastRequested, "speed", usage.Speed}
	if haveUsage {
		logAttrs = append(logAttrs, "input_tokens", usage.InputTokens, "output_tokens", usage.OutputTokens)
	}
	if status == db.StatusError {
		logAttrs = append(logAttrs, "err", errMsg)
	}

	if err != nil {
		deleted := deletedConv
		msg, k := "failed to save the response: "+err.Error(), KindInternal
		switch {
		case deleted && errors.Is(err, db.ErrNotStreaming):
			slog.DebugContext(ctx, "finish message: conversation was deleted", "id", asst.ID)
		case errors.Is(err, db.ErrNotStreaming):
			// Someone else ended the row (sweep after a lost lease, the
			// conversation deleted on another pod), whichever loop event
			// came first. Its replacement state was settled by them or is
			// reconciled now; report what the client will see.
			msg, k = leaseLostMsg, KindLeaseLost
			if errKind == KindLeaseLost {
				msg = errMsg
			}
			restored = s.replacementRestored(r.Context(), conv.ID, turn.Replaced)
			slog.WarnContext(ctx, "stream lease lost", "conversation", conv.ID, "message", asst.ID, "restored", restored)
		default:
			slog.ErrorContext(ctx, "finish message", "id", asst.ID, "status", status, "err", err)
		}
		slog.InfoContext(ctx, "turn", append(logAttrs, "save_error", err.Error())...)
		if !deleted {
			sw.event("error", withQuota(map[string]any{"error": msg, "kind": k, "assistant_message": nil, "restored": restored}))
		}
		return
	}
	slog.InfoContext(ctx, "turn", logAttrs...)
	switch {
	case status == db.StatusComplete && errKind == KindOutputTooLarge:
		sw.event("error", withQuota(map[string]any{"error": "the response was cut off because it exceeded the output size limit",
			"kind": KindOutputTooLarge, "assistant_message": saved, "restored": false}))
	case status == db.StatusComplete:
		pending := s.maybeStartTitle(ctx, conv, turn.History, saved)
		sw.event("done", withQuota(map[string]any{"assistant_message": saved, "title_pending": pending}))
	case status == db.StatusError:
		sw.event("error", withQuota(map[string]any{"error": errMsg, "kind": errKind, "assistant_message": saved, "restored": restored}))
	case errKind == KindPauseLimit:
		sw.event("error", withQuota(map[string]any{"error": "the tool run took too many steps and was stopped",
			"kind": KindPauseLimit, "assistant_message": saved, "restored": restored}))
	case errKind == KindPauseTooLarge:
		sw.event("error", withQuota(map[string]any{"error": "the tool results grew too large to continue the tool run",
			"kind": KindPauseTooLarge, "assistant_message": saved, "restored": restored}))
	case errKind == KindLinkRevoked:
		sw.event("error", withQuota(map[string]any{"error": "이 링크가 폐기되었거나 공유가 꺼져 응답을 중단했습니다",
			"kind": KindLinkRevoked, "assistant_message": saved, "restored": restored}))
	case errKind == KindLinkCheckFailed:
		sw.event("error", withQuota(map[string]any{"error": "링크 상태를 확인하지 못해 응답을 중단했습니다",
			"kind": KindLinkCheckFailed, "assistant_message": saved, "restored": restored}))
	}
	// interrupted: the client is gone (or aborted); nothing to send.
}

// startProvider builds the request (history with attachments for the
// model's capabilities, conversation settings) and starts the provider
// stream. A failure is recorded with fail and returns a nil channel.
func (s *Server) startProvider(pctx context.Context, touch func(), p provider.Provider, conv db.Conversation, turn db.Turn,
	sw *sseWriter, fail func(kind, msg string), dispatched, fastRequested *bool) <-chan provider.Event {
	model := turn.Assistant.Model
	caps := provider.CapsOf(p, model)
	set := parseSettings(conv.Settings)
	g := turn.Guest
	if g != nil && !share.GuestProviderAllowed(p.ID()) {
		fail(provider.KindProvider, "this provider is not available for guests")
		return nil
	}
	if g != nil {
		// Guests: capabilities and settings cut to the policy and guest
		// enforcement; the reservation decides the tools.
		for _, n := range guestNotices(g, p.ID(), caps, set) {
			sw.event("notice", n)
		}
		caps = share.GuestCaps(g.Policy, p.ID(), caps)
		set = guestSettings(g.Policy, set)
		set.CodeExecution = g.Reservation.Tools.CodeExecution
		// Fast mode as reserved (the credits were priced for it).
		set.Fast = g.Reservation.Fast
	}
	ho := HistoryOptions{Disabled: !s.AttachmentsEnabled(), Provider: p.ID(), Model: model,
		CodeExecution: set.CodeExecution && caps.CodeExecution,
		TextBudget:    s.opts.Attach.TextRequestMax, TextContextMax: s.opts.Attach.TextContextMax}
	if !ho.Disabled {
		ho.Missing = s.missingObjects(pctx, turn.History)
		current := CurrentAttachments(turn.History)
		for id := range ho.Missing {
			if current[id] {
				fail(provider.KindAttachment, "an attached file of this message is missing from storage; remove it and attach it again")
				return nil
			}
		}
	}
	msgs, omitted, err := BuildHistory(turn.History, caps, ho)
	if len(omitted) > 0 {
		sw.event("notice", provider.Notice{Kind: provider.NoticeAttachmentsOmitted, Detail: map[string]any{"items": omitted}})
	}
	if err != nil {
		fail(provider.KindOf(err), err.Error())
		return nil
	}
	req := provider.Request{
		Model:        model,
		System:       conv.SystemPrompt,
		Messages:     msgs,
		ShowThinking: set.ShowThinking && caps.ThinkingDisplay,
		Effort:       set.Effort,
		Fast:         set.Fast && caps.Fast,
		TurnBudget:   s.opts.TurnMaxBytes,
		Tools: provider.Tools{
			WebSearch: set.WebSearch && caps.WebSearch,
			// Web fetch is a sub-option of web search (off by default).
			WebFetch:      set.WebSearch && caps.WebSearch && set.WebFetch && caps.WebFetch,
			CodeExecution: set.CodeExecution && caps.CodeExecution,
		},
	}
	// Reuse the code execution container of the latest stored answer of
	// this provider (files and state carry over; the adapter retries
	// without it when it expired). A regenerate or edit starts fresh: the
	// container holds what the replaced answers produced.
	req.FreshContainer = len(turn.Replaced) > 0
	if cr, ok := p.(provider.ContainerReuser); ok && !req.FreshContainer {
		for k := len(turn.History) - 1; k >= 0; k-- {
			if m := turn.History[k]; m.Role == db.RoleAssistant && m.Provider == p.ID() && len(m.ProviderRaw) > 0 {
				req.Container = cr.ReusableContainer(m.ProviderRaw)
				break
			}
		}
	}
	if fs := s.fileSource(turn.History); fs != nil {
		fs.guest = g != nil
		req.Files = fs
	}
	if g == nil && s.opts.MCP != nil && len(set.Connectors) > 0 {
		if !caps.ClientTools {
			sw.event("notice", connectorsOff)
		} else if ts, err := s.opts.MCP.Toolset(pctx, turn.Assistant.ID, set.Connectors); err != nil {
			slog.WarnContext(pctx, "load connectors", "conversation", conv.ID, "err", err)
			fail(provider.KindProvider, "the connectors could not be loaded; try again")
			return nil
		} else if ts != nil {
			req.ClientTools = ts
			context.AfterFunc(pctx, ts.Close) // when the turn is over
		}
	}
	if g != nil {
		s.guestRequest(g, &req)
		// The exact input count (true-up) before anything is dispatched; a
		// failure here is refunded in full.
		planned := g.Reservation.Out
		if kind, msg := s.trueUp(provider.WithActivity(pctx, touch), p, g, &req); kind != "" {
			fail(kind, msg)
			return nil
		}
		if g.Reservation.Out < planned {
			// The true-up paid for a larger exact input with output: the final
			// cap (design 2.6, 7.6).
			sw.event("notice", provider.Notice{Kind: NoticeQuotaCapped, Detail: map[string]any{"max_output_tokens": g.Reservation.Out}})
		}
	}
	*fastRequested = req.Fast
	events, err := p.Stream(provider.WithActivity(pctx, touch), req)
	if err != nil {
		fail(provider.KindOf(err), err.Error())
		return nil
	}
	*dispatched = true
	return events
}

// finish writes the final state with bounded retries: each attempt gets
// DBTimeout, all of them together FinalWriteTimeout. It runs even when the
// request context is already cancelled (client disconnect). ErrNotStreaming
// is final (lease lost / deleted).
func (s *Server) finish(rctx context.Context, id string, f db.MessageFinal) (db.Message, bool, error) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(rctx), s.opts.FinalWriteTimeout)
	defer cancel()
	backoff := 100 * time.Millisecond
	for attempt := 1; ; attempt++ {
		actx, acancel := context.WithTimeout(fctx, s.opts.DBTimeout)
		m, restored, err := s.store.FinishMessage(actx, id, f)
		acancel()
		if err == nil || errors.Is(err, db.ErrNotStreaming) || errors.Is(err, db.ErrNotFound) {
			return m, restored, err
		}
		slog.WarnContext(rctx, "final write failed", "id", id, "attempt", attempt, "err", err)
		select {
		case <-fctx.Done():
			return db.Message{}, false, err
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, time.Second)
	}
}

// replacementRestored reconciles the conversation's replacement state and
// reports whether the messages a turn replaced are visible again (false if
// it replaced nothing or that cannot be determined).
func (s *Server) replacementRestored(rctx context.Context, convID string, replaced []string) bool {
	if len(replaced) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rctx), 2*s.opts.DBTimeout)
	defer cancel()
	if _, err := s.store.MarkStaleStreaming(ctx, s.opts.StaleAfter, convID); err != nil {
		slog.WarnContext(ctx, "reconcile replacements", "conversation", convID, "err", err)
	}
	n, err := s.store.CountVisible(ctx, replaced)
	if err != nil {
		slog.WarnContext(ctx, "check restored messages", "conversation", convID, "err", err)
		return false
	}
	return n > 0
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
