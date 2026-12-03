package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"
)

// TestRangeCacheFetchesOnce: the whole point is that a provider which ignores
// Range costs one transfer per object, not one per ranged request.
//
// CSTCloud answers 200 with the whole body regardless of `Range`, so without a
// spool every read of a later slice re-transfers everything before it: asking for
// the tail of a 5 MB book first moves the whole 5 MB. That is what a client
// reports as "download stalls, then progress jumps backwards".
func TestRangeCacheFetchesOnce(t *testing.T) {
	dir := t.TempDir()
	c := newRangeCache(dir, 64<<20)

	body := []byte("0123456789abcdef")
	var fetches int64
	fetch := func(ctx context.Context, w io.Writer) error {
		atomic.AddInt64(&fetches, 1)
		_, err := w.Write(body)
		return err
	}

	read := func(off, n int64) string {
		rc, err := c.open(context.Background(), "k1", off, n, fetch)
		if err != nil {
			t.Fatalf("open(%d,%d): %v", off, n, err)
		}
		defer rc.Close()
		got, _ := io.ReadAll(rc)
		return string(got)
	}

	if got := read(0, 5); got != "01234" {
		t.Fatalf("first read = %q", got)
	}
	if got := read(6, 3); got != "678" {
		t.Fatalf("second read = %q, want 678", got)
	}
	if got := read(10, 6); got != "abcdef" {
		t.Fatalf("third read = %q, want abcdef", got)
	}
	// Three ranged reads, one transfer.
	if fetches != 1 {
		t.Fatalf("fetched %d times, want 1 (the cache must serve later ranges)", fetches)
	}
}

// TestRangeCacheBoundsRead: a bounded read must not run past the requested length,
// or the caller writes more bytes than it promised in Content-Length.
func TestRangeCacheBoundsRead(t *testing.T) {
	c := newRangeCache(t.TempDir(), 64<<20)
	body := bytes.Repeat([]byte("x"), 1000)
	fetch := func(ctx context.Context, w io.Writer) error {
		_, err := w.Write(body)
		return err
	}
	rc, err := c.open(context.Background(), "k2", 100, 50, fetch)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if len(got) != 50 {
		t.Fatalf("read %d bytes, want 50", len(got))
	}
}

// TestRangeCacheOpenEndedRead: length<=0 means "through the end".
func TestRangeCacheOpenEndedRead(t *testing.T) {
	c := newRangeCache(t.TempDir(), 64<<20)
	body := []byte("0123456789")
	fetch := func(ctx context.Context, w io.Writer) error {
		_, err := w.Write(body)
		return err
	}
	rc, err := c.open(context.Background(), "k3", 7, 0, fetch)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "789" {
		t.Fatalf("got %q, want 789", got)
	}
}

// TestRangeCacheFetchErrorIsReturned: a failed fetch must surface, not look like an
// empty file, or a download silently becomes a corrupt zero-byte result.
func TestRangeCacheFetchErrorIsReturned(t *testing.T) {
	c := newRangeCache(t.TempDir(), 64<<20)
	wantErr := errors.New("upstream exploded")
	fetch := func(ctx context.Context, w io.Writer) error { return wantErr }

	_, err := c.open(context.Background(), "k4", 0, 10, fetch)
	if err == nil {
		t.Fatal("a failed fetch was reported as success")
	}
	// And the entry must not be cached, or every later read repeats the failure.
	c.mu.Lock()
	_, still := c.using["k4"]
	c.mu.Unlock()
	if still {
		t.Fatal("a failed fetch stayed in the cache map")
	}
}

// TestRangeCacheEvictsByOldest: the spool is a cache, so it must stay bounded.
func TestRangeCacheEvictsByOldest(t *testing.T) {
	c := newRangeCache(t.TempDir(), 2048) // room for two 1 KiB objects
	mk := func(size int) func(context.Context, io.Writer) error {
		return func(ctx context.Context, w io.Writer) error {
			_, err := w.Write(bytes.Repeat([]byte("z"), size))
			return err
		}
	}
	for _, k := range []string{"a", "b", "c"} {
		rc, err := c.open(context.Background(), k, 0, 0, mk(1024))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, rc)
		rc.Close()
	}
	// Three 1 KiB objects in a 2 KiB cache: at least one must have been evicted.
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 2 {
		t.Fatalf("cache holds %d files after writing 3 of 1 KiB into 2 KiB, expected eviction", len(entries))
	}
}
