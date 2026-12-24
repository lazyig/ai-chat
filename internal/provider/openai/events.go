package openai

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf16"

	"ai-chat/internal/provider"
)

type annotation struct {
	Type, URL, Title, Filename string
	End                        int    `json:"end_index"`
	FileID                     string `json:"file_id"`
	ContainerID                string `json:"container_id"`
}
type content struct {
	Type, Text, Refusal string
	Annotations         []annotation
}
type item struct {
	Type, Status, Name, Arguments, Code string
	CallID                              string `json:"call_id"`
	ContainerID                         string `json:"container_id"`
	Content                             []content
	Summary                             []content
	Outputs                             []struct{ Type, Logs string }
	Action                              struct{ Query, URL string }
}
type response struct {
	Output []json.RawMessage
	Usage  *struct {
		Input  int `json:"input_tokens"`
		Output int `json:"output_tokens"`
	}
	Incomplete struct{ Reason string } `json:"incomplete_details"`
}
type streamEvent struct {
	Type, Delta  string
	OutputIndex  int `json:"output_index"`
	ContentIndex int `json:"content_index"`
	SummaryIndex int `json:"summary_index"`
	Item         item
	Response     response
}
type partKey struct {
	output, content int
	kind            string
}
type partState struct {
	index int
	text  strings.Builder
}
type turn struct {
	next        int
	usage       provider.Usage
	sources     []object
	sourceIDs   map[string]int
	sourceIndex int
	files       map[string]bool
	containers  map[string]bool
	send        func(provider.Event) bool
}

func (t *turn) alloc() int { i := t.next; t.next++; return i }
func (t *turn) part(i int, typ, status string, extra object) bool {
	b, _ := json.Marshal(extra)
	return t.send(provider.Event{Type: provider.EventPartEnd, Index: i, Part: &provider.Part{Type: typ, Status: status, Extra: b}})
}
func (t *turn) error(err error) { t.send(provider.Event{Type: provider.EventError, Err: err}) }
func (t *turn) annotations(i int, text string, as []annotation) bool {
	var cites []object
	for _, a := range as {
		switch a.Type {
		case "url_citation":
			u, err := url.Parse(a.URL)
			if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
				continue
			}
			id, ok := t.sourceIDs[a.URL]
			if !ok {
				if len(t.sources) >= 200 {
					continue
				}
				id = len(t.sources)
				t.sourceIDs[a.URL] = id
				t.sources = append(t.sources, object{"url": a.URL, "title": a.Title})
			}
			runes := []rune(text)
			if a.End < 0 || a.End > len(runes) {
				continue
			}
			cites = append(cites, object{"end": len(utf16.Encode(runes[:a.End])), "web": []int{id}})
		case "container_file_citation":
			// Only a hosted Code Interpreter call in this turn can authorize
			// downloading its container files; never follow an arbitrary ID.
			if !t.containers[a.ContainerID] || !containerFileIDPattern.MatchString(a.FileID) {
				continue
			}
			ref := containerFileRef(a.ContainerID, a.FileID)
			if t.files[ref] {
				continue
			}
			if len(t.files) >= 20 {
				if !t.send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeFilesFailed, Detail: object{"count": 1}}}) {
					return false
				}
				continue
			}
			t.files[ref] = true
			fi := t.alloc()
			if !t.send(provider.Event{Type: provider.EventFile, Index: fi, File: &provider.GeneratedFile{ProviderFile: ref, Name: a.Filename}}) {
				return false
			}
		}
	}
	if len(cites) > 0 {
		if t.sourceIndex < 0 {
			t.sourceIndex = t.alloc()
		}
		if !t.part(t.sourceIndex, "sources", "", object{"web": t.sources}) {
			return false
		}
		return t.part(i, "text", "", object{"cites": cites})
	}
	return true
}
