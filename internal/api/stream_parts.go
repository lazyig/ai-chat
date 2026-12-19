package api

import (
	"encoding/json"
	"strings"

	"ai-chat/internal/db"
	"ai-chat/internal/mcp"
)

// partsAcc accumulates the display parts of a turn by app index.
type partsAcc struct {
	parts []*accPart
	byIdx map[int]*accPart
	// nonText: a part other than text exists, so parts are stored (a
	// text-only answer keeps parts NULL; content is its text).
	nonText bool
}

type accPart struct {
	I      int
	Type   string
	Text   strings.Builder
	Status string
	// extraSize is the size of the accepted extra JSON (charged to the turn
	// budget; a re-emitted part is charged only its growth).
	extraSize int
	// extra holds the part's other fields (provider.Part.Extra), replaced
	// as a whole by part_start/part_end.
	extra map[string]json.RawMessage
}

func newPartsAcc() *partsAcc { return &partsAcc{byIdx: map[int]*accPart{}} }

// get returns part i, creating it with typ if it does not exist.
func (a *partsAcc) get(i int, typ string) *accPart {
	if p, ok := a.byIdx[i]; ok {
		return p
	}
	p := &accPart{I: i, Type: typ}
	a.byIdx[i] = p
	// Keep index order (adapters assign increasing indexes; be safe anyway).
	at := len(a.parts)
	for at > 0 && a.parts[at-1].I > i {
		at--
	}
	a.parts = append(a.parts, nil)
	copy(a.parts[at+1:], a.parts[at:])
	a.parts[at] = p
	if typ != db.PartText {
		a.nonText = true
	}
	return p
}

// extraDelta is what replacing the extra fields with raw adds to the turn
// budget (negative when it shrinks). Check it before setExtra: nothing is
// decoded or kept for rejected metadata.
func (p *accPart) extraDelta(raw json.RawMessage) int { return len(raw) - p.extraSize }

// setExtra replaces the part's extra fields with the JSON object raw (nil
// or invalid = none).
func (p *accPart) setExtra(raw json.RawMessage) {
	p.extra, p.extraSize = nil, 0
	if len(raw) == 0 {
		return
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	p.extraSize = len(raw)
	for k := range m {
		switch k {
		case "i", "type", "text", "status":
			delete(m, k) // the typed fields win
		}
	}
	if len(m) > 0 {
		p.extra = m
	}
}

// listField reads a JSON string list from the extra fields.
func (p *accPart) listField(k string) []string {
	var l []string
	if raw, ok := p.extra[k]; ok {
		_ = json.Unmarshal(raw, &l)
	}
	return l
}

// setField sets one extra field (kept by later part_end events of the
// adapter: see keepAPIFields).
func (p *accPart) setField(k string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if p.extra == nil {
		p.extra = map[string]json.RawMessage{}
	}
	p.extraSize += len(b) - len(p.extra[k])
	p.extra[k] = b
}

// apiFields are the code_result fields the API maintains (stored files).
var apiFields = []string{"files", "files_failed"}

// keepAPIFields carries the API-maintained fields of old over to raw (an
// adapter's replacement extra), unless raw sets them itself.
func keepAPIFields(old map[string]json.RawMessage, raw json.RawMessage) json.RawMessage {
	keep := map[string]json.RawMessage{}
	for _, k := range apiFields {
		if v, ok := old[k]; ok {
			keep[k] = v
		}
	}
	if len(keep) == 0 {
		return raw
	}
	var m map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &m) != nil {
		return raw
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	for k, v := range keep {
		if _, ok := m[k]; !ok {
			m[k] = v
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return b
}

func extraSizeOf(p *accPart) int {
	if p == nil {
		return 0
	}
	return p.extraSize
}

// dbParts are the parts as the visible-output predicate sees them.
func (a *partsAcc) dbParts() []db.Part {
	out := make([]db.Part, len(a.parts))
	for k, p := range a.parts {
		out[k] = db.Part{I: p.I, Type: p.Type, Text: p.Text.String(), Status: p.Status}
		switch p.Type {
		case db.PartCode:
			_ = json.Unmarshal(p.extra["code"], &out[k].Code)
		case db.PartCodeResult:
			_ = json.Unmarshal(p.extra["stdout"], &out[k].Stdout)
			_ = json.Unmarshal(p.extra["stderr"], &out[k].Stderr)
			_ = json.Unmarshal(p.extra["outcome"], &out[k].Outcome)
			_ = json.Unmarshal(p.extra["files"], &out[k].Files)
		}
	}
	return out
}

// interrupt marks parts still running as incomplete (the stream did not
// finish them).
func (a *partsAcc) interrupt() {
	for _, p := range a.parts {
		if p.Status == "running" || p.Status == mcp.StatusWaiting {
			p.Status = "incomplete"
		}
	}
}

// has reports whether a part of type typ exists.
func (a *partsAcc) has(typ string) bool {
	for _, p := range a.parts {
		if p.Type == typ {
			return true
		}
	}
	return false
}

// hasExtra reports whether a part carries extra fields (then parts are
// stored even for text-only answers: e.g. text citations).
func (a *partsAcc) hasExtra() bool {
	for _, p := range a.parts {
		if len(p.extra) > 0 {
			return true
		}
	}
	return false
}

// marshal serializes the parts (storage form, server-only "_" fields
// included), or nil for a text-only answer.
func (a *partsAcc) marshal() []byte {
	if (!a.nonText && !a.hasExtra()) || len(a.parts) == 0 {
		return nil
	}
	out := make([]map[string]any, len(a.parts))
	for k, p := range a.parts {
		m := partMap(p, true)
		m["i"] = p.I
		out[k] = m
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return b
}

// partMap is the JSON object of a part; withPrivate includes the
// server-only "_" fields.
func partMap(p *accPart, withPrivate bool) map[string]any {
	m := make(map[string]any, 3+len(p.extra))
	for k, v := range p.extra {
		if withPrivate || !strings.HasPrefix(k, "_") {
			m[k] = v
		}
	}
	m["type"] = p.Type
	if p.Text.Len() > 0 || p.Type == db.PartThinking || p.Type == db.PartText {
		m["text"] = p.Text.String()
	}
	if p.Status != "" {
		m["status"] = p.Status
	}
	return m
}

// partJSON is the client form of a part (SSE).
func partJSON(p *accPart) map[string]any { return partMap(p, false) }
