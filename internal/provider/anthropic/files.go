package anthropic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"ai-chat/internal/provider"
)

// uploadName is the Files API file name of an attachment: the API rejects
// < > : " | ? * \ / and control characters (1-255 characters).
func uploadName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*\/`, r) {
			b.WriteRune('_')
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	for len(out) > 255 {
		_, size := utf8.DecodeLastRuneInString(out)
		out = out[:len(out)-size]
	}
	if strings.TrimSpace(out) == "" {
		return "file"
	}
	return out
}

// uploadMIME is the Content-Type an attachment is uploaded with: text files
// as text/plain (document blocks take PDF and text/plain only; the name
// keeps the extension, so the container copy is still data.csv).
func uploadMIME(a provider.Attachment) string {
	if a.Kind == provider.AttachText {
		return "text/plain"
	}
	return a.MIME
}

// fileTTL is the Files API expiry set on uploads; a cached file is
// uploaded again once less than fileRenewBefore of it is left.
const (
	fileTTL         = 30 * 24 * time.Hour
	fileRenewBefore = 24 * time.Hour
)

// fileID returns a Files API id for attachment a: the cached one for this
// API key, or a fresh upload streamed from storage (multipart body through
// a pipe: constant memory, chunked).
func (p *Provider) fileID(ctx context.Context, files provider.FileSource, a provider.Attachment, o buildOpts) (string, error) {
	acct := provider.Account(p.apiKey)
	if ref, exp := files.Ref(a.ID, provider.FileTargetAnthropic, acct); ref != "" && (exp.IsZero() || time.Until(exp) > fileRenewBefore) &&
		!o.reuploadAll && !slices.Contains(o.stale, ref) {
		return ref, nil
	}
	body, err := files.Open(ctx, a.ID)
	if err != nil {
		return "", err
	}
	defer body.Close()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := mw.WriteField("expires_in_seconds", strconv.Itoa(int(fileTTL/time.Second)))
		if err == nil {
			h := textproto.MIMEHeader{}
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, quoteEscaper.Replace(uploadName(a.Name))))
			h.Set("Content-Type", uploadMIME(a))
			var part io.Writer
			if part, err = mw.CreatePart(h); err == nil {
				_, err = io.Copy(part, provider.ActivityReader(ctx, body))
			}
		}
		if err == nil {
			err = mw.Close()
		}
		pw.CloseWithError(err)
	}()
	meta, err := p.client.Files.Upload(ctx, sdk.FileUploadParams{},
		option.WithRequestBody(mw.FormDataContentType(), pr), option.WithMaxRetries(0))
	pr.CloseWithError(errors.New("upload finished")) // unblock the writer on an early failure
	<-done
	if err != nil {
		return "", p.fileError(ctx, a, err)
	}
	expires := meta.ExpiresAt
	if expires.IsZero() {
		expires = time.Now().Add(fileTTL)
	}
	if err := files.PublishRef(ctx, a.ID, provider.FileTargetAnthropic, acct, meta.ID, "", expires); err != nil {
		// The attachment went away meanwhile: don't leave the file behind.
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_, _ = p.client.Files.Delete(dctx, meta.ID, sdk.FileDeleteParams{})
		cancel()
		return "", provider.NewError(provider.KindAttachment, "Anthropic", 0, "the attachment "+a.Name+" is no longer available")
	}
	return meta.ID, nil
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "")

func (p *Provider) fileError(ctx context.Context, a provider.Attachment, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ue := p.userError(ctx, err)
	var pe *provider.Error
	if errors.As(ue, &pe) && pe.Kind == provider.KindProvider {
		pe.Kind = provider.KindAttachment
		pe.Detail = "uploading " + a.Name + " failed: " + pe.Detail
	}
	return ue
}

var fileIDPattern = regexp.MustCompile(`\bfile_[A-Za-z0-9_-]+`)

// rejectedFileIDs extracts the file ids an API error names (so only those
// are uploaded again); nil if it names none.
func rejectedFileIDs(err error) []string {
	var apierr *sdk.Error
	if !errors.As(err, &apierr) {
		return nil
	}
	return fileIDPattern.FindAllString(apiMessage(apierr.RawJSON()), -1)
}

// allIn reports whether every id is in set.
func allIn(ids []string, set map[string]bool) bool {
	for _, id := range ids {
		if !set[id] {
			return false
		}
	}
	return len(ids) > 0
}

// isFileError reports an API error about a referenced file (unknown,
// deleted or expired file id).
func isFileError(err error) bool {
	var apierr *sdk.Error
	if !errors.As(err, &apierr) || (apierr.StatusCode != http.StatusBadRequest && apierr.StatusCode != http.StatusNotFound) {
		return false
	}
	m := strings.ToLower(apiMessage(apierr.RawJSON()))
	return strings.Contains(m, "file") && (strings.Contains(m, "not found") || strings.Contains(m, "expired") ||
		strings.Contains(m, "does not exist") || strings.Contains(m, "no longer"))
}

// DeleteFile deletes an uploaded file (deletion worker). Files of another
// API key are skipped; a missing file counts as deleted.
func (p *Provider) DeleteFile(ctx context.Context, ref, account string) (bool, error) {
	if account != provider.Account(p.apiKey) {
		return true, nil
	}
	_, err := p.client.Files.Delete(ctx, ref, sdk.FileDeleteParams{})
	var apierr *sdk.Error
	if errors.As(err, &apierr) && apierr.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, p.userError(ctx, err)
	}
	return false, nil
}
