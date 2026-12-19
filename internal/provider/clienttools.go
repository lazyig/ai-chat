package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// Client tools: functions the model may call and this app executes (MCP
// connectors), unlike the server tools the provider runs (Tools). The
// adapter declares Defs, and when the model calls one it runs Call and
// sends the output back in a further request, until the model answers.

// ToolDef declares one function. Schema is its JSON Schema (an object).
type ToolDef struct {
	Name        string
	Description string
	Schema      map[string]any
}

// ToolUse is one call made by the model.
type ToolUse struct {
	Name string
	// Input is the arguments object as the model wrote it (may be invalid
	// JSON: the implementation reports that to the model).
	Input json.RawMessage
}

// ToolOutput is what the model gets back.
type ToolOutput struct {
	Text    string
	IsError bool
}

// ClientTools executes the model's function calls. Implementations are used
// by one turn and called from one goroutine at a time.
type ClientTools interface {
	// Defs are the declared functions; constant during the turn.
	Defs() []ToolDef
	// Call runs one call and blocks until it has an output (it may wait
	// for the user's approval; it reports upstream activity meanwhile).
	// show updates the call's display part; false = the consumer is gone.
	Call(ctx context.Context, use ToolUse, show func(*Part) bool) ToolOutput
}

// MaxToolRounds bounds the tool rounds (requests that ended in function
// calls) of one turn. The request after the last round forbids further
// calls, so the model answers with what it has.
const MaxToolRounds = 25

// LastToolRoundNote is appended to the outputs of the last allowed round.
const LastToolRoundNote = "\n\n[The tool call limit of this turn is reached. Answer now with what you have.]"

// RunTool runs one call for an adapter, showing it as part i.
func RunTool(ctx context.Context, t ClientTools, use ToolUse, i int, send func(Event) bool) ToolOutput {
	if len(strings.TrimSpace(string(use.Input))) == 0 {
		use.Input = json.RawMessage("{}")
	}
	return t.Call(ctx, use, func(p *Part) bool {
		return send(Event{Type: EventPartEnd, Index: i, Part: p})
	})
}

// ClientToolsRejected reports whether a 400/404/422/501 error text says
// the model or server does not take function tools at all.
func ClientToolsRejected(status int, msg string) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusNotImplemented, http.StatusInternalServerError:
	default:
		return false
	}
	return toolWord.MatchString(msg) && toolsUnsupported.MatchString(msg)
}

var (
	toolWord         = regexp.MustCompile(`(?i)\b(tools?|tool[_ ]choice|function[_ ]call(ing|s)?|functions?)\b`)
	toolsUnsupported = regexp.MustCompile(`(?i)not supported|unsupported|does(n't| not) support|not available|not enabled|requires --|cannot be (combined|used)|can't be (combined|used)|extra inputs`)
)

// StatusOf is the HTTP status of a provider error (0 = none).
func StatusOf(err error) int {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Status
	}
	return 0
}
