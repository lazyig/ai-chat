package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClientParts(t *testing.T) {
	plain := json.RawMessage(`[{"i":0,"type":"text","text":"a \"_x\""}]`)
	if got := ClientParts(plain); string(got) != string(plain) {
		t.Fatalf("unchanged parts rewritten: %s", got)
	}
	in := json.RawMessage(`[{"i":0,"type":"sources","web":[],"_search_entry_point":"<b>"},{"i":1,"type":"text","text":"t"}]`)
	got := string(ClientParts(in))
	if strings.Contains(got, "_search_entry_point") || !strings.Contains(got, `"web":[]`) || !strings.Contains(got, `"text":"t"`) {
		t.Fatalf("client parts %s", got)
	}
	m := Message{ID: "x", Parts: in}
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "<b>") || !strings.Contains(string(b), `"id":"x"`) {
		t.Fatalf("message JSON %s", b)
	}
	if raw := PrivatePartField(in, PartSources, "_search_entry_point"); string(raw) != `"\u003cb\u003e"` && string(raw) != `"<b>"` {
		t.Fatalf("private field %s", raw)
	}
}

func TestVisibleOutputCode(t *testing.T) {
	cases := []struct {
		parts string
		want  bool
	}{
		{`[{"i":0,"type":"code","code":"print(1)","status":"done"}]`, true},
		{`[{"i":0,"type":"code","code":"  ","status":"incomplete"}]`, false},                                    // stopped before its input arrived
		{`[{"i":0,"type":"code","status":"incomplete"},{"i":1,"type":"code_result","outcome":"error"}]`, false}, // error without output
		{`[{"i":1,"type":"code_result","outcome":"timeout","stderr":"killed"}]`, true},
		{`[{"i":1,"type":"code_result","outcome":"error","files":["g"]}]`, true},
		{`[{"i":1,"type":"code_result","outcome":"ok"}]`, true}, // e.g. a file created
		{`[{"i":1,"type":"code_result","outcome":"failed","return_code":1}]`, true},
		{`[{"i":0,"type":"file","attachment_id":"x"}]`, true},
		{`[{"i":0,"type":"tool_call","tool":"web_search"},{"i":1,"type":"thinking","text":"x"}]`, false},
	}
	for _, c := range cases {
		if got := HasVisibleOutputRaw("", []byte(c.parts), 0); got != c.want {
			t.Errorf("%s: %v", c.parts, got)
		}
	}
	if !HasVisibleOutputRaw("", nil, 1) {
		t.Error("file_count alone")
	}
}
