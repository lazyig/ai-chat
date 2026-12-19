package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// Turn endpoints: send, regenerate and edit each start a turn (one
// StartTurn transaction) and then stream the answer (generate).
//
// All three accept "provider"/"model" and "settings" (used for this turn
// and saved on the conversation in the turn's transaction) and "expected_last_message_id": when present it must equal
// the id of the conversation's current last message ("" for an empty
// conversation), checked under the conversation row lock; otherwise 409
// with code "stale" and nothing changes.

type sendRequest struct {
	Content               string         `json:"content"`
	Provider              string         `json:"provider"`
	Model                 string         `json:"model"`
	ExpectedLastMessageID *string        `json:"expected_last_message_id"`
	AttachmentIDs         []string       `json:"attachment_ids"`
	Settings              *settingsInput `json:"settings"`
}

// editRequest replaces the last user message; AttachmentIDs is the full
// attachment list of the new message (ids already bound to the
// conversation may be reused).
type editRequest struct {
	MessageID             string         `json:"message_id"`
	Content               string         `json:"content"`
	Provider              string         `json:"provider"`
	Model                 string         `json:"model"`
	ExpectedLastMessageID *string        `json:"expected_last_message_id"`
	AttachmentIDs         []string       `json:"attachment_ids"`
	Settings              *settingsInput `json:"settings"`
}

type regenerateRequest struct {
	Provider              string         `json:"provider"`
	Model                 string         `json:"model"`
	ExpectedLastMessageID *string        `json:"expected_last_message_id"`
	Settings              *settingsInput `json:"settings"`
}

// validSettings checks the optional turn settings; it writes the error.
func validSettings(w http.ResponseWriter, in *settingsInput) bool {
	if in != nil && in.Effort != nil && !validEffort(*in.Effort) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "settings.effort must be one of \"\", low, medium, high, max")
		return false
	}
	if msg := in.cleanConnectors(); msg != "" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return false
	}
	return true
}

// Turn kinds as logged.
const (
	turnSend       = "send"
	turnRegenerate = "regenerate"
	turnEdit       = "edit"
)

// badRequestError is returned by resolveModel and mapped to 400.
type badRequestError struct{ msg string }

func (e *badRequestError) Error() string { return e.msg }

// resolveModel picks provider/model: explicit request > conversation > default.
func (s *Server) resolveModel(conv db.Conversation, reqProvider, reqModel string) (string, string, error) {
	pid, model := conv.Provider, conv.Model
	if reqProvider != "" || reqModel != "" {
		pid, model = reqProvider, reqModel
	}
	if pid == "" && model == "" {
		pid, model = s.providers.Default()
	}
	if pid == "" {
		return "", "", &badRequestError{"no provider is configured"}
	}
	if !s.providers.HasModel(pid, model) {
		// The conversation's own model may have dropped out of the live
		// listing (deprecated, filtered, listing changed). Keep using it while
		// its provider is enabled; the provider rejects it if it is really gone.
		_, enabled := s.providers.Get(pid)
		if !enabled || pid != conv.Provider || model != conv.Model {
			return "", "", &badRequestError{fmt.Sprintf("unknown provider/model: %s/%s", pid, model)}
		}
	}
	return pid, model, nil
}

func (s *Server) turnError(w http.ResponseWriter, r *http.Request, err error) {
	if shareError(w, err, http.StatusBadRequest) {
		return
	}
	var bad *badRequestError
	switch {
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, CodeBadRequest, bad.msg)
	case errors.Is(err, db.ErrBusy):
		writeError(w, http.StatusConflict, CodeBusy, err.Error())
	case errors.Is(err, db.ErrStale), errors.Is(err, db.ErrCannotEdit):
		writeError(w, http.StatusConflict, CodeStale, err.Error())
	case errors.Is(err, db.ErrNothingToRegenerate):
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
	case errors.Is(err, db.ErrConversationTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, CodeConversationTooLarge, err.Error())
	case errors.Is(err, db.ErrAttachmentGone):
		var ids []string
		var ge *db.AttachmentGoneError
		if errors.As(err, &ge) {
			ids = ge.IDs
		}
		if ids == nil {
			ids = []string{}
		}
		// attachment_ids names the expired attachments (the client marks
		// only those chips).
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": CodeAttachmentExpired, "attachment_ids": ids})
	case errors.As(err, new(*needsCodeExecutionError)):
		writeError(w, http.StatusBadRequest, CodeNeedsCodeExecution, err.Error())
	case errors.Is(err, db.ErrAttachmentNotUsable):
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
	case errors.Is(err, db.ErrAttachmentLimit):
		writeError(w, http.StatusRequestEntityTooLarge, CodeTooManyAttachments, err.Error())
	default:
		storeError(w, r, err)
	}
}

