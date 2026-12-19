package api

import (
	"testing"

	"ai-chat/internal/db"
	"ai-chat/internal/provider"
)

// Raw frames go only to the model that produced them, and only for the
// last db.ProviderRawKeep answers.
func TestRawReplayScope(t *testing.T) {
	raw := []byte(`{"v":1}`)
	var h []db.HistoryMessage
	for i := 0; i < db.ProviderRawKeep+2; i++ {
		h = append(h, db.HistoryMessage{Message: db.Message{ID: "u", Role: db.RoleUser, Content: "q"}},
			db.HistoryMessage{Message: db.Message{ID: "a", Role: db.RoleAssistant, Content: "a", Status: db.StatusComplete, Provider: "anthropic", Model: "m1"}, ProviderRaw: raw})
	}
	h = append(h, db.HistoryMessage{Message: db.Message{ID: "u", Role: db.RoleUser, Content: "q"}})
	out, _, _ := BuildHistory(h, provider.Capabilities{}, HistoryOptions{Provider: "anthropic", Model: "m1"})
	var withRaw []int
	for i, m := range out {
		if m.Raw != nil {
			withRaw = append(withRaw, i)
		}
	}
	if len(withRaw) != db.ProviderRawKeep || withRaw[0] != len(out)-2*db.ProviderRawKeep {
		t.Fatalf("raw on %v of %d", withRaw, len(out))
	}
	out, _, _ = BuildHistory(h, provider.Capabilities{}, HistoryOptions{Provider: "anthropic", Model: "m2"})
	for _, m := range out {
		if m.Raw != nil {
			t.Fatal("raw re-sent to another model")
		}
	}
}
