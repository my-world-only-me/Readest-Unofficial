package store

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type S3Store struct {
	client *minio.Client
	bucket string
	// prefix is prepended to every key, so this service's objects live under one
	// directory instead of at the bucket root. A shared bucket (which is what a
	// provider-issued one usually is) would otherwise mix Readest's
	// "<user>/Readest/..." tree with whatever else the account stores there.
	prefix string
	// cache spools objects locally so ranged reads do not re-transfer the file.
	// Nil disables it.
	cache *rangeCache
}

// objectKey maps a logical key to the object name actually stored.
func (s *S3Store) objectKey(key string) string { return s.prefix + key }

// normalizeS3Prefix makes a configured prefix end with exactly one slash.
//
// "readest", "readest/" and "/readest" all mean the same directory; normalising
// here keeps every call site from having to think about it.
func normalizeS3Prefix(p string) string {
	p = strings.Trim(strings.TrimSpace(p), "/")
	if p == "" {
		return ""
	}
	return p + "/"
}

// logicalKey strips the prefix, so List reports the keys callers recognise.
func (s *S3Store) logicalKey(name string) string {
	return strings.TrimPrefix(name, s.prefix)
}

// userAgentTransport replaces the User-Agent after the SDK has set it.
//
// # WHY THIS EXISTS
//
// Some S3-compatible providers bind each credential to an APPLICATION TYPE and
// reject requests whose User-Agent is not the one that type expects. CSTCloud's
// Data Capsule is one: an AccessKey created as "Rclone" only works when the
// User-Agent is `rclone/vX.Y.Z`, and the same key with any other agent returns a
// bare 401 with an empty body.
//
// minio-go cannot be talked out of this: api.go:setUserAgent assigns
// `User-Agent` unconditionally on every request, and SetAppInfo only APPENDS to
// "MinIO (鈥? minio-go/vX". Wrapping the transport is the only way to send the
// exact string such a provider checks for.
type userAgentTransport struct {
	inner http.RoundTripper
	ua    string
}

func (t *userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.ua != "" {
		// Clone before mutating: RoundTrip must not modify the caller's request.
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", t.ua)
	}
	return t.inner.RoundTrip(req)
}

// isPathStyleEndpoint reports whether an endpoint is an IP address or localhost.
//
// Only used to decide whether S3_USE_PATH_STYLE can be honoured safely; forcing it
// is done explicitly through minio.Options.BucketLookup (see NewS3Store).
func isPathStyleEndpoint(endpoint string) bool {
	host := endpoint
	if u, err := url.Parse(endpoint); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(endpoint); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" || strings.HasPrefix(host, "127.") {
		return true
	}
	return net.ParseIP(host) != nil
}

func NewS3Store(b Backends) (*S3Store, error) {
	opts := &minio.Options{
		Creds:  credentials.NewStaticV4(b.S3AccessKey, b.S3SecretKey, ""),
		Region: b.S3Region,
		// S3_SECURE, not a constant. Every hosted S3 (and every MinIO behind TLS)
		// speaks HTTPS; hard-coding false made those endpoints unreachable with
		// no way to fix it from configuration.
		Secure: b.S3Secure,
	}
	// Path-style must be forced through the option, not inferred from the host.
	//
	// minio-go only auto-selects path-style for IP / localhost endpoints, but
	// providers like cstcloud require path-style on a real hostname
	// ("s3.cstcloud.cn/<bucket>/<key>"). The previous version refused that
	// combination outright, so such an endpoint could never be used.
	if b.S3UsePathStyle {
		opts.BucketLookup = minio.BucketLookupPath
	}
	if ua := strings.TrimSpace(b.S3UserAgent); ua != "" {
		// See userAgentTransport: some providers bind a credential to the client
		// application and reject anything else with an opaque 401.
		opts.Transport = &userAgentTransport{inner: http.DefaultTransport, ua: ua}
	}
	client, err := minio.New(b.S3Endpoint, opts)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	exists, err := client.BucketExists(ctx, b.S3Bucket)
	if err != nil {
		return nil, err
	}
	if !exists {
		// A managed bucket is owned by the provider and may not be creatable with
		// the granted key. Report that clearly instead of letting MakeBucket fail
		// with an opaque AccessDenied.
		if err := client.MakeBucket(ctx, b.S3Bucket, minio.MakeBucketOptions{}); err != nil {
			return nil, fmt.Errorf(
				"bucket %q does not exist and could not be created (%w); "+
					"create it in the provider console or check the key's permissions",
				b.S3Bucket, err)
		}
	}
	return &S3Store{
		client: client,
		bucket: b.S3Bucket,
		prefix: normalizeS3Prefix(b.S3Prefix),
		cache:  newRangeCache(b.S3CacheDir, b.S3CacheBytes),
	}, nil
}