// startTurn runs the common part of the turn handlers: wait for a local
// stream on the conversation to wind down, take an admission slot (429 if
// MaxConcurrentStreams generations are running), StartTurn, then generate.
// The slot is held until the stream's final write is done.
func (s *Server) startTurn(w http.ResponseWriter, r *http.Request, kind string, p db.StartTurnParams, g *guestCtx) {
	s.streams.Add(1)
	defer s.streams.Done()
	s.waitLocal(r.Context(), p.ConversationID)

	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		writeError(w, http.StatusTooManyRequests, CodeBusy, "too many responses are being generated at once; try again shortly")
		return
	}
	if g != nil {
		// A guest also needs a guest slot: the owner keeps the rest.
		select {
		case s.guestSlots <- struct{}{}:
			defer func() { <-s.guestSlots }()
		default:
			writeError(w, http.StatusTooManyRequests, CodeBusy, "too many responses are being generated at once; try again shortly")
			return
		}
	} else {
		p.Scope = db.OwnerScope()
	}

	p.StaleAfter = s.opts.StaleAfter
	p.MaxBytes = s.opts.ConversationMaxBytes
	p.MaxAttachments = s.opts.Attach.MaxPerMessage
	if g != nil {
		p.MaxBytes = min(s.opts.ConversationMaxBytes, s.opts.Share.ConversationMaxBytes)
		p.MaxAttachments = min(p.MaxAttachments, int(g.Policy.Features.MaxAttachmentsPerMessage))
	}
	p.MaxAttachmentBytes = s.opts.Attach.MessageMaxBytes
	p.GeneratedMaxBytes = s.opts.Attach.ImageMaxBytes
	turn, err := s.store.StartTurn(r.Context(), p)
	// A stream of this process whose client is gone (stopped, disconnected)
	// and that only stores its generated files is superseded (design
	// 13.12): the turn starts as if that row were not streaming — all of
	// StartTurn's checks apply — and only once it has started (it holds its
	// own lease) are the old stream's pending files cancelled, so it
	// finishes now instead of holding the conversation for up to
	// FINALIZE_TIMEOUT. A rejected request changes nothing.
	var old *activeStream
	if errors.Is(err, db.ErrBusy) {
		s.mu.Lock()
		if a := s.active[p.ConversationID]; a != nil && a.supersedable() {
			old = a
		}
		s.mu.Unlock()
		if old != nil {
			p.Supersede = old.msgID
			turn, err = s.store.StartTurn(r.Context(), p)
		}
	}
	if err != nil {
		s.turnError(w, r, err)
		return
	}
	if old != nil {
		old.abortFiles(errSuperseded)
	}
	s.generate(w, r, turn, kind)
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in sendRequest
	if !s.decodeJSON(w, r, &in, CodeMessageTooLarge) {
		return
	}
	if !s.validAttachments(w, in.AttachmentIDs) || !validContent(w, in.Content, len(in.AttachmentIDs) > 0) ||
		!validExpected(w, in.ExpectedLastMessageID) || !validSettings(w, in.Settings) {
		return
	}
	s.startTurn(w, r, turnSend, db.StartTurnParams{
		ConversationID:        id,
		Kind:                  db.TurnSend,
		Settings:              in.Settings.json(),
		UserContent:           in.Content,
		AttachmentIDs:         in.AttachmentIDs,
		ProvisionalTitle:      titleFrom(in.Content),
		ExpectedLastMessageID: in.ExpectedLastMessageID,
		Resolve: func(c db.Conversation) (string, string, error) {
			return s.resolveModel(c, in.Provider, in.Model)
		},
		CheckAttachments: s.checkAttachments(in.Settings),
	}, nil)
}

// needsCodeExecutionError: office/data files of the new message cannot be
// used (code execution is off, or the model has no container for them).
// The turn is refused before anything is written.
type needsCodeExecutionError struct {
	names       []string
	noContainer bool // the model cannot take them at all (no code execution container)
}

func (e *needsCodeExecutionError) Error() string {
	if e.noContainer {
		return "이 모델에서는 이 파일을 사용할 수 없습니다 (코드 실행 환경에 올릴 수 없음): " + strings.Join(e.names, ", ")
	}
	return "이 파일은 코드 실행을 켜야 사용할 수 있습니다: " + strings.Join(e.names, ", ")
}

// checkAttachments returns StartTurnParams.CheckAttachments for a send or
// edit with the given settings change: office/data files need code
// execution (the merged setting and the model's capability) in a model
// that takes container files (docs 14).
func (s *Server) checkAttachments(change *settingsInput) func(db.Conversation, string, string, []db.AttachmentMeta) error {
	return func(c db.Conversation, prov, model string, atts []db.AttachmentMeta) error {
		var names []string
		for _, a := range atts {
			if blob.IsFile(a.MimeType) {
				names = append(names, a.Filename)
			}
		}
		if len(names) == 0 {
			return nil
		}
		set := parseSettings(c.Settings)
		if change != nil && change.CodeExecution != nil {
			set.CodeExecution = *change.CodeExecution
		}
		var caps provider.Capabilities
		if p, ok := s.providers.Get(prov); ok {
			caps = provider.CapsOf(p, model)
		}
		if set.CodeExecution && caps.CodeExecution && caps.Attach.ContainerFiles {
			return nil
		}
		return &needsCodeExecutionError{names: names, noContainer: !caps.CodeExecution || !caps.Attach.ContainerFiles}
	}
}

