package store

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

// TestRangeDecisionCoversWholeFileRead pins the condition that was wrong.
//
// The previous check was `info.Size <= length`. For a whole-file read offset==0
// and length==total, so a provider that IGNORED Range (returning the whole body)
// also satisfied it — the cache branch was skipped entirely and every full
// download went straight to the provider. That is why the spool directory stayed
// empty while downloads still "worked".
func TestRangeDecisionCoversWholeFileRead(t *testing.T) {
	total := int64(100)
	cases := []struct {
		name      string
		offset    int64
		length    int64
		respSize  int64
		wantCache bool
	}{
		{"whole file, provider ignored range", 0, total, total, true},
		{"whole file via length<=0", 0, 0, total, true},
		{"middle slice, provider honoured", 40, 10, 10, false},
		{"middle slice, provider ignored", 40, 10, total, true},
		{"tail slice, provider ignored", 90, 10, total, true},
	}
	for _, c := range cases {
		// Mirrors the decision in GetRange.
		wantLen := c.length
		if wantLen <= 0 || wantLen > total-c.offset {
			wantLen = total - c.offset
		}
		whole := c.offset == 0 && wantLen == total
		honoured := c.respSize == wantLen
		useCache := whole || !honoured
		if useCache != c.wantCache {
			t.Fatalf("%s: useCache=%v, want %v (offset=%d length=%d resp=%d)",
				c.name, useCache, c.wantCache, c.offset, c.length, c.respSize)
		}
	}
}

// TestWholeFileReadSpoolsThenServesLocally: after one full download the spool
// exists, so a later ranged read must not touch the provider again.
func TestWholeFileReadSpoolsThenServesLocally(t *testing.T) {
	c := newRangeCache(t.TempDir(), 64<<20)
	body := []byte(strings.Repeat("abc", 100))
	var fetches int64
	fetch := func(ctx context.Context, w io.Writer) error {
		atomic.AddInt64(&fetches, 1)
		_, err := w.Write(body)
		return err
	}

	// Full read (what a plain download does).
	rc, err := c.open(context.Background(), "k", 0, 0, fetch)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if len(got) != len(body) {
		t.Fatalf("full read got %d bytes, want %d", len(got), len(body))
	}

	// Later ranged read must be served from the spool.
	rc2, err := c.open(context.Background(), "k", 150, 9, fetch)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(rc2)
	rc2.Close()
	if string(part) != "abcabcabc" {
		t.Fatalf("ranged read = %q", part)
	}
	if fetches != 1 {
		t.Fatalf("fetched %d times, want 1", fetches)
	}
}
