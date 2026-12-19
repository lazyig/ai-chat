package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Config locates the bucket.
type Config struct {
	Endpoint  string // http(s)://host:port
	Bucket    string
	Region    string // signing region (default us-east-1)
	AccessKey string
	SecretKey string
	// Transport overrides the HTTP transport (tests).
	Transport http.RoundTripper
}

// MinIO implements Store with minio-go: path-style addressing (rustfs
// rejects virtual-host requests), single-PUT uploads without multipart and
// with UNSIGNED-PAYLOAD (no SHA-256 pass over the body).
type MinIO struct {
	client *minio.Client
	bucket string
}

// NewMinIO creates the client. It does no network I/O.
func NewMinIO(c Config) (*MinIO, error) {
	u, err := url.Parse(strings.TrimSpace(c.Endpoint))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("S3_ENDPOINT must be http(s)://host[:port]")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("S3_ENDPOINT must not have a path")
	}
	if c.Bucket == "" {
		return nil, errors.New("S3_BUCKET is empty")
	}
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	cl, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(c.AccessKey, c.SecretKey, ""),
		Secure:       u.Scheme == "https",
		Region:       region,
		BucketLookup: minio.BucketLookupPath,
		Transport:    c.Transport,
	})
	if err != nil {
		return nil, fmt.Errorf("s3 client: %w", err)
	}
	return &MinIO{client: cl, bucket: c.Bucket}, nil
}

func isNotFound(err error) bool {
	switch minio.ToErrorResponse(err).Code {
	case "NoSuchKey", "NotFound", "NoSuchObject":
		return true
	}
	return minio.ToErrorResponse(err).StatusCode == http.StatusNotFound
}

func (m *MinIO) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := m.client.PutObject(ctx, m.bucket, key, r, size, minio.PutObjectOptions{
		ContentType:          contentType,
		DisableMultipart:     true,
		DisableContentSha256: true,
	})
	return err
}

func (m *MinIO) Get(ctx context.Context, key string) (Object, error) {
	o, err := m.client.GetObject(ctx, m.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	st, err := o.Stat()
	if err != nil {
		o.Close()
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &minioObject{Object: o, info: info(st)}, nil
}

type minioObject struct {
	*minio.Object
	info ObjectInfo
}

func (o *minioObject) Info() ObjectInfo { return o.info }

func info(st minio.ObjectInfo) ObjectInfo {
	return ObjectInfo{Key: st.Key, Size: st.Size, ContentType: st.ContentType, LastModified: st.LastModified}
}

func (m *MinIO) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	st, err := m.client.StatObject(ctx, m.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if isNotFound(err) {
			return ObjectInfo{}, ErrNotFound
		}
		return ObjectInfo{}, err
	}
	return info(st), nil
}

func (m *MinIO) Remove(ctx context.Context, key string) error {
	err := m.client.RemoveObject(ctx, m.bucket, key, minio.RemoveObjectOptions{})
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}

func (m *MinIO) List(ctx context.Context, prefix string, fn func(ObjectInfo) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops the listing goroutine on an early return
	for o := range m.client.ListObjects(ctx, m.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return o.Err
		}
		if err := fn(info(o)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (m *MinIO) Exists(ctx context.Context) (bool, error) {
	return m.client.BucketExists(ctx, m.bucket)
}

var _ Store = (*MinIO)(nil)
