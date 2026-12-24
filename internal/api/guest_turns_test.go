package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Fast mode for guests follows the link's features.fast.
func TestGuestFastSetting(t *testing.T) {
	p := share.DefaultPolicy("anthropic", "a")
	on := true
	if err := checkGuestSettings(p, &settingsInput{Fast: &on}); err == nil {
		t.Fatal("fast accepted while the link disallows it")
	}
	if guestSettings(p, ConversationSettings{Fast: true}).Fast {
		t.Fatal("stored fast kept while the link disallows it")
	}
	p.Features.Fast = true
	if err := checkGuestSettings(p, &settingsInput{Fast: &on}); err != nil {
		t.Fatal(err)
	}
	if !guestSettings(p, ConversationSettings{Fast: true}).Fast {
		t.Fatal("stored fast dropped")
	}
}

func TestOpenAIGuestRejected(t *testing.T) {
	p := &scriptProvider{id: "openai", run: replyWith("must not run")}
	s, _ := newTestServer(t, newFakeStore(), Options{}, p)
	pol := share.DefaultPolicy("openai", "m1")
	if got := s.usableModels(pol); len(got) != 0 {
		t.Fatalf("OpenAI models advertised to guests: %v", got)
	}
	if _, ok := s.guestDefaultModel(pol); ok {
		t.Fatal("OpenAI became the guest default")
	}
	_, err := s.guestPlan("hi")(db.GuestPlanInput{Policy: pol, Provider: "openai", Model: "m1", Kind: db.TurnSend})
	if err == nil {
		t.Fatal("OpenAI guest reservation was accepted")
	}
}

func TestShareDefaultsWithOwnerOnlyProvider(t *testing.T) {
	openai := &scriptProvider{id: "openai", run: replyWith("ok")}
	other := &scriptProvider{id: "mock", run: replyWith("ok")}
	for _, ps := range [][]provider.Provider{{openai}, {openai, other}} {
		s, _ := newTestServer(t, newFakeStore(), Options{}, ps...)
		w := httptest.NewRecorder()
		s.handleShareDefaults(w, httptest.NewRequest(http.MethodGet, "/api/share/defaults", nil))
		var result struct {
			Policy share.Policy `json:"policy"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(ps) == 1 && len(result.Policy.Models.Allowed) != 0 {
			t.Fatalf("OpenAI-only server advertised guest defaults: %+v", result.Policy.Models)
		}
		if len(ps) == 2 && result.Policy.Models.Default.Provider != other.ID() {
			t.Fatalf("guest default did not fall back: %+v", result.Policy.Models)
		}
	}
}

// A guest turn that runs in fast mode is planned with the fast (2x token)
// credit weights; otherwise with the standard ones.
func TestGuestPlanFastWeights(t *testing.T) {
	p := &capsProvider{scriptProvider: &scriptProvider{id: "s", run: replyWith("ok")}, caps: provider.Capabilities{Fast: true}}
	s, _ := newTestServer(t, newFakeStore(), Options{}, p)
	pol := share.DefaultPolicy("s", "m1")
	w := share.TurnWeights{InputPerMTok: 4 * share.CreditUnit, OutputPerMTok: 20 * share.CreditUnit, WebSearch: 10_000}
	on := true
	plan := func(pol share.Policy, fast bool) share.Reservation {
		t.Helper()
		in := db.GuestPlanInput{Policy: pol, Provider: "s", Model: "m1", Kind: db.TurnSend, Weights: w,
			Conversation: db.Conversation{Settings: (&settingsInput{Fast: &fast}).json()}}
		r, err := s.guestPlan("hi")(in)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// The link disallows fast: standard weights even with the setting on.
	if r := plan(pol, on); r.Fast || r.Weights != w {
		t.Fatalf("fast while the link disallows it: %+v", r.Weights)
	}
	pol.Features.Fast = true
	if r := plan(pol, false); r.Fast || r.Weights != w {
		t.Fatalf("fast while the setting is off: %+v", r.Weights)
	}
	r := plan(pol, on)
	if !r.Fast || r.Weights != w.WithFast() || r.Weights.InputPerMTok != 8*share.CreditUnit || r.Weights.OutputPerMTok != 40*share.CreditUnit ||
		r.Weights.WebSearch != w.WebSearch || r.Credits != r.Weights.Cost(r.In, r.Out, r.Searches, r.Fetches, r.Code) {
		t.Fatalf("fast plan %+v", r)
	}
	// A model without fast mode is never priced as fast.
	p.caps.Fast = false
	if r := plan(pol, on); r.Fast || r.Weights != w {
		t.Fatalf("fast without the capability: %+v", r.Weights)
	}
}
