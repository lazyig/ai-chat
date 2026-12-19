package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"ai-chat/internal/db"
	"ai-chat/internal/share"
)

// Credit weights (docs/share-links-design.md 2.6, 7.7): O24 GET, O25 PUT,
// O26 DELETE /api/share/credit-weights.

type weightsJSON struct {
	Weights   share.WeightTable `json:"weights"`
	Version   int               `json:"version"`
	IsDefault bool              `json:"is_default"`
	UpdatedAt time.Time         `json:"updated_at"`
	// Defaults is the built-in seed (the editor's "reset to defaults").
	Defaults share.WeightTable `json:"defaults"`
	// Fallback is what a model no entry matches is charged with.
	Fallback struct {
		InputPerMTok  share.Credits `json:"input_per_mtok"`
		OutputPerMTok share.Credits `json:"output_per_mtok"`
	} `json:"fallback"`
	// Unmatched lists the live models (enabled providers) no entry matches.
	Unmatched []share.ModelRef `json:"unmatched"`
	Warnings  []string         `json:"warnings"`
}

// liveModels lists the models of the enabled providers.
func (s *Server) liveModels() []share.ModelRef {
	var out []share.ModelRef
	for _, p := range s.providers.List() {
		for _, m := range p.Models() {
			out = append(out, share.ModelRef{Provider: p.ID(), Model: m.ID})
		}
	}
	return out
}

func (s *Server) weightsView(cw db.CreditWeights) weightsJSON {
	v := weightsJSON{Weights: cw.Table, Version: cw.Version, IsDefault: cw.IsDefault, UpdatedAt: cw.UpdatedAt.UTC(), Defaults: share.DefaultWeights(),
		Warnings: []string{}}
	if v.Weights.Models == nil {
		v.Weights.Models = []share.ModelWeight{}
	}
	v.Fallback.InputPerMTok, v.Fallback.OutputPerMTok = cw.Table.Fallback()
	v.Unmatched = cw.Table.Unmatched(s.liveModels())
	for _, r := range v.Unmatched {
		v.Warnings = append(v.Warnings, "model "+r.Provider+"/"+r.Model+" matches no credit weight; the highest weight is used ("+
			v.Fallback.InputPerMTok.String()+" / "+v.Fallback.OutputPerMTok.String()+" credits per 1M input/output tokens)")
	}
	if slices.ContainsFunc(cw.Table.Models, func(m share.ModelWeight) bool { return m.Approximate }) {
		v.Warnings = append(v.Warnings, "some weights are approximate seed values; adjust them")
	}
	return v
}

func (s *Server) handleCreditWeights(w http.ResponseWriter, r *http.Request) {
	cw, err := s.store.GetCreditWeights(r.Context())
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.weightsView(cw))
}

func (s *Server) handlePutCreditWeights(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Weights json.RawMessage `json:"weights"`
	}
	if !s.decodeJSON(w, r, &in, CodeRequestTooLarge) {
		return
	}
	if len(in.Weights) == 0 || string(in.Weights) == "null" {
		writeErrorDetail(w, http.StatusBadRequest, CodeInvalidWeights, "weights are required",
			map[string]any{"errors": []share.FieldError{{Path: "", Message: "required"}}})
		return
	}
	t, err := share.NormalizeWeights([]byte(in.Weights))
	if err != nil {
		var ve *share.ValidationError
		if errors.As(err, &ve) {
			writeErrorDetail(w, http.StatusBadRequest, CodeInvalidWeights, ve.Error(), map[string]any{"errors": ve.Errors})
		} else {
			writeError(w, http.StatusBadRequest, CodeInvalidWeights, err.Error())
		}
		return
	}
	cw, err := s.store.SetCreditWeights(r.Context(), &t, actor(r))
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.weightsView(cw))
}

func (s *Server) handleResetCreditWeights(w http.ResponseWriter, r *http.Request) {
	cw, err := s.store.SetCreditWeights(r.Context(), nil, actor(r))
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.weightsView(cw))
}
