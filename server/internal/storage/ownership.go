package storage

import (
	"net/http"
	"strings"

	"readestsync/internal/middleware"
)

// The blob endpoints authenticate two ways.
//
//   - Bearer token: what browser builds and scripts can do.
//   - Signed URL: what the native client must do, because its uploader
//     (tauriUpload -> Rust upload_file) sends no headers at all. See signing.go
//     for why that makes the bearer requirement unusable on desktop.
//
// Either way the account is derived from the KEY, never from the caller: a key
// always begins "<user_id>/", so the namespace is fixed by the object being
// touched. That keeps the ownership check identical on both paths.

// resolveBlobOwner returns the account a blob request acts for, or "" when the
// request is not authorised.
//
// A signed URL is checked against the exact key it was issued for, so it cannot
// be edited to reach another account's object.
func (h *StorageHandler) resolveBlobOwner(r *http.Request, key string) (uid string, ok bool) {
	owner := ownerFromKey(key)
	if owner == "" {
		return "", false
	}
	// Signed URL first: it needs no token, which is the desktop path.
	if h.verifyBlobSignature(r, key) {
		return owner, true
	}
	// Otherwise the caller must hold a token for exactly that account.
	if middleware.UserID(r) == owner {
		return owner, true
	}
	return "", false
}

// ownerFromKey extracts "<user_id>" from "<user_id>/...".
func ownerFromKey(key string) string {
	idx := strings.IndexByte(key, '/')
	if idx <= 0 {
		return ""
	}
	return key[:idx]
}
