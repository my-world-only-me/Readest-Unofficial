package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
)

// Content-addressed duplicate detection for book uploads.
//
// Why book_hash is not enough: a book's hash identifies the *record*, not the
// bytes. The same EPUB imported on two devices, or re-imported after the local
// library was rebuilt, gets a different book_hash while the file is identical.
// Uploading it again stores a second copy of the same megabytes.
//
// So the upload path also fingerprints the bytes. The fingerprint is computed
// while the body streams to storage — a tee, not a second read — and recorded
// under the uploading account. A later upload whose fingerprint already exists
// is refused before any bytes are stored.
//
// Scope is per account on purpose: the same book under two accounts is two
// accounts' data, and refusing the second would be a cross-account leak of what
// the first one owns.

// maxFingerprintBytes caps how much of a single upload is hashed. Books are far
// below this; the cap only bounds a hostile client.
const maxFingerprintBytes = 512 << 20

// fingerprintReader tees reads into a SHA-256 hash without buffering the body.
type fingerprintReader struct {
	r    io.Reader
	h    hash.Hash
	n    int64
	seen bool
}

func newFingerprintReader(r io.Reader) *fingerprintReader {
	return &fingerprintReader{r: r, h: sha256.New()}
}

func (f *fingerprintReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if n > 0 && f.n < maxFingerprintBytes {
		limit := n
		if remaining := maxFingerprintBytes - f.n; int64(limit) > remaining {
			limit = int(remaining)
		}
		_, _ = f.h.Write(p[:limit])
		f.n += int64(limit)
	}
	if err == io.EOF {
		f.seen = true
	}
	return n, err
}

// Sum returns the hex digest of everything read so far.
func (f *fingerprintReader) Sum() string {
	if !f.seen || f.n == 0 {
		return ""
	}
	return hex.EncodeToString(f.h.Sum(nil))
}

// LookupBookFingerprint reports whether this account already stored a book with
// this fingerprint, and under which key. An empty fingerprint or an unwired
// store means "not a duplicate".
func (h *StorageHandler) LookupBookFingerprint(ctx context.Context, uid, fingerprint string) (string, bool) {
	if fingerprint == "" || h.fingerprints == nil {
		return "", false
	}
	key, err := h.fingerprints.FindBookByFingerprint(ctx, uid, fingerprint)
	if err != nil {
		// A bookkeeping failure must not block an upload: storing a duplicate is
		// recoverable, refusing a legitimate upload is not.
		logf("fingerprint lookup for %s failed: %v", uid, err)
		return "", false
	}
	return key, key != ""
}

// RecordBookFingerprint stores the fingerprint for a key that now holds a book.
func (h *StorageHandler) RecordBookFingerprint(ctx context.Context, uid, key, fingerprint string) {
	if fingerprint == "" || h.fingerprints == nil {
		return
	}
	if err := h.fingerprints.SaveBookFingerprint(ctx, uid, key, fingerprint); err != nil {
		logf("record fingerprint for %s failed: %v", key, err)
	}
}
