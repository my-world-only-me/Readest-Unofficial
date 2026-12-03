package storage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"readestsync/internal/auth"
	"readestsync/internal/middleware"
	"readestsync/internal/store"

	"github.com/go-chi/chi/v5"
)

// signedHandler builds a handler with a signing key, plus a token for the
// bearer path.
func signedHandler(t *testing.T) (*StorageHandler, *auth.Service, string) {
	t.Helper()
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewLocalDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService("jwt-secret")
	tok, _ := svc.IssueToken("owner", "")
	h := NewStorageHandler(ms, fs, 1<<30, "https://sync.example.com", "jwt-secret")
	return h, svc, tok
}

// TestNativeUploadWithoutToken is the regression test for the real desktop
// failure: tauriUpload passes NO headers, so the PUT carries no Authorization at
// all and the old bearer requirement answered 401 to every real upload.
func TestNativeUploadWithoutToken(t *testing.T) {
	h, _, tok := signedHandler(t)

	// Issue an upload URL the way the client does.
	rec := httptest.NewRecorder()
	req := authed("POST", "/api/storage/upload",
		[]byte(`{"fileName":"Readest/Books/h1/h1.epub","bookHash":"h1","fileSize":5}`), tok)
	wrapH(auth.NewService("jwt-secret"), h.Upload).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload request got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		UploadURL string `json:"uploadUrl"`
	}
	if err := jsonUnmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(resp.UploadURL, "https://sync.example.com/api/storage/blob/") {
		t.Fatalf("uploadUrl not absolute: %q", resp.UploadURL)
	}
	if !strings.Contains(resp.UploadURL, "sig=") {
		t.Fatalf("uploadUrl is not signed: %q", resp.UploadURL)
	}

	// PUT it with NO Authorization header 閳?exactly what the native client does.
	u, err := url.Parse(resp.UploadURL)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Put("/api/storage/blob/*", h.BlobPut)
	putReq := httptest.NewRequest("PUT", u.RequestURI(), strings.NewReader("hello"))
	putRec := httptest.NewRecorder()
	r.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("a signed PUT without a token got %d: %s", putRec.Code, putRec.Body.String())
	}

	// And read it back through a DOWNLOAD URL. The upload URL's signature is
	// scoped to PUT on purpose, so it must not be reused here.
	var dl struct {
		DownloadURL string `json:"downloadUrl"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dl); err != nil {
		t.Fatal(err)
	}
	du, err := url.Parse(dl.DownloadURL)
	if err != nil {
		t.Fatal(err)
	}
	r.Get("/api/storage/blob/*", h.BlobGet)
	getReq := httptest.NewRequest("GET", du.RequestURI(), nil)
	getRec2 := httptest.NewRecorder()
	r.ServeHTTP(getRec2, getReq)
	if getRec2.Code != http.StatusOK || getRec2.Body.String() != "hello" {
		t.Fatalf("a signed GET without a token got %d body=%q", getRec2.Code, getRec2.Body.String())
	}
}

// TestSignatureIsScopedToTheMethod: an upload URL must not be spendable as a
// read, or a signature handed out for writing would also expose the object.
func TestSignatureIsScopedToTheMethod(t *testing.T) {
	h, _, _ := signedHandler(t)
	key := "owner/Readest/Books/h1/h1.epub"
	upload := h.blobURL(httptest.NewRequest("POST", "/", nil), key, http.MethodPut)

	u, err := url.Parse(upload)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get("/api/storage/blob/*", h.BlobGet)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", u.RequestURI(), nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an upload signature was accepted for a download: %d", rec.Code)
	}
}

// TestSignatureIsScopedToTheKey: editing the key must invalidate the signature.
func TestSignatureIsScopedToTheKey(t *testing.T) {
	h, _, _ := signedHandler(t)
	signed := h.blobURL(httptest.NewRequest("POST", "/", nil), "owner/a.txt", http.MethodGet)

	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(u.RequestURI(), "owner/a.txt", "owner/b.txt", 1)
	r := chi.NewRouter()
	r.Get("/api/storage/blob/*", h.BlobGet)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", tampered, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a signature was accepted for a different key: %d", rec.Code)
	}
}

// TestExpiredSignatureIsRejected
func TestExpiredSignatureIsRejected(t *testing.T) {
	h, _, _ := signedHandler(t)
	key := "owner/a.txt"
	// Sign for a moment in the past.
	expired := h.signBlob(key, http.MethodGet, 1)
	r := chi.NewRouter()
	r.Get("/api/storage/blob/*", h.BlobGet)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET",
		"/api/storage/blob/"+key+"?exp=1&sig="+expired, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an expired signature was accepted: %d", rec.Code)
	}
}

// TestBearerStillWorks: browser builds and scripts keep using the token.
func TestBearerStillWorks(t *testing.T) {
	h, svc, tok := signedHandler(t)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler { return middleware.RequireAuth(svc, next) })
	r.Put("/api/storage/blob/*", h.BlobPut)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/storage/blob/owner/x.txt",
		strings.NewReader("hi")))
	// No token and no signature: the middleware refuses it before the handler.
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated PUT got %d, want 401/403", rec.Code)
	}

	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, authed("PUT", "/api/storage/blob/owner/x.txt", []byte("hi"), tok))
	if rec2.Code != http.StatusOK {
		t.Fatalf("bearer PUT got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
