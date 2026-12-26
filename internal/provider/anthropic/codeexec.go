package anthropic

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/anthropics/anthropic-sdk-go"

	"ai-chat/internal/provider"
)

// Code execution (docs/multimodal-design.md 4.7, Phase C1): the
// code_execution_20260521 server tool runs bash commands and file edits in
// a container. server_tool_use blocks (bash_code_execution,
// text_editor_code_execution) become code parts, their result blocks
// code_result parts; output files (Files API ids) are reported as
// EventFile and downloaded by the API layer (FetchFile) while the turn
// finalizes.

const (
	// maxCodeInput caps the buffered streamed input of one code call.
	maxCodeInput = 1 << 20
	// maxCodeText / maxCodeOutput cap the code and each output stream kept
	// in a part (the full text stays in the raw frames).
	maxCodeText   = 64 << 10
	maxCodeOutput = 64 << 10
	// maxFilesPerResult bounds the files one result may report.
	maxFilesPerResult = 20
)

// isCodeTool reports a code execution server tool name.
func isCodeTool(name string) bool {
	switch name {
	case "bash_code_execution", "text_editor_code_execution", "code_execution":
		return true
	}
	return false
}

// codeCall is a code execution call shown as a code part.
type codeCall struct {
	i        int
	name     string
	language string
	code     string
	command  string // text editor: view | create | str_replace
	path     string
	status   string
	cut      bool
}

func newCodeCall(i int, name string) *codeCall {
	c := &codeCall{i: i, name: name, status: "running", language: "bash"}
	if name == "code_execution" {
		c.language = "python"
	}
	return c
}

// part is the display part of the call.
func (c *codeCall) part() *provider.Part {
	m := map[string]any{"language": c.language, "code": c.code, "tool": codeToolLabel(c.name)}
	if c.command != "" {
		m["command"] = c.command
	}
	if c.path != "" {
		m["path"] = c.path
	}
	if c.cut {
		m["truncated"] = true
	}
	extra, _ := json.Marshal(m)
	return &provider.Part{Type: "code", Status: c.status, Extra: extra}
}

func codeToolLabel(name string) string {
	switch name {
	case "text_editor_code_execution":
		return "text_editor"
	case "code_execution":
		return "python"
	}
	return "bash"
}

// outputFileID is the shape of a Files API id of an output file.
var outputFileID = regexp.MustCompile(`^file_[A-Za-z0-9_-]+$`)

// applyInput fills the call from its input JSON; over: the input exceeded
// the buffer (raw is a prefix), then the code is salvaged from the prefix
// and marked truncated.
func (c *codeCall) applyInput(raw []byte, over bool) {
	var in struct {
		Command  string `json:"command"`
		Code     string `json:"code"`
		Path     string `json:"path"`
		FileText string `json:"file_text"`
		NewStr   string `json:"new_str"`
	}
	if over || json.Unmarshal(raw, &in) != nil {
		key := map[string]string{"bash_code_execution": "command", "code_execution": "code"}[c.name]
		if c.name == "text_editor_code_execution" {
			key = "file_text"
			if p := partialString(raw, "path"); p != "" {
				c.path, c.language = provider.Clip(p, 1024), languageOf(p)
			}
			if cmd := partialString(raw, "command"); cmd != "" {
				c.command = provider.Clip(cmd, 40)
			}
			if !strings.Contains(string(raw), `"file_text"`) {
				key = "new_str"
			}
		}
		c.code, c.cut = provider.Clip(partialString(raw, key), maxCodeText), true
		return
	}
	code := ""
	switch c.name {
	case "bash_code_execution":
		code = in.Command
	case "code_execution":
		code = in.Code
	case "text_editor_code_execution":
		c.command, c.path = provider.Clip(in.Command, 40), provider.Clip(in.Path, 1024)
		c.language = languageOf(in.Path)
		switch in.Command {
		case "create":
			code = in.FileText
		case "str_replace":
			code = in.NewStr
		}
	}
	if len(code) > maxCodeText {
		code, c.cut = provider.Clip(code, maxCodeText), true
	}
	c.code = code
}

// languageOf guesses a highlight language from a file name.
func languageOf(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".py":
		return "python"
	case ".sh", ".bash":
		return "bash"
	case ".js", ".mjs":
		return "javascript"
	case ".ts":
		return "typescript"
	case ".json":
		return "json"
	case ".md":
		return "markdown"
	case ".html", ".xml", ".svg":
		return "xml"
	case ".css":
		return "css"
	case ".sql":
		return "sql"
	case ".yaml", ".yml":
		return "yaml"
	case ".csv", ".txt", "":
		return "plaintext"
	}
	return "plaintext"
}