// validContent checks a user message body (it may be empty when the
// message has attachments); it writes the error response.
func validContent(w http.ResponseWriter, content string, hasAttachments bool) bool {
	if strings.TrimSpace(content) == "" && !hasAttachments {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "content is required")
		return false
	}
	if utf8.RuneCountInString(content) > maxMessageRunes {
		writeError(w, http.StatusRequestEntityTooLarge, CodeMessageTooLarge, "message too long")
		return false
	}
	return true
}

// validAttachments checks attachment_ids (format, count); it writes the
// error response. The database checks existence and ownership.
func (s *Server) validAttachments(w http.ResponseWriter, ids []string) bool {
	if len(ids) == 0 {
		return true
	}
	if !s.AttachmentsEnabled() {
		writeError(w, http.StatusServiceUnavailable, CodeAttachmentsDisabled, "attachments are not available on this server")
		return false
	}
	if len(ids) > s.opts.Attach.MaxPerMessage {
		writeError(w, http.StatusRequestEntityTooLarge, CodeTooManyAttachments,
			fmt.Sprintf("at most %d attachments per message", s.opts.Attach.MaxPerMessage))
		return false
	}
	for i, id := range ids {
		if !validID(id) {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid attachment id")
			return false
		}
		ids[i] = strings.ToLower(id)
	}
	return true
}

// validExpected checks expected_last_message_id: absent/null, "" (empty
// conversation) or a message id.
func validExpected(w http.ResponseWriter, id *string) bool {
	if id == nil || *id == "" || validID(*id) {
		return true
	}
	writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid expected_last_message_id")
	return false
}

// handleEdit replaces the last user message (and the answer after it) with
// new content and generates a new answer, in one StartTurn transaction with
// the same lease rules as send/regenerate. The replaced messages come back
// if the new answer fails.
func (s *Server) handleEdit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in editRequest
	if !s.decodeJSON(w, r, &in, CodeMessageTooLarge) {
		return
	}
	in.MessageID = strings.ToLower(in.MessageID)
	if !validID(in.MessageID) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "message_id is required")
		return
	}
	if !s.validAttachments(w, in.AttachmentIDs) || !validContent(w, in.Content, len(in.AttachmentIDs) > 0) ||
		!validExpected(w, in.ExpectedLastMessageID) || !validSettings(w, in.Settings) {
		return
	}
	s.startTurn(w, r, turnEdit, db.StartTurnParams{
		ConversationID:        id,
		Kind:                  db.TurnEdit,
		Settings:              in.Settings.json(),
		EditMessageID:         in.MessageID,
		UserContent:           in.Content,
		AttachmentIDs:         in.AttachmentIDs,
		ProvisionalTitle:      titleFrom(in.Content),
		ExpectedLastMessageID: in.ExpectedLastMessageID,
		Resolve: func(c db.Conversation) (string, string, error) {
			return s.resolveModel(c, in.Provider, in.Model)
		},
		CheckAttachments: s.checkAttachments(in.Settings),
	}, nil)
}

// handleRegenerate replaces the trailing assistant message(s) with a new
// answer; they come back if the new answer fails.
func (s *Server) handleRegenerate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in regenerateRequest
	if r.ContentLength != 0 {
		if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
			return
		}
	}
	if !validExpected(w, in.ExpectedLastMessageID) || !validSettings(w, in.Settings) {
		return
	}
	s.startTurn(w, r, turnRegenerate, db.StartTurnParams{
		ConversationID:        id,
		Kind:                  db.TurnRegenerate,
		Settings:              in.Settings.json(),
		ExpectedLastMessageID: in.ExpectedLastMessageID,
		Resolve: func(c db.Conversation) (string, string, error) {
			return s.resolveModel(c, in.Provider, in.Model)
		},
	}, nil)
}

// stopRequest names the answer to stop (optional): a stop never ends a
// newer turn than the one the client saw.
type stopRequest struct {
	MessageID string `json:"message_id"`
}

// readStop reads the optional stop body; it writes the error.
func (s *Server) readStop(w http.ResponseWriter, r *http.Request) (stopRequest, bool) {
	var in stopRequest
	if r.ContentLength != 0 && !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return in, false
	}
	if in.MessageID != "" && !validID(strings.ToLower(in.MessageID)) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "message_id must be a uuid")
		return in, false
	}
	in.MessageID = strings.ToLower(in.MessageID)
	return in, true
}

// handleStop stops the answer being generated in a conversation (the
// client's stop button: a disconnect no longer stops it). The partial
// answer is stored as interrupted. {"stopped": false}: no matching
// generation runs in this process (already finished, or another pod's
// during a rollout, which then completes normally).
func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	in, ok := s.readStop(w, r)
	if !ok {
		return
	}
	stopped := s.stopStream(r.Context(), id, in.MessageID, func(a *activeStream) bool { return a.sessionID == "" })
	writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped})
}
