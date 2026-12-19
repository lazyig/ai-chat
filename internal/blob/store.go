// Package blob stores attachment objects in an S3-compatible bucket
// (MinIO, RustFS, Garage, AWS S3, ...; gofakes3 in tests). All transfers
// stream: uploads are single PUTs of a known length (no multipart, no
// payload hashing), so memory use does not grow with the object size.
package blob

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrNotFound is returned when an object does not exist.
var ErrNotFound = errors.New("object not found")

// ObjectInfo describes a stored object.
type ObjectInfo struct {
	Key          string
	Size         int64
	ContentType  string
	LastModified time.Time
}

// Object is an open object: reads stream from the store, Seek issues ranged
// requests (so http.ServeContent can serve Range requests from it).
type Object interface {
	io.ReadSeekCloser
	Info() ObjectInfo
}

// Store is the object storage the app needs.
type Store interface {
	// Put uploads exactly size bytes from r as key (single request).
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	// Get opens key (ErrNotFound if it does not exist).
	Get(ctx context.Context, key string) (Object, error)
	// Stat describes key (ErrNotFound if it does not exist).
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	// Remove deletes key; a missing key is not an error.
	Remove(ctx context.Context, key string) error
	// List calls fn for every object under prefix.
	List(ctx context.Context, prefix string, fn func(ObjectInfo) error) error
	// Exists reports whether the bucket exists (HEAD; never creates it).
	Exists(ctx context.Context) (bool, error)
}
