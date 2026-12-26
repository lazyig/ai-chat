package openai

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/openai/openai-go/v4"

	"ai-chat/internal/provider"
)

// A model may write a Markdown link itself instead of emitting a file
// citation. Recover only explicit Markdown-shaped sandbox destinations. The container listing is the authority for file IDs.
var sandboxLink = regexp.MustCompile(`\]\(\s*<?(sandbox:/[^\s<>()]+)>?`)

func sandboxPaths(text string) []string {
	var paths []string
	seen := map[string]bool{}
	for _, match := range sandboxLink.FindAllStringSubmatch(text, -1) {
		raw := strings.TrimPrefix(match[1], "sandbox:")
		if strings.HasPrefix(raw, "///") {
			raw = raw[2:]
		}
		if strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "?#") {
			continue
		}
		path, err := url.PathUnescape(raw)
		if err == nil && !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	return paths
}

// recoverSandboxFiles is a fallback for an answer without usable container
// file citations. It never downloads arbitrary files or user inputs: only
// exact paths of assistant-created files in containers used by this turn.
func (p *Provider) recoverSandboxFiles(ctx context.Context, t *turn, text string, as []annotation) bool {
	if len(t.containers) == 0 || !strings.Contains(text, "sandbox:/") {
		return true
	}
	for _, a := range as {
		if a.Type == "container_file_citation" && t.containers[a.ContainerID] && containerFileIDPattern.MatchString(a.FileID) {
			return true // the documented citation flow is authoritative
		}
	}
	paths := sandboxPaths(text)
	if len(paths) == 0 {
		return true
	}
	wanted := map[string]bool{}
	for _, path := range paths {
		wanted[path] = true
	}
	matches := map[string]annotation{}
	ambiguous := map[string]bool{}
	for id := range t.containers {
		iter := p.sdk.Containers.Files.ListAutoPaging(ctx, id, sdk.ContainerFileListParams{Limit: sdk.Int(100)})
		for iter.Next() {
			f := iter.Current()
			if f.Source != "assistant" || f.ContainerID != id || !containerFileIDPattern.MatchString(f.ID) || !wanted[f.Path] {
				continue
			}
			if prev, ok := matches[f.Path]; ok && (prev.ContainerID != id || prev.FileID != f.ID) {
				ambiguous[f.Path] = true
			}
			matches[f.Path] = annotation{Type: "container_file_citation", ContainerID: id, FileID: f.ID}
		}
		if iter.Err() != nil {
			// A partial listing cannot establish an unambiguous match.
			return t.send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeFilesFailed, Detail: object{"count": len(paths)}}})
		}
	}
	var citations []annotation
	for _, path := range paths {
		if a, ok := matches[path]; ok && !ambiguous[path] {
			citations = append(citations, a)
		}
	}
	if len(citations) < len(paths) && !t.send(provider.Event{Type: provider.EventNotice, Notice: &provider.Notice{Kind: provider.NoticeFilesFailed, Detail: object{"count": len(paths) - len(citations)}}}) {
		return false
	}
	return t.annotations(0, "", citations)
}
