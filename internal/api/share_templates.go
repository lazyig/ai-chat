package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"ai-chat/internal/db"
	"ai-chat/internal/share"
)

// --- O5–O8: templates ---------------------------------------------------------------

const maxTemplateName = 100
const maxDescription = 2000

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	ts, err := s.store.ListTemplates(r.Context())
	if err != nil {
		storeError(w, r, err)
		return
	}
	if ts == nil {
		ts = []db.Template{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": ts})
}

type templateInput struct {
	Name                   *string         `json:"name"`
	Description            *string         `json:"description"`
	Policy                 json.RawMessage `json:"policy"`
	DefaultDurationSeconds json.RawMessage `json:"default_duration_seconds"`
}

// duration parses default_duration_seconds: absent (set=false), null or a
// positive integer.
func parseDuration(raw json.RawMessage) (d *int64, set bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true, nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil || n <= 0 || n > 10*366*24*3600 {
		return nil, true, errors.New("default_duration_seconds must be a positive number of seconds or null")
	}
	return &n, true, nil
}

func validTemplateName(n string) (string, bool) {
	n = strings.TrimSpace(n)
	return n, n != "" && utf8.RuneCountInString(n) <= maxTemplateName
}

func (s *Server) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	var in templateInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	name, ok := validTemplateName(deref(in.Name))
	if !ok {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "name must be 1-100 characters")
		return
	}
	desc := strings.TrimSpace(deref(in.Description))
	if utf8.RuneCountInString(desc) > maxDescription {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "description too long")
		return
	}
	d, _, err := parseDuration(in.DefaultDurationSeconds)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	p, _, ok := s.normalizePolicy(w, r, in.Policy, share.ForTemplate)
	if !ok {
		return
	}
	t, err := s.store.CreateTemplate(r.Context(), db.Template{Name: name, Description: desc, Policy: p.MustJSON(), DefaultDurationSeconds: d}, actor(r))
	if errors.Is(err, db.ErrConflict) {
		writeError(w, http.StatusConflict, CodeConflict, "a template with this name exists")
		return
	}
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) handlePatchTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in templateInput
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	var p db.TemplatePatch
	if in.Name != nil {
		name, ok := validTemplateName(*in.Name)
		if !ok {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "name must be 1-100 characters")
			return
		}
		p.Name = &name
	}
	if in.Description != nil {
		d := strings.TrimSpace(*in.Description)
		if utf8.RuneCountInString(d) > maxDescription {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "description too long")
			return
		}
		p.Description = &d
	}
	var err error
	if p.Duration, p.SetDuration, err = parseDuration(in.DefaultDurationSeconds); err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	if in.Policy != nil {
		pol, _, ok := s.normalizePolicy(w, r, in.Policy, share.ForTemplate)
		if !ok {
			return
		}
		p.Policy = pol.MustJSON()
	}
	t, err := s.store.UpdateTemplate(r.Context(), id, p, actor(r))
	if errors.Is(err, db.ErrConflict) {
		writeError(w, http.StatusConflict, CodeConflict, "a template with this name exists")
		return
	}
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleDeleteTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	if err := s.store.DeleteTemplate(r.Context(), id, actor(r)); err != nil {
		storeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
