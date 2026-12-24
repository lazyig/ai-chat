//go:build integration

package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ai-chat/internal/provider"
	"ai-chat/internal/share"
)

// Credit weights and credit caps over HTTP (design 2.6, 7.7 #19–#22).

type weightsResp struct {
	Weights   share.WeightTable `json:"weights"`
	Version   int               `json:"version"`
	IsDefault bool              `json:"is_default"`
	Defaults  share.WeightTable `json:"defaults"`
	Fallback  struct {
		InputPerMTok  share.Credits `json:"input_per_mtok"`
		OutputPerMTok share.Credits `json:"output_per_mtok"`
	} `json:"fallback"`
	Unmatched []share.ModelRef `json:"unmatched"`
	Warnings  []string         `json:"warnings"`
}

func TestShareCreditsHTTP(t *testing.T) {
	e := newShareEnv(t, envConfig{})

	// O24: the built-in seed; the mock models match no entry.
	var w weightsResp
	r := e.owner("GET", "/api/share/credit-weights", nil)
	r.json(t, &w)
	if r.code != 200 || !w.IsDefault || len(w.Weights.Models) == 0 || len(w.Defaults.Models) != len(w.Weights.Models) ||
		len(w.Unmatched) != 2 || w.Fallback.OutputPerMTok != 75*share.CreditUnit {
		t.Fatalf("defaults: %d %s", r.code, r.body)
	}
	if !strings.Contains(string(r.body), `"input_per_mtok":0.1`) || !strings.Contains(string(r.body), `"web_search":0.01`) {
		t.Fatalf("decimal credits: %s", r.body)
	}
	v0 := w.Version

	// O25: invalid tables are refused with paths.
	r = e.owner("PUT", "/api/share/credit-weights", map[string]any{"weights": map[string]any{
		"models": []any{map[string]any{"pattern": "nocolon", "input_per_mtok": 1, "output_per_mtok": -1}},
		"tools":  map[string]any{"web_search": 0, "web_fetch": 0, "code_exec_turn": 0}}})
	if r.code != 400 || r.errCode() != CodeInvalidWeights || !strings.Contains(string(r.body), "models[0].pattern") || !strings.Contains(string(r.body), "models[0].output_per_mtok") {
		t.Fatalf("invalid: %d %s", r.code, r.body)
	}
	// Only m1 has a weight (1 µcr per token).
	tbl := share.WeightTable{Models: []share.ModelWeight{{Pattern: "mock:m1", Label: "M1", InputPerMTok: share.CreditUnit, OutputPerMTok: share.CreditUnit}},
		Tools: share.ToolWeights{WebSearch: 10_000}}
	r = e.owner("PUT", "/api/share/credit-weights", map[string]any{"weights": json.RawMessage(tbl.MustJSON())})
	r.json(t, &w)
	if r.code != 200 || w.IsDefault || w.Version != v0+1 || len(w.Unmatched) != 1 || w.Unmatched[0].Model != "m2" || len(w.Warnings) != 1 {
		t.Fatalf("put: %d %s", r.code, r.body)
	}

	// O4: unknown-model weights warn when the policy has a credit limit.
	p := guestPolicy()
	c := share.Credits(600)
	p.Limits.Link.Credits = &c
	r = e.owner("POST", "/api/share/policy/validate", map[string]any{"policy": json.RawMessage(p.MustJSON()), "for": "link"})
	if r.code != 200 || !strings.Contains(string(r.body), "model mock/m2 matches no credit weight") {
		t.Fatalf("validate: %d %s", r.code, r.body)
	}
	r = e.owner("POST", "/api/share/policy/validate", map[string]any{"policy": map[string]any{"v": 1}, "for": "link"})
	if r.code != 400 {
		t.Fatalf("bad policy: %d", r.code)
	}

	// A link with credits = 0.0006: chat until the credits run out.
	p.Models.Allowed = []share.ModelRef{{Provider: "mock", Model: "m1"}}
	p.Models.GuestCanChoose = false
	p.Features.WebSearch, p.Features.WebFetch, p.Features.CodeExecution = false, false, false
	p.Features.AttachmentTypes = []string{"image"}
	id, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)
	cid := g.newConversation()
	exhausted := false
	for i := 0; i < 40 && !exhausted; i++ {
		code, _, raw := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "hi"})
		e.waitStreams()
		switch {
		case code == 200:
		case code == 403 && strings.Contains(raw, `"metric":"credits"`) && strings.Contains(raw, CodeQuotaExhausted):
			exhausted = true
		default:
			t.Fatalf("turn %d: %d %s", i, code, raw)
		}
	}
	if !exhausted {
		t.Fatal("credits never ran out")
	}
	var q share.Quota
	g.do("GET", "/quota", nil).json(t, &q)
	if q.Link.Credits.Limit == nil || *q.Link.Credits.Limit != 600 || q.Link.Credits.Used > 600 || q.Link.Credits.Used == 0 || q.Session.Credits.Used != q.Link.Credits.Used {
		t.Fatalf("guest quota credits %+v %+v", q.Link.Credits, q.Session.Credits)
	}
	// O18: charged credits and the weight snapshot per turn.
	r = e.owner("GET", "/api/share/links/"+id+"/usage", nil)
	var u struct {
		Quota share.Quota `json:"quota"`
		Turns []struct {
			Charged *usageAmounts      `json:"charged"`
			Weights *share.TurnWeights `json:"weights"`
		} `json:"turns"`
	}
	r.json(t, &u)
	if len(u.Turns) == 0 || u.Turns[0].Charged == nil || u.Turns[0].Charged.Credits != 37 || u.Turns[0].Weights == nil ||
		u.Turns[0].Weights.Pattern != "mock:m1" || u.Turns[0].Weights.Version != v0+1 || u.Quota.Link.Credits.Used != q.Link.Credits.Used {
		t.Fatalf("usage: %s", r.body)
	}
	// O16: the session's credits.
	r = e.owner("GET", "/api/share/links/"+id+"/sessions", nil)
	if !strings.Contains(string(r.body), `"credits":`) {
		t.Fatalf("sessions: %s", r.body)
	}

	// O26: back to the built-in seed; past rows keep their snapshot.
	r = e.owner("DELETE", "/api/share/credit-weights", nil)
	r.json(t, &w)
	if r.code != 200 || !w.IsDefault || w.Version != v0+2 {
		t.Fatalf("reset: %d %s", r.code, r.body)
	}
	if after := e.lastUsageCredits(id); after != 37 {
		t.Fatalf("history changed: %d", after)
	}
}

