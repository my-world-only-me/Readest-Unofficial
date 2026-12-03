package store

import (
	"context"
	"fmt"
	"io"
	"strings"
)

type FileStore interface {
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// GetRange returns a reader for the byte range [offset, offset+length) of
	// the object plus its total size.
	//
	// Length semantics — every backend must agree, and every caller must pass one
	// of these three forms:
	//
	//	length  < 0  read through the end of the object
	//	length == 0  EXISTENCE PROBE: a reader that yields no bytes
	//	length  > 0  exactly that many bytes, clamped to the object
	//
	// The probe form must never transfer or spool the object: blobExists and
	// ObjectExists use it on every download request to choose 404 versus 200, so
	// doing real work there turns a yes/no question into a whole-file read.
	//
	// NOTE for callers: a whole-file read is `GetRange(ctx, key, 0, -1)`, NOT
	// length 0. Zero means "I am asking whether this object exists".
	//
	// The reader is positioned at `offset`; the caller limits the read to
	// `length` bytes. Returning the underlying file (instead of a buffered
	// wrapper) lets net/http serve the range with sendfile(2).
	GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, int64, error)
	Delete(ctx context.Context, key string) error
	// UploadURL returns a URL the client can PUT directly (for S3). For local, returns a local blob route.
	UploadURL(key string) string
	// DownloadURL returns a URL the client can GET directly.
	DownloadURL(key string) string
	List(prefix string) ([]FileMeta, error)
}

// NewFileStore constructs the configured file backend.
func NewFileStore(b Backends) (FileStore, error) {
	switch b.StorageKind {
	case "s3":
		// Validate before connecting. A missing bucket or credential otherwise
		// surfaces as an opaque SDK error ("InvalidAccessKeyId") that gives an
		// operator nothing to act on, and the deployment looks like it started.
		if err := validateS3Backends(b); err != nil {
			return nil, err
		}
		return NewS3Store(b)
	case "local", "":
		return NewLocalDiskStore(b.LocalRoot)
	default:
		return nil, fmt.Errorf("unknown STORAGE_KIND=%q (want \"local\" or \"s3\")", b.StorageKind)
	}
}

// validateS3Backends reports every missing S3 setting at once.
//
// All at once rather than the first one: an operator fixing a compose file should
// not have to restart once per missing variable.
func validateS3Backends(b Backends) error {
	var missing []string
	for _, f := range []struct {
		name  string
		value string
	}{
		{"S3_ENDPOINT", b.S3Endpoint},
		{"S3_BUCKET", b.S3Bucket},
		{"S3_ACCESS_KEY", b.S3AccessKey},
		{"S3_SECRET_KEY", b.S3SecretKey},
	} {
		if strings.TrimSpace(f.value) == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("STORAGE_KIND=s3 requires %s", strings.Join(missing, ", "))
	}
	if strings.Contains(b.S3Endpoint, "://") {
		// minio-go wants "host:port"; a scheme makes it fail with a confusing DNS
		// error on a name like "http". The scheme is chosen by S3_SECURE instead.
		return fmt.Errorf("S3_ENDPOINT must be host:port without a scheme, got %q "+
			"(use S3_SECURE to choose https)", b.S3Endpoint)
	}
	return nil
}