// codeResult decodes a *_code_execution_tool_result block into the
// code_result part (for the call it answers) and the output file ids.
func codeResult(c *codeCall, raw []byte) (*provider.Part, []string) {
	var r struct {
		Content json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(raw, &r)
	var body struct {
		Type       string `json:"type"`
		ErrorCode  string `json:"error_code"`
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		ReturnCode *int   `json:"return_code"`
		Content    any    `json:"content"` // bash: [{file_id}], view: text
		IsUpdate   bool   `json:"is_file_update"`
	}
	_ = json.Unmarshal(r.Content, &body)
	m := map[string]any{"code_i": c.i}
	var files []string
	outcome := "ok"
	cut := false
	clip := func(s string) string {
		if len(s) > maxCodeOutput {
			cut = true
			return provider.Clip(s, maxCodeOutput)
		}
		return s
	}
	switch {
	case body.ErrorCode != "" || strings.HasSuffix(body.Type, "_error"):
		outcome = "error"
		if body.ErrorCode == "execution_time_exceeded" {
			outcome = "timeout"
		}
		m["error_code"] = provider.Clip(cmp.Or(body.ErrorCode, "error"), 100)
	case strings.HasSuffix(body.Type, "view_result"):
		if s, ok := body.Content.(string); ok {
			m["stdout"] = clip(s)
		}
	case strings.HasSuffix(body.Type, "create_result"):
		if body.IsUpdate {
			m["is_file_update"] = true
		}
	case strings.HasSuffix(body.Type, "str_replace_result"):
		var sr struct {
			Lines []string `json:"lines"`
		}
		_ = json.Unmarshal(r.Content, &sr)
		if len(sr.Lines) > 0 {
			m["stdout"] = clip(strings.Join(sr.Lines, "\n"))
		}
	default: // bash_code_execution_result, code_execution_result
		m["stdout"], m["stderr"] = clip(body.Stdout), clip(body.Stderr)
		rc := 0
		if body.ReturnCode != nil {
			rc = *body.ReturnCode
		}
		m["return_code"] = rc
		if rc != 0 {
			outcome = "failed"
		}
		if outs, ok := body.Content.([]any); ok {
			for _, o := range outs {
				if ob, ok := o.(map[string]any); ok {
					if id, _ := ob["file_id"].(string); id != "" && len(files) < maxFilesPerResult && outputFileID.MatchString(id) {
						files = append(files, id)
					}
				}
			}
		}
	}
	m["outcome"] = outcome
	if cut {
		m["truncated"] = true
	}
	extra, _ := json.Marshal(m)
	return &provider.Part{Type: "code_result", Extra: extra}, files
}

// partialString decodes the (possibly cut off) JSON string value of key in
// a JSON object prefix ("" if the key is not there).
func partialString(raw []byte, key string) string {
	s := string(raw)
	i := strings.Index(s, `"`+key+`"`)
	if i < 0 {
		return ""
	}
	s = s[i+len(key)+2:]
	j := strings.IndexByte(s, '"')
	if j < 0 || strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s[:j]), ":")) != "" {
		return ""
	}
	s = s[j+1:]
	var b strings.Builder
	for len(s) > 0 && b.Len() < maxCodeText+8 {
		ch := s[0]
		switch {
		case ch == '"':
			return b.String()
		case ch == '\\':
			if len(s) < 2 {
				return b.String()
			}
			if s[1] == 'u' {
				if len(s) < 6 {
					return b.String()
				}
				if v, err := strconv.ParseUint(s[2:6], 16, 32); err == nil {
					b.WriteRune(rune(v))
				}
				s = s[6:]
				continue
			}
			switch e := s[1]; e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			default: // \" \\ \/
				b.WriteByte(e)
			}
			s = s[2:]
		default:
			_, size := utf8.DecodeRuneInString(s)
			b.WriteString(s[:size])
			s = s[size:]
		}
	}
	return b.String()
}

// FetchFile streams a generated file from the Files API (metadata first:
// its size lets the caller stream it to storage, and files that cannot be
// downloaded are refused).
func (p *Provider) FetchFile(ctx context.Context, fileID string) (io.ReadCloser, provider.FileMetadata, error) {
	meta, err := p.client.Files.GetMetadata(ctx, fileID, sdk.FileGetMetadataParams{})
	if err != nil {
		return nil, provider.FileMetadata{}, p.userError(ctx, err)
	}
	if !meta.Downloadable {
		return nil, provider.FileMetadata{}, provider.NewError(provider.KindProvider, "Anthropic", 0, "the generated file is not downloadable")
	}
	res, err := p.client.Files.Download(ctx, fileID, sdk.FileDownloadParams{})
	if err != nil {
		return nil, provider.FileMetadata{}, p.userError(ctx, err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, provider.FileMetadata{}, provider.NewError(provider.KindProvider, "Anthropic", res.StatusCode, "downloading the generated file failed")
	}
	return res.Body, provider.FileMetadata{Size: meta.SizeBytes, Name: meta.Filename, MIME: meta.MimeType}, nil
}

// ReusableContainer returns the code execution container of a stored raw
// response of this API key while it has more than a minute to live.
func (p *Provider) ReusableContainer(raw []byte) string {
	var env rawEnvelope
	if json.Unmarshal(raw, &env) != nil || env.V != rawVersion || env.Provider != "anthropic" || env.Account != provider.Account(p.apiKey) {
		return ""
	}
	for k := len(env.Frames) - 1; k >= 0; k-- {
		if c := env.Frames[k].Container; c != nil && c.ID != "" {
			if time.Until(c.ExpiresAt) > time.Minute {
				return c.ID
			}
			return ""
		}
	}
	return ""
}

// containerError reports a request error about the container parameter
// (expired or unknown container): the request is retried once without it.
func containerError(err error) bool {
	var apierr *sdk.Error
	if !errors.As(err, &apierr) || (apierr.StatusCode != http.StatusBadRequest && apierr.StatusCode != http.StatusNotFound) {
		return false
	}
	m := strings.ToLower(apiMessage(apierr.RawJSON()))
	if !strings.Contains(m, "container") || messagesPath.MatchString(m) {
		return false
	}
	for _, s := range []string{"expired", "not found", "does not exist", "no longer", "invalid", "unknown", "not available"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

var (
	_ provider.FileFetcher     = (*Provider)(nil)
	_ provider.ContainerReuser = (*Provider)(nil)
)
