package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"readestsync/internal/auth"
	"readestsync/internal/store"
)

// newURLHandler builds a handler over in-memory metadata and a temp directory.
func newURLHandler(t *testing.T, base string) (*StorageHandler, *auth.Service, string) {
	t.Helper()
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewLocalDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")
	return NewStorageHandler(ms, fs, 1<<30, base, "test-secret"), svc, tok
}

// TestUploadURLIsAbsolute is the regression test for a real failure: the desktop
// app uploads through a Rust reqwest client (tauriUpload -> upload_file), not
// through the webview. reqwest rejects a relative URL outright, so the app
// reported "File upload failed" and no PUT ever reached this server 閳?while the
// same endpoint answered curl perfectly.
func TestUploadURLIsAbsolute(t *testing.T) {
	h, svc, tok := newURLHandler(t, "")
	rec := httptest.NewRecorder()
	req := authed("POST", "/api/storage/upload",
		[]byte(`{"fileName":"Readest/Books/h1/h1.epub","bookHash":"h1","fileSize":10}`), tok)
	wrapH(svc, h.Upload).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"uploadUrl":"http`) {
		t.Fatalf("uploadUrl is not absolute; the desktop client cannot use it: %s", rec.Body.String())
	}
}

// TestDownloadURLIsAbsolute: downloads go through the same native client.
func TestDownloadURLIsAbsolute(t *testing.T) {
	h, svc, tok := newURLHandler(t, "")
	// The object must exist: a key with nothing behind it is refused now.
	key := "owner/Readest/Books/h1/h1.epub"
	if err := h.fs.Put(context.Background(), key, strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := authed("GET", "/api/storage/download?fileKey="+key, nil, tok)
	wrapH(svc, h.Download).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("download got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"downloadUrl":"http`) {
		t.Fatalf("downloadUrl is not absolute: %s", rec.Body.String())
	}
}

// TestAbsoluteURLHonoursForwardedProto: the reverse proxy terminates TLS, so the
// scheme the client sees comes from X-Forwarded-Proto, not this connection.
func TestAbsoluteURLHonoursForwardedProto(t *testing.T) {
	h, _, _ := newURLHandler(t, "")
	req := httptest.NewRequest("POST", "/api/storage/upload", nil)
	req.Host = "read.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	got := h.absoluteURL(req, "/api/storage/blob/x")
	want := "https://read.example.com/api/storage/blob/x"
	if got != want {
		t.Fatalf("absoluteURL = %q, want %q", got, want)
	}
}

// TestAbsoluteURLPinnedBaseWins: PUBLIC_BASE_URL overrides the request origin.
func TestAbsoluteURLPinnedBaseWins(t *testing.T) {
	h, _, _ := newURLHandler(t, "https://sync.example.com/")
	req := httptest.NewRequest("POST", "/api/storage/upload", nil)
	req.Host = "internal:8080"
	got := h.absoluteURL(req, "/api/storage/blob/x")
	want := "https://sync.example.com/api/storage/blob/x"
	if got != want {
		t.Fatalf("absoluteURL = %q, want %q", got, want)
	}
}

// TestAbsoluteURLLeavesAbsoluteAlone: a presigned S3 URL passes through untouched.
func TestAbsoluteURLLeavesAbsoluteAlone(t *testing.T) {
	h, _, _ := newURLHandler(t, "")
	raw := "https://minio.example.com/bucket/key?sig=abc"
	req := httptest.NewRequest("POST", "/", nil)
	if got := h.absoluteURL(req, raw); got != raw {
		t.Fatalf("absoluteURL rewrote a presigned URL: %q", got)
	}
}
