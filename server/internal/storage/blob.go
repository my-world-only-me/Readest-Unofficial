package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// blobKeyPrefix is stripped from the request path to recover the storage key.
const blobKeyPrefix = "/api/storage/blob/"

// validUserKey reports whether key addresses a path inside the caller's own
// namespace. The bare prefix check is not enough: "owner/../other/x" passes
// it, and filepath.Clean later collapses the "..", so the object lands 鈥?and
// is read back 鈥?outside the caller's tree (and outside the quota accounting,
// which only lists "uid/").
func validUserKey(uid, key string) bool {
	if key == "" || !strings.HasPrefix(key, uid+"/") {
		return false
	}
	for _, part := range strings.FieldsFunc(key, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if part == ".." {
			return false
		}
	}
	return true
}

// PUT /api/storage/blob/<key>  (key form: owner/Readest/Books/<hash>/<file>)
func (h *StorageHandler) BlobPut(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, blobKeyPrefix)
	// The native client sends no headers here, so the signed URL decides; a
	// browser client may still present a bearer token instead.
	uid, ok := h.resolveBlobOwner(r, key)
	if !ok {
		http.Error(w, `{"error":"forbidden","code":"AUTH"}`, http.StatusForbidden)
		return
	}
	if !validUserKey(uid, key) {
		http.Error(w, `{"error":"forbidden","code":"AUTH"}`, http.StatusForbidden)
		return
	}
	// Idempotent PUT (before the quota check, deliberately).
	//
	// The client re-uploads a book whenever its local `uploadedAt` marker says it
	// is not in the cloud — and that marker lives in the local library, not with
	// the account. After an account switch the marker is stale, so the same bytes
	// are pushed again for a file that is already here.
	//
	// Accepting the body and returning success makes the retry harmless: the
	// object is unchanged, the quota is unchanged, and the client's marker is
	// corrected. Checking BEFORE the quota path matters because a re-upload must
	// not be refused for exceeding a limit it does not consume.
	//
	// Size is part of the test: a same-key upload of different length is a
	// different file (a re-export, a different edition) and must be written.
	if r.ContentLength > 0 && h.blobHasSize(r, key, r.ContentLength) {
		// Drain a bounded amount so the client's connection is not left mid-body,
		// which some HTTP clients report as a failure even after a 200.
		_, _ = io.CopyN(io.Discard, r.Body, r.ContentLength)
		w.WriteHeader(http.StatusOK)
		return
	}
	// Enforce the storage quota before accepting the body so a misbehaving or
	// compromised client cannot fill the disk. A chunked upload carries no
	// Content-Length (-1), so the body stream itself is capped at the
	// remaining quota instead of skipping the check.
	//
	// The allowance depends on the account's plan, read from the VERIFIED token,
	// so editing a header cannot raise it.
	quotaBytes := h.quotaFor(r)
	used, err := h.computeUsage(r.Context(), uid)
	if err != nil {
		http.Error(w, `{"error":"usage check failed","code":"SERVER"}`, http.StatusInternalServerError)
		return
	}
	if used >= quotaBytes {
		http.Error(w, `{"error":"storage quota exceeded","code":"QUOTA_EXCEEDED"}`, http.StatusRequestEntityTooLarge)
		return
	}
	remaining := quotaBytes - used
	if r.ContentLength > remaining {
		http.Error(w, `{"error":"storage quota exceeded","code":"QUOTA_EXCEEDED"}`, http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, remaining)
	// Fingerprint the bytes as they stream to storage, so a duplicate costs one
	// pass over the body rather than a second read.
	fp := newFingerprintReader(r.Body)
	if err := h.fs.Put(r.Context(), key, fp, r.ContentLength); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, `{"error":"storage quota exceeded","code":"QUOTA_EXCEEDED"}`, http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, `{"error":"put failed","code":"SERVER"}`, http.StatusInternalServerError)
		return
	}
	// Record the digest for book bytes only: covers and sidecars are not books,
	// and treating them as such would refuse a legitimate re-upload of a cover.
	if isBookBytes(key) {
		sum := fp.Sum()
		if existing, dup := h.LookupBookFingerprint(r.Context(), uid, sum); dup && existing != key {
			// The same bytes are already stored under a different book hash. Bytes
			// were written before the digest was known, so undo the write: leaving
			// it would store the duplicate the check exists to prevent.
			//
			// 409 rather than 200: the client should stop treating this book as
			// newly uploaded, and silently answering OK is what let duplicates
			// accumulate in the first place.
			//
			// One exception: when `existing` no longer holds bytes (its object was
			// deleted while the fingerprint row survived), the row is stale and
			// honouring it would refuse every later upload of these bytes forever.
			// Drop the row and keep the fresh write instead.
			if h.blobExists(r, existing) {
				if err := h.fs.Delete(r.Context(), key); err != nil {
					logf("remove duplicate upload %s failed: %v", key, err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":     "this book is already stored",
					"code":      "DUPLICATE",
					"file_key":  existing,
					"book_hash": bookHashOf(existing),
				})
				return
			}
			if err := h.fingerprints.DeleteBookFingerprint(r.Context(), uid, existing); err != nil {
				logf("drop stale fingerprint %s failed: %v", existing, err)
			}
		}
		h.RecordBookFingerprint(r.Context(), uid, key, sum)
	}
	// Peers gate book adoption on the row's uploaded_at. Some client builds
	// finish the upload but never push that field, so the book silently never
	// reaches the other devices; stamping it here makes the server the source
	// of truth regardless of the client's push race.
	//
	// Detached context with a deadline: a client that disconnects right after
	// sending the body cancels r.Context(), GetBook/UpsertBook then returned
	// ctx.Canceled and the stamp 鈥?the entire point of this call 鈥?was skipped.
	// The write is idempotent, so it must not depend on the client staying.
	stampCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	h.stampBookUpload(stampCtx, uid, key)

	// Fold the new bytes into the cached quota measurement so consecutive
	// uploads inside the cache window are checked against the real usage.
	h.addCachedUsage(uid, r.ContentLength)
	w.WriteHeader(http.StatusOK)
}

