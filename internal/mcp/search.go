package mcp

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"
)

// ToolInfo is a cached tool of a connector.
type ToolInfo struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
	// ReadOnly is the server's readOnlyHint.
	ReadOnly bool `json:"read_only"`
}

type candidate struct {
	conn  *connState
	tool  ToolInfo
	score int
}

// words splits text into lower-case words; snake_case, kebab-case and
// camelCase names are taken apart.
func words(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	prevLower := false
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			prevLower = false
			continue
		}
		if unicode.IsUpper(r) && prevLower {
			flush()
		}
		cur = append(cur, r)
		prevLower = unicode.IsLower(r) || unicode.IsDigit(r)
	}
	flush()
	return out
}

// score rates a tool for a query (0 = no match): words of the name count
// most, then the title and the connector, then the description.
func score(query string, qw []string, c *connState, t ToolInfo) int {
	n := 0
	if strings.EqualFold(strings.TrimSpace(query), t.Name) || strings.EqualFold(strings.TrimSpace(query), c.c.Slug+"/"+t.Name) {
		n += 100
	}
	name, title, conn := words(t.Name), words(t.Title), words(c.c.Slug+" "+c.c.Name)
	desc := strings.ToLower(t.Description)
	for _, w := range qw {
		switch {
		case has(name, w):
			n += 10
		case len([]rune(w)) >= 3 && strings.Contains(strings.ToLower(t.Name), stem(w)):
			n += 6
		}
		if has(title, w) {
			n += 5
		}
		if has(conn, w) {
			n += 3
		}
		if len([]rune(w)) >= 2 && strings.Contains(desc, stem(w)) {
			n += 2
		}
	}
	return n
}

// stem drops a plural s, so "issues" finds create_issue.
func stem(w string) string {
	if len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
		return w[:len(w)-1]
	}
	return w
}

func has(ws []string, w string) bool {
	for _, x := range ws {
		if x == w || stem(x) == stem(w) {
			return true
		}
	}
	return false
}

// rank returns the tools matching query, best first.
func rank(query string, all []candidate) []candidate {
	qw := words(query)
	var out []candidate
	for _, c := range all {
		if c.score = score(query, qw, c.conn, c.tool); c.score > 0 {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	return out
}
