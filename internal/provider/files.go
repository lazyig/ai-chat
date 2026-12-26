package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"time"
)

// Provider file cache targets (FileSource.Ref / PublishRef).
const (
	FileTargetAnthropic = "anthropic"
	FileTargetGemini    = "gemini"
	FileTargetOpenAI    = "openai"
)

// FileSource gives adapters access to attachment bytes and the provider
// file cache. The API layer implements it; adapters know neither S3 nor
// the database.
type FileSource interface {
	// Open streams the attachment's bytes.
	Open(ctx context.Context, id string) (io.ReadCloser, error)
	// Ref returns the cached provider reference (Anthropic file id, Gemini
	// file URI) for provider/account, or "" if none.
	Ref(id, provider, account string) (ref string, expires time.Time)
	// PublishRef records a new reference (name: Gemini files/... name); the
	// previous one is queued for deletion.
	PublishRef(ctx context.Context, id, provider, account, ref, name string, expires time.Time) error
	// Acquire reserves bytes of the process-wide big-buffer budget before a
	// large buffer is built; call release when it is gone.
	Acquire(ctx context.Context, bytes int64) (release func(), err error)
}

// Account fingerprints an API key for the provider file cache: the first 8
// bytes of its SHA-256 (hex). It cannot be reversed, and a key change
// invalidates cached file references.
func Account(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// FileDeleter is implemented by providers that host uploaded files
// (deletion worker). skipped reports that account is not this provider's
// current key (the file cannot be deleted with it). A missing file is not
// an error.
type FileDeleter interface {
	DeleteFile(ctx context.Context, ref, account string) (skipped bool, err error)
}

// GeneratedFile is a file produced by server-side code execution: either
// in memory (Data) or a file in the provider's file store to download
// (ProviderFile; see FileFetcher).
type GeneratedFile struct {
	Name, MIME   string
	Data         []byte
	ProviderFile string
	// Account is the API key fingerprint owning ProviderFile (its copy is
	// deleted once nothing re-sends it).
	Account string
}

// FileMetadata describes a downloaded generated file. Path is the original
// provider sandbox path when available, distinct from the display name.
type FileMetadata struct {
	Size             int64
	Name, MIME, Path string
}

// FileFetcher streams a generated file from a provider's file store.
type FileFetcher interface {
	FetchFile(ctx context.Context, fileID string) (io.ReadCloser, FileMetadata, error)
}