// stampBookUpload sets uploaded_at/synced_at on <uid>/Readest/Books/<hash>/<file>
// uploads when the row has not been stamped yet. Covers and sidecar JSON files
// do not mark a book as uploaded.
func (h *StorageHandler) stampBookUpload(ctx context.Context, uid, key string) {
	hash, ok := bookUploadHash(uid, key)
	if !ok {
		return
	}
	now := time.Now().UTC()
	if _, err := h.ms.StampBookUploaded(ctx, uid, hash, now.Format(time.RFC3339), now.UnixMilli()); err != nil {
		log.Printf("stamp uploaded_at for %s/%s failed: %v", uid, hash, err)
	}
}

// bookUploadHash reports the book hash of a key that carries the book's own
// bytes. Covers and sidecar files never mark a book as uploaded: a device that
// only fetched a cover must not look like it owns the content.
func bookUploadHash(uid, key string) (string, bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 5 || parts[0] != uid || parts[1] != "Readest" || parts[2] != "Books" {
		return "", false
	}
	hash, name := parts[3], parts[4]
	if nonBookFilename(name) {
		return "", false
	}
	return hash, true
}

// nonBookFilename reports whether a file under Books/<hash>/ is a cover or
// sidecar rather than the book's own bytes.
//
// The literal names are how those files arrive when opaque names are off. With
// STORAGE_UUID_NAMES on, the readable name is replaced by a random one on the
// way to storage (cover.png -> <uuid>.png, search.db -> <uuid>.db), so the same
// files must also be recognised by extension: covers are images, sidecars are
// JSON or the SQLite search index, and no book format is any of those.
func nonBookFilename(name string) bool {
	switch name {
	case "cover.png", "config.json", "nav.json":
		return true
	}
	if strings.HasPrefix(name, "search.db") {
		return true
	}
	ext := ""
	if i := strings.LastIndex(name, "."); i >= 0 {
		ext = strings.ToLower(name[i:])
	}
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".avif", ".bmp", ".svg",
		".json", ".db", ".wal", ".shm":
		return true
	}
	return false
}

// isBookBytes reports whether key carries a book's own bytes (not a cover,
// sidecar or search index), which is what the content fingerprint tracks.
//
// The account segment is not verified here — the caller has already checked that
// the key belongs to the requesting account (validUserKey). What matters is the
// shape: <uid>/Readest/Books/<hash>/<file>, where <file> is not a known sidecar.
func isBookBytes(key string) bool {
	parts := strings.Split(key, "/")
	if len(parts) != 5 || parts[1] != "Readest" || parts[2] != "Books" {
		return false
	}
	_, ok := bookUploadHash(parts[0], key)
	return ok
}

// bookHashOf extracts the book hash segment from a book key, "" when the key is
// not shaped like one.
func bookHashOf(key string) string {
	parts := strings.Split(key, "/")
	if len(parts) != 5 || parts[2] != "Books" {
		return ""
	}
	return parts[3]
}