func (s *S3Store) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	_, err := s.client.PutObject(ctx, s.bucket, s.objectKey(key), r, size, minio.PutObjectOptions{})
	return err
}

func (s *S3Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, s.objectKey(key), minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	// StatObject rather than obj.Stat(): the latter strips the Range header and
	// issues its own request, and doing that on a streamed object resets it. A
	// separate StatObject proves the object exists without touching this reader.
	if _, err := s.client.StatObject(ctx, s.bucket, s.objectKey(key), minio.StatObjectOptions{}); err != nil {
		_ = obj.Close()
		return nil, err
	}
	return obj, nil
}

// GetRange returns a reader for [offset, offset+length) of the object plus its
// total size. A non-positive length reads through the end of the object.
func (s *S3Store) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, int64, error) {
	st, err := s.client.StatObject(ctx, s.bucket, s.objectKey(key), minio.StatObjectOptions{})
	if err != nil {
		return nil, 0, err
	}
	total := st.Size
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	// Length semantics, which the interface defines and callers rely on:
	//   length <  0 → read through the end
	//   length == 0 → existence probe: report the size, return no bytes
	//   length >  0 → exactly that many bytes (clamped to the object)
	//
	// The probe case must not download anything. blobExists/ObjectExists use it to
	// answer "is this object there?", and turning that into a full transfer (or a
	// spool write) makes every 404 check cost a whole file.
	if length == 0 {
		return io.NopCloser(strings.NewReader("")), total, nil
	}
	if length < 0 || offset+length > total {
		length = total - offset
	}
	if length == 0 {
		return io.NopCloser(strings.NewReader("")), total, nil
	}
	opts := minio.GetObjectOptions{}
	if err := opts.SetRange(offset, offset+length-1); err != nil {
		return nil, 0, err
	}
	obj, err := s.client.GetObject(ctx, s.bucket, s.objectKey(key), opts)
	if err != nil {
		return nil, 0, err
	}
	// Detect a provider that ignored the Range header.
	//
	// A conforming server answers 206 with Content-Range. One that does not honour
	// range answers 200 and sends the WHOLE object, so a caller that trusts the
	// declared length reads the start of the file instead of the slice. That is
	// silent corruption, not an error anyone can see, and it breaks resumable
	// downloads. CSTCloud's Data Capsule behaves this way.
	//
	// Stat() issues the request and reports the size without consuming the body.
	// This object was created WITH a range set, so Stat's header-strip path (which
	// is what used to reset the stream) does not apply here.
	info, statErr := obj.Stat()
	if statErr != nil {
		_ = obj.Close()
		return nil, 0, statErr
	}
	// The response is the requested slice exactly when its size equals the range we
	// asked for. Comparing against `length` alone is wrong for a whole-file read:
	// there offset==0 and length==total, so an ignored Range (whole body) also
	// satisfies `info.Size <= length` and the cache was skipped entirely.
	wantLen := length
	if wantLen > total-offset {
		wantLen = total - offset
	}
	if offset == 0 && wantLen == total {
		// Whole object requested: whether the server honoured Range is irrelevant,
		// the bytes are the same. Still spool it so later ranged reads hit local
		// disk instead of re-transferring from the provider.
		_ = obj.Close()
		if s.cache != nil {
			rc, err := s.cache.open(ctx, s.objectKey(key), 0, 0, s.fetchWhole(key))
			if err != nil {
				return nil, 0, err
			}
			return rc, total, nil
		}
		whole, err := s.client.GetObject(ctx, s.bucket, s.objectKey(key), minio.GetObjectOptions{})
		if err != nil {
			return nil, 0, err
		}
		return whole, total, nil
	}
	if info.Size == wantLen {
		// Range honoured: the body is already the requested slice.
		return obj, total, nil
	}

	// Range ignored by the provider.
	//
	// Reading from 0 and discarding the prefix locally makes range access O(n²):
	// asking for the tail of a file transfers the whole file first. On this
	// deployment that measured 3.9 s for 1 MB and 21.7 s for a 5 MB book, with
	// later ranges getting steadily worse — which is what a client reports as
	// "download stalls, then the progress jumps backwards".
	//
	// The spool cache makes it linear: the object is written to disk once and every
	// later range is served from there.
	_ = obj.Close()
	if s.cache != nil {
		rc, err := s.cache.open(ctx, s.objectKey(key), offset, length, s.fetchWhole(key))
		if err != nil {
			return nil, 0, err
		}
		return rc, total, nil
	}
	// No cache configured: fall back to skipping, which is correct but slow.
	whole, err := s.client.GetObject(ctx, s.bucket, s.objectKey(key), minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, err
	}
	if offset > 0 {
		if _, err := io.CopyN(io.Discard, whole, offset); err != nil {
			_ = whole.Close()
			return nil, 0, fmt.Errorf("skip %d bytes: %w", offset, err)
		}
	}
	return &boundedReadCloser{Reader: io.LimitReader(whole, length), closer: whole}, total, nil
}

