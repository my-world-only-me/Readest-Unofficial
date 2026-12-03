package storage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"readestsync/internal/auth"
	"readestsync/internal/middleware"
	"readestsync/internal/store"
)

// TestBlobSpecialFilenamesRoundTrip: a stored key must survive percent-encoding
// on the way in and out. Chinese titles and characters that are legal in a
// filename but special in a URL are the cases that break naive handling.
//
// Both sides of every assertion use the SAME raw key, so a mismatch here means
// the server stored or looked up a different object — not that the test data
// disagrees with itself.
func TestBlobSpecialFilenamesRoundTrip(t *testing.T) {
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewLocalDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := NewStorageHandler(ms, fs, 1<<30, "", "test-secret")
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	r := chi.NewRouter()
	r.Put("/api/storage/blob/*", h.BlobPut)
	r.Get("/api/storage/blob/*", h.BlobGet)
	mw := middleware.RequireAuth(svc, r)

	// Filenames as makeSafeFilename would produce them for real titles.
	cases := []string{
		"三体.epub",
		"我的书 第一卷.epub",
		"Book (2nd Ed).epub",
		"A&B+C!@~'`.epub",
		"100%真实.epub",
	}
	for _, name := range cases {
		rawKey := "owner/Readest/Books/h1/" + name
		// The URL form of the key, which is what an HTTP client puts on the wire.
		encPath := "/api/storage/blob/owner/Readest/Books/h1/" + url.PathEscape(name)
		body := []byte("content-of-" + name)

		// 1. Ask for an upload URL.
		upBody, _ := json.Marshal(map[string]interface{}{
			"fileName": "Readest/Books/h1/" + name,
			"bookHash": "h1",
			"fileSize": len(body),
		})
		rec := httptest.NewRecorder()
		wrapH(svc, h.Upload).ServeHTTP(rec, authed("POST", "/api/storage/upload", upBody, tok))
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] upload API got %d", name, rec.Code)
		}
		var upResp struct {
			UploadURL string `json:"uploadUrl"`
		}
		json.Unmarshal(rec.Body.Bytes(), &upResp)
		if !strings.Contains(upResp.UploadURL, "sig=") {
			t.Fatalf("[%s] uploadUrl is not signed: %q", name, upResp.UploadURL)
		}

		// 2. PUT the blob at the encoded path (what reqwest/fetch send).
		rec2 := httptest.NewRecorder()
		mw.ServeHTTP(rec2, authed("PUT", encPath, body, tok))
		if rec2.Code != http.StatusOK {
			t.Fatalf("[%s] blob PUT got %d: %s", name, rec2.Code, rec2.Body.String())
		}

		// 3. The stored key must be exactly the raw key, so a later lookup finds it.
		if !h.blobExists(httptest.NewRequest("GET", "/", nil), rawKey) {
			t.Fatalf("[%s] the object was stored under a different key", name)
		}

		// 4. The download lookup must find it.
		rec3 := httptest.NewRecorder()
		wrapH(svc, h.Download).ServeHTTP(rec3, authed(
			"GET", "/api/storage/download?fileKey="+url.QueryEscape(rawKey), nil, tok))
		if rec3.Code != http.StatusOK {
			t.Fatalf("[%s] download API got %d: %s", name, rec3.Code, rec3.Body.String())
		}

		// 5. And the bytes come back intact through the blob route.
		rec4 := httptest.NewRecorder()
		mw.ServeHTTP(rec4, authed("GET", encPath, nil, tok))
		if rec4.Code != http.StatusOK {
			t.Fatalf("[%s] blob GET got %d", name, rec4.Code)
		}
		if rec4.Body.String() != string(body) {
			t.Fatalf("[%s] body = %q, want %q", name, rec4.Body.String(), body)
		}
	}
	_ = context.Background
}