func (e *shareEnv) lastUsageCredits(linkID string) share.Credits {
	e.t.Helper()
	row := e.lastUsage(linkID)
	if row.Charged == nil {
		e.t.Fatal("not settled")
	}
	return row.Charged.Credits
}

// TestShareCreditsTrueUpAndCountFailure: with a credit cap, a failed input
// count is never replaced by the byte bound (it omits framing; refunded,
// input_count_failed), and a true-up that cuts the output sends the final
// quota_capped notice.
func TestShareCreditsTrueUpAndCountFailure(t *testing.T) {
	e := newShareEnv(t, envConfig{})
	tbl := share.WeightTable{Models: []share.ModelWeight{{Pattern: "mock:*", InputPerMTok: share.CreditUnit, OutputPerMTok: share.CreditUnit}}}
	if r := e.owner("PUT", "/api/share/credit-weights", map[string]any{"weights": json.RawMessage(tbl.MustJSON())}); r.code != 200 {
		t.Fatalf("weights: %d %s", r.code, r.body)
	}
	p := guestPolicy()
	c := share.Credits(1000)
	p.Limits.Link.Credits = &c
	p.Models.GuestCanChoose = false
	p.Features.WebSearch, p.Features.WebFetch, p.Features.CodeExecution = false, false, false
	p.Features.AttachmentTypes = []string{"image"}
	id, lid, secret := e.createLink(p, nil)
	g := e.joined(lid, secret)

	// Count failure: refused before dispatch, nothing charged.
	e.prov.count = func(provider.Request) (int, error) { return 0, errors.New("count down") }
	cid := g.newConversation()
	_, evs, raw := g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "hi"})
	e.waitStreams()
	if ev := lastEvent(evs, "error"); ev == nil || ev["kind"] != KindInputCountFailed {
		t.Fatalf("count failure: %s", raw)
	}
	if row := e.lastUsage(id); row.Charged == nil || row.Charged.Credits != 0 || (row.Dispatched != nil && *row.Dispatched) {
		t.Fatalf("charged after a count failure: %+v", row)
	}
	if n := e.prov.streams.Load(); n != 0 {
		t.Fatalf("dispatched %d", n)
	}

	// The exact input is larger than the byte bound: the output is cut and
	// the final cap is announced after the planned one.
	e.prov.count = func(provider.Request) (int, error) { return 200, nil }
	_, evs, raw = g.sse("/conversations/"+cid+"/messages", map[string]any{"content": "hi"})
	e.waitStreams()
	var caps []float64
	for _, n := range eventsNamed(evs, "notice") {
		if n["kind"] == NoticeQuotaCapped {
			caps = append(caps, n["detail"].(map[string]any)["max_output_tokens"].(float64))
		}
	}
	if len(caps) != 2 || caps[1] >= caps[0] || lastEvent(evs, "done") == nil {
		t.Fatalf("notices %v: %s", caps, raw)
	}
	req := e.prov.last()
	if float64(req.MaxTokens) != caps[1] || float64(req.OutputBudget) != caps[1] {
		t.Fatalf("request max_tokens %d budget %d, notice %v", req.MaxTokens, req.OutputBudget, caps[1])
	}
	var q share.Quota
	g.do("GET", "/quota", nil).json(t, &q)
	if q.Link.Credits.Used > 1000 {
		t.Fatalf("over the cap: %v", q.Link.Credits.Used)
	}
}
