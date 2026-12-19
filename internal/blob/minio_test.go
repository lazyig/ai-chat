package blob

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
)

// fakeS3 starts gofakes3 with the bucket and records request paths/headers.
type fakeS3 struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
}

func newFakeS3(t *testing.T, bucket string) *fakeS3 {
	t.Helper()
	be := s3mem.New()
	if bucket != "" {
		if err := be.CreateBucket(bucket); err != nil {
			t.Fatal(err)
		}
	}
	h := gofakes3.New(be).Server()
	f := &fakeS3{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.Clone(context.Background()))
		f.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func newStore(t *testing.T, url, bucket string) *MinIO {
	t.Helper()
	s, err := NewMinIO(Config{Endpoint: url, Bucket: bucket, AccessKey: "a", SecretKey: "b"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMinIOStore(t *testing.T) {
	ctx := context.Background()
	f := newFakeS3(t, "att")
	s := newStore(t, f.URL, "att")

	if ok, err := s.Exists(ctx); err != nil || !ok {
		t.Fatalf("exists: %v %v", ok, err)
	}
	data := bytes.Repeat([]byte("0123456789"), 100_000) // 1 MB
	if err := s.Put(ctx, "att/2026/10/x", bytes.NewReader(data), int64(len(data)), "image/png"); err != nil {
		t.Fatal(err)
	}
	// Single PUT, path-style, unsigned payload, no multipart.
	f.mu.Lock()
	var put *http.Request
	for _, r := range f.reqs {
		if r.Method == http.MethodPut {
			put = r
		}
		if r.URL.Query().Has("uploads") {
			t.Error("multipart upload used")
		}
	}
	f.mu.Unlock()
	if put == nil || put.URL.Path != "/att/att/2026/10/x" {
		t.Fatalf("PUT not path-style: %+v", put)
	}
	if strings.HasPrefix(put.Host, "att.") {
		t.Fatal("virtual-host addressing used")
	}
	if got := put.Header.Get("X-Amz-Content-Sha256"); got != "UNSIGNED-PAYLOAD" {
		t.Fatalf("payload hash header = %q", got)
	}

	st, err := s.Stat(ctx, "att/2026/10/x")
	if err != nil || st.Size != int64(len(data)) || st.ContentType != "image/png" {
		t.Fatalf("stat: %+v %v", st, err)
	}
	obj, err := s.Get(ctx, "att/2026/10/x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := obj.Seek(500_000, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	part := make([]byte, 10)
	if _, err := io.ReadFull(obj, part); err != nil || string(part) != "0123456789" {
		t.Fatalf("ranged read: %q %v", part, err)
	}
	obj.Close()

	var keys []string
	if err := s.List(ctx, "att/", func(o ObjectInfo) error { keys = append(keys, o.Key); return nil }); err != nil || len(keys) != 1 {
		t.Fatalf("list: %v %v", keys, err)
	}
	if err := s.Remove(ctx, "att/2026/10/x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(ctx, "att/2026/10/x"); err != nil {
		t.Fatalf("removing a missing key: %v", err)
	}
	if _, err := s.Get(ctx, "att/2026/10/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}
	if _, err := s.Stat(ctx, "att/2026/10/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat missing: %v", err)
	}
}

func TestMinIOMissingBucket(t *testing.T) {
	f := newFakeS3(t, "")
	s := newStore(t, f.URL, "nope")
	if ok, err := s.Exists(context.Background()); err != nil || ok {
		t.Fatalf("exists = %v, %v", ok, err)
	}
}

func TestNewMinIOValidation(t *testing.T) {
	for _, ep := range []string{"", "rustfs:9000", "ftp://x", "http://h:9000/path"} {
		if _, err := NewMinIO(Config{Endpoint: ep, Bucket: "b"}); err == nil {
			t.Errorf("%q accepted", ep)
		}
	}
	if _, err := NewMinIO(Config{Endpoint: "http://h:9000"}); err == nil {
		t.Error("empty bucket accepted")
	}
}