// parseRangeHeader parses a single "bytes=" Range header into a start offset
// and length. Returns ranged=false when the header is absent, malformed, or uses
// a form we do not support (suffix / multi-range), in which case the caller
// serves the whole object (valid per RFC 9110 §14.2).
//
// The "whole object" length is -1, not 0. FileStore.GetRange reserves length 0 for
// the existence probe, so passing 0 here would make a plain download return an
// empty body — which is exactly what happened once and broke every download.
func parseRangeHeader(header string) (offset, length int64, ranged bool) {
	if header == "" || !strings.HasPrefix(header, "bytes=") {
		return 0, -1, false
	}
	spec := strings.TrimPrefix(header, "bytes=")
	if strings.Contains(spec, ",") {
		return 0, -1, false // multi-range not supported; serve whole object
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, -1, false
	}
	// Suffix range "bytes=-N" needs the total size to resolve; the Readest
	// client always sends "bytes=start-end", so serve the whole object instead.
	if parts[0] == "" {
		return 0, -1, false
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if parts[1] == "" {
		return start, -1, true
	}
	end, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || end < start {
		return 0, -1, false
	}
	return start, end - start + 1, true
}

// GET /api/storage/blob/<key>
// Supports HTTP Range requests (single range) so clients can resume and
// multi-thread downloads. Without it, reverse proxies answer the Range probe
// themselves while the origin ignores it, which silently corrupts chunked
// downloads.
func (h *StorageHandler) BlobGet(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, blobKeyPrefix)
	// Same two-path authentication as PUT: signed URL for the native client,
	// bearer token for browsers and scripts.
	uid, ok := h.resolveBlobOwner(r, key)
	if !ok || !validUserKey(uid, key) {
		http.Error(w, "", http.StatusForbidden)
		return
	}

	// `key` stays the logical one: it is what the client asked for, and its last
	// segment is the readable filename the download should carry. `stored` is
	// where the bytes actually are — the same string unless opaque names are on.
	stored := h.physicalKey(r.Context(), uid, key)

	// With a CDN configured, hand the transfer off after authorising it.
	//
	// The signature above is what decides access — it is checked here, before the
	// redirect, so the bucket stays private and the CDN needs no per-request
	// grant. Range requests are redirected too: the CDN honours Range itself and
	// sends the remainder, which is what makes the PDF/epub readers' seek work
	// without this process touching the bytes.
	//
	// 302 rather than 301: the target contains per-request state, and a cached
	// permanent redirect would keep serving one user's path to another.
	if cdn := h.cdnURL(stored); cdn != "" {
		http.Redirect(w, r, cdn, http.StatusFound)
		return
	}

	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", "application/octet-stream")
	// A browser given a bare octet-stream on an .epub tries to render it inline
	// and fails silently — "downloading does nothing". Naming the file makes every
	// browser save it instead, which is what a share/download link is for.
	//
	// The filename comes from the key's last segment, so it is the real one the
	// client uploaded (a book title, a cover.png) rather than an opaque hash.
	if name := blobFilename(key); name != "" {
		w.Header().Set("Content-Disposition", contentDisposition(name))
	}

	offset, length, ranged := parseRangeHeader(r.Header.Get("Range"))

	rc, total, err := h.fs.GetRange(r.Context(), stored, offset, length)
	if err != nil {
		// Backward compatibility: files uploaded before the key-format fix live
		// under owner/books/<hash>/Readest/Books/<hash>/<file> (replicas: same
		// nesting under owner/replicas/...). Try that legacy location too.
		//
		// Derived from the logical key, not `stored`: the legacy layout predates
		// opaque names, so anything living there was stored under its own name.
		if legacy, ok := legacyStorageKey(key); ok {
			rc, total, err = h.fs.GetRange(r.Context(), legacy, offset, length)
		}
		if err != nil {
			http.Error(w, "", http.StatusNotFound)
			return
		}
	}
	defer rc.Close()

	if !ranged {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		// io.CopyN wraps the reader in a single io.LimitedReader, which is
		// what lets net/http hand a plain file to sendfile(2) instead of
		// copying every byte through a 32 KiB userspace buffer.
		w.WriteHeader(http.StatusOK)
		// A short read (object truncated by a concurrent overwrite after
		// Stat) would otherwise silently emit a body shorter than the
		// Content-Length we already promised.
		if _, err := io.CopyN(w, rc, total); err != nil {
			log.Printf("blob get %s: short body: %v", key, err)
		}
		return
	}

	// Range request: reject unsatisfiable ranges and clamp length to the file.
	if offset >= total {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if length <= 0 || offset+length > total {
		length = total - offset
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, total))
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(http.StatusPartialContent)
	if _, err := io.CopyN(w, rc, length); err != nil {
		log.Printf("blob get %s: short range body: %v", key, err)
	}
}