// fetchWhole streams the entire object into w. Used by the spool cache.
func (s *S3Store) fetchWhole(key string) func(context.Context, io.Writer) error {
	return func(ctx context.Context, w io.Writer) error {
		src, err := s.client.GetObject(ctx, s.bucket, s.objectKey(key), minio.GetObjectOptions{})
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(w, src)
		return err
	}
}

// boundedReadCloser closes the underlying object after a bounded read.
type boundedReadCloser struct {
	io.Reader
	closer io.Closer
}

func (b *boundedReadCloser) Close() error { return b.closer.Close() }

func (s *S3Store) Delete(ctx context.Context, key string) error {
	return s.client.RemoveObject(ctx, s.bucket, s.objectKey(key), minio.RemoveObjectOptions{})
}

func (s *S3Store) UploadURL(key string) string {
	// Real presigned PUT URL; callers use it directly. We return a marker and
	// the actual presign is performed lazily by the storage handler if needed.
	return "/api/storage/blob/" + key
}

func (s *S3Store) DownloadURL(key string) string {
	return "/api/storage/blob/" + key
}

func (s *S3Store) List(prefix string) ([]FileMeta, error) {
	ctx := context.Background()
	var out []FileMeta
	// List inside the service prefix, and report keys WITHOUT it: callers work in
	// logical keys ("<user>/Readest/...") and would not recognise the physical
	// path.
	opts := minio.ListObjectsOptions{Prefix: s.prefix + prefix, Recursive: true}
	for obj := range s.client.ListObjects(ctx, s.bucket, opts) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		if strings.HasSuffix(obj.Key, "/") {
			continue
		}
		var updated string
		if !obj.LastModified.IsZero() {
			updated = obj.LastModified.UTC().Format("2006-01-02T15:04:05Z")
		}
		out = append(out, FileMeta{
			Key:       s.logicalKey(obj.Key),
			Size:      obj.Size,
			UpdatedAt: updated,
		})
	}
	return out, nil
}
