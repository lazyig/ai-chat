package openai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

func TestFileUploadCache(t *testing.T) {
	ctx := context.Background()
	files := providertest.NewFiles()
	a := files.Add("audio", "record.mp3", "audio/mpeg", []byte("test media"))
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		num := posts.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/files" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected upload route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if got := r.FormValue("purpose"); got != "user_data" {
			t.Errorf("purpose = %s", got)
		}
		if r.FormValue("expires_after[anchor]") != "created_at" || r.FormValue("expires_after[seconds]") != "2592000" {
			t.Errorf("missing expiration policy")
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		b, err := io.ReadAll(file)
		if err != nil || string(b) != "test media" || hdr.Filename != "record.mp3" || hdr.Header.Get("Content-Type") != "audio/mpeg" {
			t.Errorf("file = %q, %v, %v", b, hdr, err)
		}
		fmt.Fprintf(w, `{"id":"file-new%d","expires_at":%d}`, num, time.Now().Add(fileTTL).Unix())
	}))
	defer server.Close()
	p := New(Options{APIKey: "test-key", BaseURL: server.URL})

	files.SetRef(a.ID, provider.FileTargetOpenAI, provider.Account("other-account"), "file-other", "", time.Now().Add(fileTTL))
	for i := 0; i < 2; i++ {
		ref, err := p.upload(ctx, files, a)
		if err != nil || ref != "file-new1" {
			t.Fatalf("upload = %q, %v", ref, err)
		}
	}
	if posts.Load() != 1 {
		t.Fatalf("expected cache reuse, %d requests", posts.Load())
	}
	files.SetRef(a.ID, provider.FileTargetOpenAI, provider.Account("test-key"), "file-expiring", "", time.Now().Add(time.Minute))
	if ref, err := p.upload(ctx, files, a); err != nil || ref != "file-new2" {
		t.Fatalf("renewal = %q, %v", ref, err)
	}
}

type rejectedFileSource struct{ *providertest.Files }

func (f rejectedFileSource) PublishRef(context.Context, string, string, string, string, string, time.Time) error {
	return errors.New("attachment gone")
}

func TestUploadCleanupAndDelete(t *testing.T) {
	var deletes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/files" {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
			}
			if r.FormValue("purpose") != "vision" {
				t.Error("image upload did not use vision purpose")
			}
			fmt.Fprint(w, `{"id":"file-orphan"}`)
		} else if r.Method == http.MethodDelete && r.URL.Path == "/files/file-orphan" {
			deletes.Add(1)
			w.WriteHeader(http.StatusNotFound) // idempotent
		} else {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	p := New(Options{APIKey: "test-key", BaseURL: server.URL})
	files := providertest.NewFiles()
	a := files.Add("image", "image.png", "image/png", []byte("image data"))
	if _, err := p.upload(context.Background(), rejectedFileSource{files}, a); provider.KindOf(err) != provider.KindAttachment {
		t.Fatalf("upload error = %v", err)
	}
	if skipped, err := p.DeleteFile(context.Background(), "file-orphan", provider.Account("other-key")); !skipped || err != nil || deletes.Load() != 1 {
		t.Fatalf("different key delete: skipped=%v err=%v deletes=%d", skipped, err, deletes.Load())
	}
	if skipped, err := p.DeleteFile(context.Background(), "file-orphan", provider.Account("test-key")); skipped || err != nil || deletes.Load() != 2 {
		t.Fatalf("idempotent delete: skipped=%v err=%v deletes=%d", skipped, err, deletes.Load())
	}
}

func TestContainerFile(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/containers/cntr_123/files/cfile_abc":
			fmt.Fprint(w, `{"id":"cfile_abc","container_id":"cntr_123","bytes":5,"path":"/mnt/data/report.csv"}`)
		case "/containers/cntr_123/files/cfile_abc/content":
			w.Header().Set("Content-Type", "text/csv")
			fmt.Fprint(w, "a,b\n1")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	p := New(Options{APIKey: "test-key", BaseURL: server.URL})
	body, meta, err := p.FetchFile(context.Background(), containerFileRef("cntr_123", "cfile_abc"))
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	b, err := io.ReadAll(body)
	if err != nil || meta.Size != 5 || meta.Name != "report.csv" || meta.MIME != "text/csv" || meta.Path != "/mnt/data/report.csv" || string(b) != "a,b\n1" {
		t.Fatalf("file = %q, %d, %q, %q, %v", b, meta.Size, meta.Name, meta.MIME, err)
	}
	for _, ref := range []string{"https://other.test/files", "cntr_123:../cfile", "cntr_123:cfile_x?secret=example"} {
		if _, _, err := p.FetchFile(context.Background(), ref); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("invalid reference error = %v", err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("malformed reference reached upstream: %d calls", calls.Load())
	}
}

func TestContainerFileSize(t *testing.T) {
	const payload = "a,b\n1"
	const endpoint = "/containers/cntr_123/files/cfile_abc"
	for _, tc := range []struct {
		name, metadataBytes, wantError string
		chunked                        bool
	}{
		{name: "null", metadataBytes: `,"bytes":null`},
		{name: "missing"},
		{name: "mismatch", metadataBytes: `,"bytes":0`, wantError: "container file size mismatch"},
		{name: "negative", metadataBytes: `,"bytes":-1`, wantError: "invalid container file metadata"},
		{name: "unknown", metadataBytes: `,"bytes":null`, chunked: true, wantError: "container file size is unknown"},
		{name: "metadata only", metadataBytes: `,"bytes":5`, chunked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case endpoint:
					fmt.Fprintf(w, `{"id":"cfile_abc","container_id":"cntr_123"%s}`, tc.metadataBytes)
				case endpoint + "/content":
					if tc.chunked {
						w.(http.Flusher).Flush()
					} else {
						w.Header().Set("Content-Length", "5")
					}
					fmt.Fprint(w, payload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			p := New(Options{APIKey: "test-key", BaseURL: server.URL})
			body, meta, err := p.FetchFile(context.Background(), "cntr_123:cfile_abc")
			if body != nil {
				defer body.Close()
			}
			if tc.wantError != "" {
				var upstream *provider.Error
				if body != nil || !errors.As(err, &upstream) || upstream.Detail != tc.wantError {
					t.Fatalf("body = %v, error = %v, want %q", body, err, tc.wantError)
				}
				return
			}
			if err != nil || body == nil {
				t.Fatalf("fetch: body = %v, error = %v", body, err)
			}
			got, err := io.ReadAll(body)
			if err != nil || string(got) != payload || meta.Size != int64(len(payload)) {
				t.Fatalf("file = %q, size = %d, error = %v", got, meta.Size, err)
			}
		})
	}
}
