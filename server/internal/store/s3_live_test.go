package store

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// Live S3 test.
//
// This is the only test that proves the S3 backend actually works: it is skipped
// unless a MinIO/S3 endpoint is provided, because the default build has no bucket.
// Until this existed, `STORAGE_KIND=s3` was a promise nobody had verified.
//
//	go test ./internal/store/ -run TestS3Live -v
//
// with S3_TEST_ENDPOINT / S3_TEST_BUCKET / S3_TEST_ACCESS_KEY / S3_TEST_SECRET_KEY
// set (see the deployment notes). The test creates its own bucket and cleans up.

func liveS3Config(t *testing.T) Backends {
	t.Helper()
	endpoint := os.Getenv("S3_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("S3_TEST_ENDPOINT not set; skipping live S3 test")
	}
	return Backends{
		StorageKind:    "s3",
		S3Endpoint:     endpoint,
		S3Bucket:       envOr("S3_TEST_BUCKET", "readest-test"),
		S3AccessKey:    envOr("S3_TEST_ACCESS_KEY", "testkey"),
		S3SecretKey:    envOr("S3_TEST_SECRET_KEY", "testsecret123"),
		S3Region:       envOr("S3_TEST_REGION", "us-east-1"),
		S3UsePathStyle: true,
		S3Secure:       envOr("S3_TEST_SECURE", "false") == "true",
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// TestS3LiveRoundTrip exercises every FileStore method against a real server.
func TestS3LiveRoundTrip(t *testing.T) {
	b := liveS3Config(t)
	s, err := NewS3Store(b)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	ctx := context.Background()
	key := "u_test/Readest/Books/h1/book.epub"
	body := []byte("hello from the s3 backend")

	// Put
	if err := s.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("Put: %v", err)
	}
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })

	// Get
	rc, err := s.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, body) {
		t.Fatalf("Get returned %q, want %q", got, body)
	}

	// GetRange: the middle slice, which is what a browser's Range request does.
	rc2, total, err := s.GetRange(ctx, key, 6, 4)
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	part, _ := io.ReadAll(rc2)
	rc2.Close()
	if total != int64(len(body)) {
		t.Fatalf("GetRange reported total %d, want %d", total, len(body))
	}
	if string(part) != string(body[6:10]) {
		t.Fatalf("GetRange returned %q, want %q", part, body[6:10])
	}

	// GetRange with length 0 is the existence probe the storage handler uses.
	rc3, _, err := s.GetRange(ctx, key, 0, 0)
	if err != nil {
		t.Fatalf("existence probe: %v", err)
	}
	rc3.Close()

	// List
	files, err := s.List("u_test/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	found := false
	for _, f := range files {
		if f.Key == key {
			found = true
			if f.Size != int64(len(body)) {
				t.Fatalf("List reported size %d, want %d", f.Size, len(body))
			}
		}
	}
	if !found {
		t.Fatalf("List did not include %q (got %d files)", key, len(files))
	}

	// Delete, then the object must be gone.
	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := s.GetRange(ctx, key, 0, 0); err == nil {
		t.Fatal("the object still exists after Delete")
	}
}

// TestS3LiveMissingObject: a read of something absent must be an error, not empty
// bytes 閳?the storage handler turns that error into a 404.
func TestS3LiveMissingObject(t *testing.T) {
	b := liveS3Config(t)
	s, err := NewS3Store(b)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, _, err := s.GetRange(context.Background(), "u_test/nope/missing.epub", 0, 0); err == nil {
		t.Fatal("a missing object was reported as present")
	}
}

// TestS3LiveLargeObject streams something bigger than one part, which is where a
// naive Put would silently truncate.
func TestS3LiveLargeObject(t *testing.T) {
	b := liveS3Config(t)
	s, err := NewS3Store(b)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	ctx := context.Background()
	key := "u_test/large.bin"
	const size = 6 << 20 // 6 MiB, above minio-go's default part size
	big := bytes.Repeat([]byte("x"), size)
	if err := s.Put(ctx, key, bytes.NewReader(big), size); err != nil {
		t.Fatalf("Put: %v", err)
	}
	t.Cleanup(func() { _ = s.Delete(context.Background(), key) })

	rc, total, err := s.GetRange(ctx, key, 0, -1)
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	rc.Close()
	if total != size {
		t.Fatalf("stored %d bytes, want %d", total, size)
	}
	_ = time.Now
	_ = strings.TrimSpace
}
