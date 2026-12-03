package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDownloadRefusesMissingFile: an account switch leaves synced book rows
// visible while the bytes belong to the previous account's namespace. Signing a
// URL for a key with nothing behind it turns that into a 404 on the blob and a
// retry loop, which hides the real cause.
func TestDownloadRefusesMissingFile(t *testing.T) {
	h, svc, tok := newURLHandler(t, "")
	rec := httptest.NewRecorder()
	req := authed("GET", "/api/storage/download?fileKey=owner/Readest/Books/nope/nope.epub", nil, tok)
	wrapH(svc, h.Download).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404 for a file that does not exist: %s", rec.Code, rec.Body.String())
	}
}

// TestDownloadSignsExistingFile: the normal path still works.
func TestDownloadSignsExistingFile(t *testing.T) {
	h, svc, tok := newURLHandler(t, "")
	key := "owner/Readest/Books/h1/h1.epub"
	if err := h.fs.Put(context.Background(), key, stringsReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := authed("GET", "/api/storage/download?fileKey="+key, nil, tok)
	wrapH(svc, h.Download).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	if !stringsContains(rec.Body.String(), "downloadUrl") {
		t.Fatalf("no URL returned: %s", rec.Body.String())
	}
}

// TestDownloadBatchOmitsMissing: the batch endpoint must not hand out URLs that
// are certain to 404.
func TestDownloadBatchOmitsMissing(t *testing.T) {
	h, svc, tok := newURLHandler(t, "")
	present := "owner/Readest/Books/h1/h1.epub"
	missing := "owner/Readest/Books/gone/gone.epub"
	if err := h.fs.Put(context.Background(), present, stringsReader("hi"), 2); err != nil {
		t.Fatal(err)
	}

	body := `{"fileKeys":["` + present + `","` + missing + `"]}`
	rec := httptest.NewRecorder()
	req := authed("POST", "/api/storage/download", []byte(body), tok)
	wrapH(svc, h.DownloadBatch).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if !stringsContains(out, "h1.epub") {
		t.Fatalf("the existing file was omitted: %s", out)
	}
	if stringsContains(out, "gone.epub") {
		t.Fatalf("a missing file was still signed: %s", out)
	}
}

// TestBlobExistsIsBackendNeutral pins the helper the two handlers rely on.
func TestBlobExistsIsBackendNeutral(t *testing.T) {
	h, _, _ := newURLHandler(t, "")
	req := httptest.NewRequest("GET", "/", nil)
	key := "owner/x.epub"
	if h.blobExists(req, key) {
		t.Fatal("reported an absent object as present")
	}
	if err := h.fs.Put(context.Background(), key, stringsReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	if !h.blobExists(req, key) {
		t.Fatal("reported a present object as absent")
	}
}

// Helpers keep the tests readable without pulling in extra imports.
func stringsReader(s string) io.Reader { return strings.NewReader(s) }

func stringsContains(haystack, needle string) bool { return strings.Contains(haystack, needle) }
