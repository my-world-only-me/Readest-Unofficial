package store

import (
	"context"
	"io"
	"strings"
	"testing"
)

// TestGetRangeZeroIsProbeNotDownload pins the semantics every backend must share.
//
// blobExists / ObjectExists answer "is this object there?" with GetRange(key,0,0).
// If a backend treated that as a whole-file read, every 404 check would transfer
// (and, with the spool cache, write) the entire object 鈥?and a probe that failed
// mid-download reported a present file as missing. That is exactly how downloads
// started returning 404 for files that were in the bucket.
func TestGetRangeZeroIsProbeNotDownload(t *testing.T) {
	fs, err := NewLocalDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := "u/Readest/Books/h/b.epub"
	body := strings.Repeat("x", 4096)
	if err := fs.Put(context.Background(), key, strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}

	rc, total, err := fs.GetRange(context.Background(), key, 0, 0)
	if err != nil {
		t.Fatalf("probe on a present object failed: %v", err)
	}
	defer rc.Close()
	if total != int64(len(body)) {
		t.Fatalf("probe reported size %d, want %d", total, len(body))
	}
	got, _ := io.ReadAll(rc)
	if len(got) != 0 {
		t.Fatalf("probe returned %d bytes, want 0", len(got))
	}
}

// TestGetRangeNegativeReadsToEnd: the negative length keeps meaning "through the
// end", which the 206 path relies on when a client asks for an open-ended range.
func TestGetRangeNegativeReadsToEnd(t *testing.T) {
	fs, err := NewLocalDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := "u/Readest/Books/h/b.epub"
	body := "0123456789"
	if err := fs.Put(context.Background(), key, strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	rc, total, err := fs.GetRange(context.Background(), key, 7, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "789" {
		t.Fatalf("got %q, want 789 (total=%d)", got, total)
	}
}
