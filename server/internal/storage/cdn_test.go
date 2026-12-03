package storage

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

// TestCDNURLEscapesPerSegment: a book key contains the title, which may have
// spaces and CJK characters. Escaping the whole key would also escape the
// slashes that delimit the object path, so each segment is escaped on its own.
func TestCDNURLEscapesPerSegment(t *testing.T) {
	h := &StorageHandler{}
	h.AttachCDNOrigin("https://kodo.example.com/", "readest/")

	got := h.cdnURL("u_abc/Readest/Books/deadbeef/杨小落的便宜奶爸.epub")
	want := "https://kodo.example.com/readest/u_abc/Readest/Books/deadbeef/%E6%9D%A8%E5%B0%8F%E8%90%BD%E7%9A%84%E4%BE%BF%E5%AE%9C%E5%A5%B6%E7%88%B8.epub"
	if got != want {
		t.Fatalf("cdnURL:\n got %s\nwant %s", got, want)
	}
}

// TestCDNURLDisabled: with no origin configured the helper reports "none", which
// is what keeps the old stream-through path in BlobGet alive.
func TestCDNURLDisabled(t *testing.T) {
	h := &StorageHandler{}
	if got := h.cdnURL("u_abc/file.epub"); got != "" {
		t.Fatalf("expected empty when no CDN is configured, got %q", got)
	}
}

// TestCDNPrefixNormalisation: the prefix is accepted with or without a slash on
// either side, because operators paste it straight from the S3 settings.
func TestCDNPrefixNormalisation(t *testing.T) {
	for _, prefix := range []string{"readest", "/readest", "readest/", "/readest/"} {
		h := &StorageHandler{}
		h.AttachCDNOrigin("https://cdn.example.com", prefix)
		if got, want := h.cdnURL("k"), "https://cdn.example.com/readest/k"; got != want {
			t.Fatalf("prefix %q: got %q want %q", prefix, got, want)
		}
	}
}

// TestBlobGetRedirectsToCDN: the signature is still what authorises the request;
// the redirect only moves the transfer. A request without a valid signature must
// never reach the CDN.
func TestBlobGetRedirectsToCDN(t *testing.T) {
	h := &StorageHandler{signingKey: []byte("test-signing-key")}
	h.AttachCDNOrigin("https://cdn.example.com", "")

	key := "u_abc/Readest/Books/hash/book.epub"
	rec := httptest.NewRecorder()
	// No signature, no bearer: must be refused before any redirect happens.
	h.BlobGet(rec, httptest.NewRequest(http.MethodGet, "/api/storage/blob/"+key, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned request got %d, want 403", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("unsigned request must not be redirected, got %q", loc)
	}
}

// TestBlobGetRedirectsSignedRequest: with a valid signature and a CDN origin the
// handler answers 302 to the CDN instead of streaming.
func TestBlobGetRedirectsSignedRequest(t *testing.T) {
	h := &StorageHandler{signingKey: []byte("test-signing-key")}
	h.AttachCDNOrigin("https://cdn.example.com", "readest")

	key := "u_abc/Readest/Books/hash/book.epub"
	exp := time.Now().Add(time.Minute).Unix()
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("sig", h.signBlob(key, http.MethodGet, exp))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/storage/blob/"+key+"?"+q.Encode(), nil)
	h.BlobGet(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("signed request got %d, want 302", rec.Code)
	}
	want := "https://cdn.example.com/readest/" + key
	if loc := rec.Header().Get("Location"); loc != want {
		t.Fatalf("redirect:\n got %s\nwant %s", loc, want)
	}
}
