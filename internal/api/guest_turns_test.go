package api

import (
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
