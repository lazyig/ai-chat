package db

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Part types stored in messages.parts (docs/multimodal-design.md 2.2).
const (
	PartThinking   = "thinking"
	PartText       = "text"
	PartToolCall   = "tool_call"
	PartMCPCall    = "mcp_call" // a connector (MCP) tool search or call
	PartSources    = "sources"
	PartCode       = "code"
	PartCodeResult = "code_result"
	PartFile       = "file"
)

// Part is one display part of a message. Only the fields the backend
// inspects are typed; everything else of a part travels as stored.
type Part struct {
	I      int    `json:"i"`
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	Status string `json:"status,omitempty"`
	// Code is a code part's code (an empty one, e.g. a run stopped before
	// its input arrived, shows nothing).
	Code string `json:"code,omitempty"`
	// A code result's output, outcome and stored files.
	Stdout  string   `json:"stdout,omitempty"`
	Stderr  string   `json:"stderr,omitempty"`
	Outcome string   `json:"outcome,omitempty"`
	Files   []string `json:"files,omitempty"`
}

// ParseParts decodes stored parts; NULL/invalid JSON yields nil (callers
// then fall back to content, like rows written before parts existed).
func ParseParts(raw []byte) []Part {
	if len(raw) == 0 {
		return nil
	}
	var ps []Part
	if json.Unmarshal(raw, &ps) != nil {
		return nil
	}
	return ps
}

// HasVisibleOutput reports whether a message shows the user a result: text,
// code (non-empty), a code result with output, files or a non-error outcome
// (an error or timeout without output shows nothing useful), or a stored
// file. Thinking, tool calls
// (search progress, connector calls) and sources alone are not visible output. It is the single
// predicate behind completion, replacement settling, stale recovery and
// history inclusion; the SPA has the same rule.
func HasVisibleOutput(content string, parts []Part, fileCount int) bool {
	if strings.TrimSpace(content) != "" || fileCount > 0 {
		return true
	}
	for _, p := range parts {
		switch p.Type {
		case PartFile:
			return true
		case PartCodeResult:
			if strings.TrimSpace(p.Stdout) != "" || strings.TrimSpace(p.Stderr) != "" || len(p.Files) > 0 ||
				(p.Outcome != "error" && p.Outcome != "timeout") {
				return true
			}
		case PartCode:
			if strings.TrimSpace(p.Code) != "" {
				return true
			}
		case PartText:
			if strings.TrimSpace(p.Text) != "" {
				return true
			}
		}
	}
	return false
}

// HasVisibleOutputRaw is HasVisibleOutput over stored (JSON) parts.
func HasVisibleOutputRaw(content string, parts []byte, fileCount int) bool {
	if strings.TrimSpace(content) != "" || fileCount > 0 {
		return true
	}
	return HasVisibleOutput(content, ParseParts(parts), fileCount)
}

// ReplacementSucceeded reports whether a finished answer keeps its turn:
// complete, or interrupted after producing visible output.
func ReplacementSucceeded(status string, visible bool) bool {
	return status == StatusComplete || (status == StatusInterrupted && visible)
}

// ClientParts removes the server-only fields (keys starting with "_", e.g.
// the Gemini Search Suggestions HTML) from stored parts. Parts without such
// keys are returned as they are (no decoding).
func ClientParts(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || !bytes.Contains(raw, []byte(`"_`)) {
		return raw
	}
	var ps []map[string]json.RawMessage
	if json.Unmarshal(raw, &ps) != nil {
		return raw
	}
	changed := false
	for _, p := range ps {
		for k := range p {
			if strings.HasPrefix(k, "_") {
				delete(p, k)
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(ps)
	if err != nil {
		return raw
	}
	return b
}

// PrivatePartField returns the server-only field key of the first part of
// type typ that has it (nil if none).
func PrivatePartField(raw []byte, typ, key string) json.RawMessage {
	var ps []map[string]json.RawMessage
	if json.Unmarshal(raw, &ps) != nil {
		return nil
	}
	for _, p := range ps {
		var t string
		_ = json.Unmarshal(p["type"], &t)
		if t == typ && len(p[key]) > 0 {
			return p[key]
		}
	}
	return nil
}
