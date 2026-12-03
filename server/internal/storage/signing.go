package storage

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Signed storage URLs.
//
// WHY THIS EXISTS
//
// The desktop client does not upload through the webview. `tauriUpload` calls a
// Rust command (src/transfer_file.rs:upload_file) which streams the file with
// reqwest, and the client never passes it any headers:
//
//	await tauriUpload(uploadUrl, fileFullPath, 'PUT', onProgress);
//
// So the PUT arrives with no Authorization header at all. Requiring a bearer
// token on /api/storage/blob/* therefore rejects every real desktop upload with
// 401 — while curl, which can be told to send the header, works fine.
//
// The upstream server sidesteps this by handing out PRESIGNED S3 URLs: the URL
// itself carries the authority, so the uploader needs no credentials. This is
// the same idea with an HMAC: the upload/download URL carries a signature and an
// expiry, and the bearer token is no longer required to read or write a blob.
//
// Scope of the signature: the object key AND the method (GET or PUT). A signed
// upload URL cannot be replayed as a download of somebody else's object, and the
// key is part of the message so a signature cannot be moved to another key.

// blobSignatureTTL bounds how long a handed-out URL stays usable. Uploads happen
// immediately after the URL is issued; downloads are followed at once by the
// client. An hour is generous for both and short enough that a leaked URL is not
// a lasting grant.
const blobSignatureTTL = time.Hour

// signBlob returns the query string that authorises one method on one key.
func (h *StorageHandler) signBlob(key, method string, expires int64) string {
	mac := hmac.New(sha256.New, h.signingKey)
	// The method is part of the message, not the key: reusing a signature across
	// verbs would let an upload URL be spent as a read.
	mac.Write([]byte(strings.ToUpper(method)))
	mac.Write([]byte("\n"))
	mac.Write([]byte(key))
	mac.Write([]byte("\n"))
	mac.Write([]byte(strconv.FormatInt(expires, 10)))
	sum := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(sum)
}

// blobURL renders the absolute, signed URL for a key.
func (h *StorageHandler) blobURL(r *http.Request, key, method string) string {
	expires := time.Now().Add(blobSignatureTTL).Unix()
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(expires, 10))
	q.Set("sig", h.signBlob(key, method, expires))
	path := "/api/storage/blob/" + key
	if !h.signingEnabled() {
		return h.absoluteURL(r, path)
	}
	return h.absoluteURL(r, path) + "?" + q.Encode()
}

// SignBlobURL signs a blob URL without an incoming request.
//
// It exists for callers that have no request of their own to derive the origin
// from — the share store builds links ahead of the download. publicBase is used
// verbatim when configured; otherwise the caller must supply an origin.
func (h *StorageHandler) SignBlobURL(publicBase, key, method string) (string, bool) {
	if key == "" || !h.signingEnabled() {
		return "", false
	}
	base := h.publicBaseURL
	if base == "" {
		base = strings.TrimRight(publicBase, "/")
	}
	if base == "" {
		return "", false
	}
	expires := time.Now().Add(blobSignatureTTL).Unix()
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(expires, 10))
	q.Set("sig", h.signBlob(key, method, expires))
	return base + "/api/storage/blob/" + key + "?" + q.Encode(), true
}

// verifyBlobSignature reports whether a GET/PUT on key may proceed.
//
// It accepts either a valid signature OR, for compatibility with web builds and
// scripts, a bearer token handled by the caller. The signature path is what makes
// the native client work.
func (h *StorageHandler) verifyBlobSignature(r *http.Request, key string) bool {
	if !h.signingEnabled() {
		// No signing key configured: fall back to the bearer requirement, which
		// only browser clients and curl can satisfy.
		return false
	}
	q := r.URL.Query()
	rawExp := q.Get("exp")
	rawSig := q.Get("sig")
	if rawExp == "" || rawSig == "" {
		return false
	}
	expires, err := strconv.ParseInt(rawExp, 10, 64)
	if err != nil {
		return false
	}
	if time.Now().Unix() > expires {
		return false
	}
	want := h.signBlob(key, r.Method, expires)
	gotBytes, err := base64.RawURLEncoding.DecodeString(rawSig)
	if err != nil {
		return false
	}
	wantBytes, err := base64.RawURLEncoding.DecodeString(want)
	if err != nil {
		return false
	}
	// Constant time: a timing oracle here would let a caller forge a signature
	// byte by byte.
	return hmac.Equal(gotBytes, wantBytes)
}

// signingEnabled reports whether a signing key is configured.
func (h *StorageHandler) signingEnabled() bool { return len(h.signingKey) > 0 }

// newSigningKey derives the blob-signing key from the JWT secret.
//
// Deriving rather than configuring a second secret keeps deployment simple: one
// secret in .env. The distinct label means a blob signature can never be
// mistaken for a token signature even though the underlying secret is shared.
func newSigningKey(jwtSecret string) []byte {
	if jwtSecret == "" {
		return nil
	}
	mac := hmac.New(sha256.New, []byte(jwtSecret))
	mac.Write([]byte("readest-blob-signing-v1"))
	return mac.Sum(nil)
}

// keyDigest is a short, non-reversible fingerprint used in logs so an error can
// be correlated without printing an object key that may contain a title.
func keyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:6])
}
