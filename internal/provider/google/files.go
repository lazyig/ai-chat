package google

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"google.golang.org/genai"

	"ai-chat/internal/provider"
)

// geminiFileTTL: Gemini API files expire after 48h; the cache keeps a
// margin of one hour.
const (
	geminiFileTTL = 47 * time.Hour
	uploadBuffer  = 16 << 20 // genai uploads in 8 MiB chunks (chunk + copy)
)

// File state polling (vars for tests).
var (
	fileStatePoll    = time.Second
	fileStateTimeout = 15 * time.Second
)

// attachmentPart returns the part for attachment a: inline bytes (Agent
// Platform) or a Files API URI (AI Studio, cached).
func (p *Provider) attachmentPart(ctx context.Context, files provider.FileSource, a provider.Attachment, force bool) (*genai.Part, error) {
	if p.vertex {
		body, err := files.Open(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		defer body.Close()
		data, err := io.ReadAll(io.LimitReader(body, a.Size+1))
		if err == nil && int64(len(data)) != a.Size {
			err = fmt.Errorf("read %d bytes, expected %d", len(data), a.Size)
		}
		if err != nil {
			return nil, provider.NewError(provider.KindAttachment, p.name, 0, "reading "+a.Name+" failed: "+err.Error())
		}
		provider.NoteActivity(ctx)
		return genai.NewPartFromBytes(data, partMIME(a)), nil
	}
	acct := provider.Account(p.secret)
	if !force {
		if ref, exp := files.Ref(a.ID, provider.FileTargetGemini, acct); ref != "" && time.Now().Before(exp) {
			return genai.NewPartFromURI(ref, partMIME(a)), nil
		}
	}
	release, err := files.Acquire(ctx, uploadBuffer)
	if err != nil {
		return nil, err
	}
	defer release()
	body, err := files.Open(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	f, err := p.client.Files.Upload(ctx, provider.ActivityReader(ctx, body), &genai.UploadFileConfig{MIMEType: partMIME(a), DisplayName: a.Name})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, p.attachmentError(ctx, a, err)
	}
	if f, err = p.waitActive(ctx, f); err != nil {
		p.deleteQuietly(ctx, f.Name)
		return nil, err
	}
	expires := time.Now().Add(geminiFileTTL)
	if !f.ExpirationTime.IsZero() && f.ExpirationTime.Add(-time.Hour).Before(expires) {
		expires = f.ExpirationTime.Add(-time.Hour)
	}
	if err := files.PublishRef(ctx, a.ID, provider.FileTargetGemini, acct, f.URI, f.Name, expires); err != nil {
		p.deleteQuietly(ctx, f.Name)
		return nil, provider.NewError(provider.KindAttachment, p.name, 0, "the attachment "+a.Name+" is no longer available")
	}
	return genai.NewPartFromURI(f.URI, partMIME(a)), nil
}

// partMIME is the MIME type a file part declares. Text files go as
// text/csv (CSV) or text/plain (everything else): verified live on AI
// Studio and Agent Platform express (gemini-3.5-flash-lite) that both are
// read as documents and, with code execution, appear in the sandbox as
// input_file_N.csv / .txt; application/json is rejected with code
// execution (400 "not supported for code execution") and
// text/tab-separated-values is not placed in the sandbox, so other text
// types are not declared as themselves.
func partMIME(a provider.Attachment) string {
	if !a.IsText() {
		return a.MIME
	}
	if a.MIME == "text/csv" {
		return "text/csv"
	}
	return "text/plain"
}

// waitActive polls an uploaded file until it is ACTIVE (images and PDFs
// usually are at once), at most fileStateTimeout.
func (p *Provider) waitActive(ctx context.Context, f *genai.File) (*genai.File, error) {
	deadline := time.Now().Add(fileStateTimeout)
	for {
		switch f.State {
		case genai.FileStateActive, genai.FileStateUnspecified, "":
			return f, nil
		case genai.FileStateFailed:
			msg := "the file could not be processed"
			if f.Error != nil && f.Error.Message != "" {
				msg += ": " + provider.Truncate(p.redact(f.Error.Message), 200)
			}
			return f, provider.NewError(provider.KindAttachment, p.name, 0, msg)
		}
		if time.Now().After(deadline) {
			return f, provider.NewError(provider.KindAttachment, p.name, 0, "the uploaded file was not ready in time; try again")
		}
		select {
		case <-ctx.Done():
			return f, ctx.Err()
		case <-time.After(fileStatePoll):
		}
		provider.NoteActivity(ctx)
		next, err := p.client.Files.Get(ctx, f.Name, nil)
		if err != nil {
			return f, p.attachmentError(ctx, provider.Attachment{Name: f.DisplayName}, err)
		}
		f = next
	}
}

func (p *Provider) deleteQuietly(ctx context.Context, name string) {
	if name == "" {
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, _ = p.client.Files.Delete(dctx, name, nil)
}

func (p *Provider) attachmentError(ctx context.Context, a provider.Attachment, err error) error {
	var apierr genai.APIError
	if !errors.As(err, &apierr) {
		// Files.Upload wraps the API error with %s, losing its type:
		// classify by the status text it keeps.
		if kind, detail := classifyUploadText(err.Error()); kind != "" {
			return provider.NewError(kind, p.name, 0, "uploading "+a.Name+" failed: "+detail)
		}
	}
	ue := p.userError(ctx, err)
	var pe *provider.Error
	if errors.As(ue, &pe) && pe.Kind == provider.KindProvider {
		pe.Kind = provider.KindAttachment
		pe.Detail = "uploading " + a.Name + " failed: " + pe.Detail
	}
	return ue
}

// classifyUploadText maps the text of a wrapped upload error to an error
// kind ("" = unknown).
func classifyUploadText(msg string) (kind, detail string) {
	m := strings.ToLower(msg)
	has := func(ss ...string) bool {
		for _, s := range ss {
			if strings.Contains(m, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("resource_exhausted", "error 429", "code 429", "429 too many", "rate limit", "quota"):
		return provider.KindRateLimit, "rate limit or quota exceeded (429); wait a moment and try again"
	case has("api key not valid", "api_key_invalid", "unauthenticated", "error 401", "code 401"):
		return provider.KindAuth, "invalid credentials (401)"
	case has("permission_denied", "error 403", "code 403"):
		return provider.KindAuth, "permission denied (403)"
	case has("unavailable", "error 503", "code 503", "overloaded"):
		return provider.KindOverloaded, "the service is overloaded or unavailable (503); try again shortly"
	}
	return "", ""
}

// isFileError reports an API error about a referenced file.
func isFileError(err error) bool {
	var apierr genai.APIError
	if !errors.As(err, &apierr) || (apierr.Code != http.StatusBadRequest && apierr.Code != http.StatusForbidden && apierr.Code != http.StatusNotFound) {
		return false
	}
	m := strings.ToLower(apierr.Message)
	return strings.Contains(m, "file") && (strings.Contains(m, "not found") || strings.Contains(m, "expired") ||
		strings.Contains(m, "does not exist") || strings.Contains(m, "permission"))
}

// DeleteFile deletes an uploaded Gemini API file (deletion worker). Agent
// Platform has none; files of another key are skipped; a missing file
// counts as deleted.
func (p *Provider) DeleteFile(ctx context.Context, name, account string) (bool, error) {
	if p.vertex || account != provider.Account(p.secret) {
		return true, nil
	}
	_, err := p.client.Files.Delete(ctx, name, nil)
	var apierr genai.APIError
	if errors.As(err, &apierr) && (apierr.Code == http.StatusNotFound || apierr.Code == http.StatusForbidden) {
		return false, nil // gone (expired files answer 403/404)
	}
	if err != nil {
		return false, p.userError(ctx, err)
	}
	return false, nil
}
