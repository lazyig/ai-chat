package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ai-chat/internal/provider"
)

const (
	fileTTL         = 30 * 24 * time.Hour
	fileRenewBefore = 24 * time.Hour
	maxFileMetadata = 64 << 10
)

var (
	fileIDPattern          = regexp.MustCompile(`^file[-_][A-Za-z0-9_-]{1,200}$`)
	containerIDPattern     = regexp.MustCompile(`^(cntr_|container_)[A-Za-z0-9_-]{1,200}$`)
	containerFileIDPattern = regexp.MustCompile(`^cfile_[A-Za-z0-9_-]{1,200}$`)
)

// upload streams an attachment into the Files API, scoped to the current
// API key. Expiration also limits the lifetime of copies left behind by a
// failed upload or an unavailable key.
func (p *Provider) upload(ctx context.Context, files provider.FileSource, a provider.Attachment) (string, error) {
	acct := provider.Account(p.apiKey)
	if ref, exp := files.Ref(a.ID, provider.FileTargetOpenAI, acct); fileIDPattern.MatchString(ref) && time.Until(exp) > fileRenewBefore {
		return ref, nil
	}

	body, err := files.Open(ctx, a.ID)
	if err != nil {
		return "", provider.NewError(provider.KindAttachment, p.Name(), 0, "attachment could not be read")
	}
	defer body.Close()

	purpose := "user_data"
	if a.Kind == provider.AttachImage {
		purpose = "vision"
	}
	// Construct the multipart stream without buffering the file in memory.
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	done := make(chan error, 1)
	go func() {
		err := writeUpload(ctx, mw, a, purpose, body)
		if err == nil {
			err = mw.Close()
		}
		pw.CloseWithError(err)
		done <- err
	}()
	resp, err := p.request(ctx, http.MethodPost, "files", pr, mw.FormDataContentType())
	// Close both the pipe and the source to unblock the writer if the
	// upstream rejected the request before consuming it.
	pr.Close()
	body.Close()
	writeErr := <-done
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var meta struct {
		ID        string `json:"id"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxFileMetadata)).Decode(&meta); err != nil || !fileIDPattern.MatchString(meta.ID) {
		return "", provider.NewError(provider.KindAttachment, "OpenAI", 0, "invalid file upload response")
	}
	remove := func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = p.DeleteFile(dctx, meta.ID, acct)
	}
	if writeErr != nil {
		remove()
		return "", provider.NewError(provider.KindAttachment, "OpenAI", 0, "file upload was interrupted")
	}
	expires := time.Now().Add(fileTTL)
	if meta.ExpiresAt > 0 {
		expires = time.Unix(meta.ExpiresAt, 0)
	}
	if err := files.PublishRef(ctx, a.ID, provider.FileTargetOpenAI, acct, meta.ID, "", expires); err != nil {
		remove()
		return "", provider.NewError(provider.KindAttachment, "OpenAI", 0, "the attachment is no longer available")
	}
	return meta.ID, nil
}

func writeUpload(ctx context.Context, mw *multipart.Writer, a provider.Attachment, purpose string, body io.Reader) error {
	if err := mw.WriteField("purpose", purpose); err != nil {
		return err
	}
	if err := mw.WriteField("expires_after[anchor]", "created_at"); err != nil {
		return err
	}
	if err := mw.WriteField("expires_after[seconds]", strconv.FormatInt(int64(fileTTL/time.Second), 10)); err != nil {
		return err
	}

	name := path.Base(strings.ReplaceAll(a.Name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	headers := textproto.MIMEHeader{}
	headers.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": name}))
	mt, _, err := mime.ParseMediaType(a.MIME)
	if err != nil || mt == "" {
		mt = "application/octet-stream"
	}
	headers.Set("Content-Type", mt)
	part, err := mw.CreatePart(headers)
	if err != nil {
		return err
	}
	n, err := io.Copy(part, provider.ActivityReader(ctx, io.LimitReader(body, a.Size+1)))
	if err != nil {
		return err
	}
	if n != a.Size {
		return fmt.Errorf("attachment size changed during upload")
	}
	return nil
}

// DeleteFile is used by the existing attachment deletion worker. Never use
// the current key to delete a file created by a different account.
func (p *Provider) DeleteFile(ctx context.Context, ref, account string) (bool, error) {
	if account != provider.Account(p.apiKey) {
		return true, nil
	}
	if !fileIDPattern.MatchString(ref) {
		return false, provider.NewError(provider.KindAttachment, "OpenAI", 0, "invalid file reference")
	}
	resp, err := p.request(ctx, http.MethodDelete, "files/"+ref, nil, "")
	if provider.StatusOf(err) == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	return false, nil
}

// containerFileRef is a local opaque reference to a Code Interpreter file.
// These files expire with their container, so callers must leave the
// GeneratedFile.Account empty (only the downloaded local copy is owned).
func containerFileRef(containerID, fileID string) string {
	return containerID + ":" + fileID
}

// FetchFile downloads a generated file via the container Files API. The
// reference must contain OpenAI identifiers, not a path or URL supplied by
// the model. Use the metadata size when available, otherwise the HTTP length.
func (p *Provider) FetchFile(ctx context.Context, ref string) (io.ReadCloser, provider.FileMetadata, error) {
	container, file, ok := strings.Cut(ref, ":")
	if !ok || !containerIDPattern.MatchString(container) || !containerFileIDPattern.MatchString(file) {
		return nil, provider.FileMetadata{}, provider.NewError(provider.KindAttachment, "OpenAI", 0, "invalid container file reference")
	}
	endpoint := "containers/" + container + "/files/" + file
	resp, err := p.request(ctx, http.MethodGet, endpoint, nil, "")
	if err != nil {
		return nil, provider.FileMetadata{}, err
	}
	var meta struct {
		ID          string `json:"id"`
		ContainerID string `json:"container_id"`
		Bytes       *int64 `json:"bytes"`
		Path        string `json:"path"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, maxFileMetadata)).Decode(&meta)
	resp.Body.Close()
	if err != nil || meta.ID != file || meta.ContainerID != container || (meta.Bytes != nil && *meta.Bytes < 0) {
		return nil, provider.FileMetadata{}, provider.NewError(provider.KindAttachment, "OpenAI", 0, "invalid container file metadata")
	}
	content, err := p.request(ctx, http.MethodGet, endpoint+"/content", nil, "")
	if err != nil {
		return nil, provider.FileMetadata{}, err
	}
	size := content.ContentLength
	if meta.Bytes != nil {
		if size >= 0 && size != *meta.Bytes {
			content.Body.Close()
			return nil, provider.FileMetadata{}, provider.NewError(provider.KindAttachment, "OpenAI", 0, "container file size mismatch")
		}
		size = *meta.Bytes
	}
	if size < 0 {
		content.Body.Close()
		return nil, provider.FileMetadata{}, provider.NewError(provider.KindAttachment, "OpenAI", 0, "container file size is unknown")
	}
	name := path.Base(meta.Path)
	return content.Body, provider.FileMetadata{Size: size, Name: name, MIME: content.Header.Get("Content-Type"), Path: meta.Path}, nil
}

var (
	_ provider.FileDeleter = (*Provider)(nil)
	_ provider.FileFetcher = (*Provider)(nil)
)
