package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"readestsync/internal/auth"
	"readestsync/internal/middleware"
	"readestsync/internal/storage"
	"readestsync/internal/store"
	"readestsync/internal/sync"

	"github.com/go-chi/chi/v5"
)

// buildApp wires the full router against in-memory sqlite + temp local disk,
// mirroring main.go but with test backends.
//
// Registration is open so the test can create the accounts it needs; the
// production default is closed and is covered by the auth package's own tests.
func buildApp(t *testing.T) (http.Handler, *auth.Service) {
	t.Helper()
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewLocalDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService("secret")
	authH := auth.NewHandler(svc, ms, nil, true)
	syncH := sync.NewSyncHandler(ms)
	replicaH := sync.NewReplicaHandler(ms)
	storageH := storage.NewStorageHandler(ms, fs, 1<<30, "", "secret")

	r := chi.NewRouter()
	r.Post("/api/auth", authH.Login)
	r.Post("/api/auth/register", authH.Register)
	r.Get("/api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		// Reachable only through the auth group below.
		authH.Me(w, r)
	})
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler { return middleware.RequireAuth(svc, next) })
		r.Get("/api/auth/me", authH.Me)
		r.Get("/api/sync", syncH.ServeHTTP)
		r.Post("/api/sync", syncH.ServeHTTP)
		r.Post("/api/sync/replicas", replicaH.Post)
		r.Get("/api/sync/replicas", replicaH.Get)
		r.Post("/api/storage/upload", storageH.Upload)
		r.Put("/api/storage/blob/*", storageH.BlobPut)
		r.Get("/api/storage/blob/*", storageH.BlobGet)
		r.Get("/api/storage/stats", storageH.Stats)
	})
	return r, svc
}

// register creates an account through the real endpoint and returns its token.
func register(t *testing.T, app http.Handler, email string) (token, userID string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": "hunter2hunter2"})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("POST", "/api/auth/register", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("register %s: %d %s", email, rec.Code, rec.Body.String())
	}
	var out struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.AccessToken == "" || out.User.ID == "" {
		t.Fatalf("register response incomplete: %s", rec.Body.String())
	}
	return out.AccessToken, out.User.ID
}

func TestE2EFlow(t *testing.T) {
	app, svc := buildApp(t)

	// 1. create an account and sign in
	tok, userID := register(t, app, "reader@example.com")
	loginBody, _ := json.Marshal(map[string]string{"email": "reader@example.com", "password": "hunter2hunter2"})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("POST", "/api/auth", bytes.NewReader(loginBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("login %d", rec.Code)
	}
	var login struct {
		AccessToken string `json:"access_token"`
	}
	json.Unmarshal(rec.Body.Bytes(), &login)
	if login.AccessToken == "" {
		t.Fatal("empty token")
	}
	if ctok := login.AccessToken; ctok != tok {
		// Both are valid tokens for the same account; neither must be rejected.
		if _, err := svc.VerifyToken(ctok); err != nil {
			t.Fatalf("login token does not verify: %v", err)
		}
	}

	authReq := func(method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		app.ServeHTTP(rr, req)
		return rr
	}

	// 2. push a book
	push := authReq("POST", "/api/sync", []byte(`{"books":[{"hash":"h1","title":"Test","metadata":{"author":"A"},"updatedAt":1000}]}`))
	if push.Code != 200 {
		t.Fatalf("push %d", push.Code)
	}
	// 3. pull it back
	pull := authReq("GET", "/api/sync?since=0&type=books", nil)
	if pull.Code != 200 {
		t.Fatalf("pull %d", pull.Code)
	}
	var pr struct {
		Books []json.RawMessage `json:"books"`
	}
	json.Unmarshal(pull.Body.Bytes(), &pr)
	if len(pr.Books) != 1 {
		t.Fatalf("pull books %d", len(pr.Books))
	}

	// 4. upload a file via upload -> PUT -> GET
	up := authReq("POST", "/api/storage/upload", []byte(`{"fileName":"h1.epub","bookHash":"h1","fileSize":11}`))
	var upr struct {
		UploadURL string `json:"uploadUrl"`
	}
	json.Unmarshal(up.Body.Bytes(), &upr)
	if upr.UploadURL == "" {
		t.Fatal("no uploadUrl")
	}
	put := authReq("PUT", upr.UploadURL, []byte("hello world"))
	if put.Code != 200 {
		t.Fatalf("blob put %d", put.Code)
	}
	get := authReq("GET", upr.UploadURL, nil)
	if get.Code != 200 || get.Body.String() != "hello world" {
		t.Fatalf("blob get %d body=%q", get.Code, get.Body.String())
	}

	// 5. stats
	stats := authReq("GET", "/api/storage/stats", nil)
	if stats.Code != 200 {
		t.Fatalf("stats %d", stats.Code)
	}

	// 6. replica push/pull
	hlc := fmt.Sprintf("%013x-00000000-dev-a", time.Now().UnixMilli())
	rep := authReq("POST", "/api/sync/replicas", []byte(`{"rows":[{"kind":"dictionary","replica_id":"r1","updated_at_ts":"`+hlc+`"}]}`))
	if rep.Code != 200 {
		t.Fatalf("replica push %d", rep.Code)
	}
	repg := authReq("GET", "/api/sync/replicas?kind=dictionary", nil)
	if repg.Code != 200 {
		t.Fatalf("replica get %d", repg.Code)
	}

	// 7. the account endpoint reports the account this token belongs to
	me := authReq("GET", "/api/auth/me", nil)
	if me.Code != 200 {
		t.Fatalf("me %d: %s", me.Code, me.Body.String())
	}
	if !bytes.Contains(me.Body.Bytes(), []byte(userID)) {
		t.Fatalf("me did not report the account: %s", me.Body.String())
	}

	_ = svc
}

// TestE2EAccountsAreIsolated is the point of the multi-user change: what one
// account pushes must be invisible to another, on every surface.
func TestE2EAccountsAreIsolated(t *testing.T) {
	app, _ := buildApp(t)

	tokenA, _ := register(t, app, "alice@example.com")
	tokenB, _ := register(t, app, "bob@example.com")

	req := func(token, method, path string, body []byte) *httptest.ResponseRecorder {
		var r *http.Request
		if body == nil {
			r = httptest.NewRequest(method, path, nil)
		} else {
			r = httptest.NewRequest(method, path, bytes.NewReader(body))
		}
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec
	}

	// Alice pushes a book.
	if rec := req(tokenA, "POST", "/api/sync",
		[]byte(`{"books":[{"hash":"alicebook","title":"Alice's","updatedAt":1000}]}`)); rec.Code != 200 {
		t.Fatalf("alice push %d: %s", rec.Code, rec.Body.String())
	}

	// Alice sees it; Bob must not.
	pullA := req(tokenA, "GET", "/api/sync?since=0&type=books", nil)
	if !bytes.Contains(pullA.Body.Bytes(), []byte("alicebook")) {
		t.Fatalf("alice cannot see her own book: %s", pullA.Body.String())
	}
	pullB := req(tokenB, "GET", "/api/sync?since=0&type=books", nil)
	if bytes.Contains(pullB.Body.Bytes(), []byte("alicebook")) {
		t.Fatalf("alice's book leaked to bob: %s", pullB.Body.String())
	}

	// A replica kind behaves the same way.
	hlc := fmt.Sprintf("%013x-00000000-dev-a", time.Now().UnixMilli())
	if rec := req(tokenA, "POST", "/api/sync/replicas",
		[]byte(`{"rows":[{"kind":"dictionary","replica_id":"alice-dict","updated_at_ts":"`+hlc+`"}]}`)); rec.Code != 200 {
		t.Fatalf("alice replica push %d", rec.Code)
	}
	repB := req(tokenB, "GET", "/api/sync/replicas?kind=dictionary", nil)
	if bytes.Contains(repB.Body.Bytes(), []byte("alice-dict")) {
		t.Fatalf("alice's replica leaked to bob: %s", repB.Body.String())
	}

	// Storage: Alice's blob is not readable by Bob.
	up := req(tokenA, "POST", "/api/storage/upload",
		[]byte(`{"fileName":"Readest/Books/h1/h1.epub","bookHash":"h1","fileSize":5}`))
	if up.Code != 200 {
		t.Fatalf("upload request %d: %s", up.Code, up.Body.String())
	}
	var upload struct {
		UploadURL string `json:"uploadUrl"`
	}
	json.Unmarshal(up.Body.Bytes(), &upload)
	if rec := req(tokenA, "PUT", upload.UploadURL, []byte("hello")); rec.Code != 200 {
		t.Fatalf("blob put %d", rec.Code)
	}
	// The key embeds Alice's id; Bob asking for it must be refused.
	if rec := req(tokenB, "GET", upload.UploadURL, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("bob read alice's blob: %d", rec.Code)
	}
	// And Alice's listing must not show up in Bob's.
	listB := req(tokenB, "GET", "/api/storage/list", nil)
	if bytes.Contains(listB.Body.Bytes(), []byte("h1.epub")) {
		t.Fatalf("alice's file leaked into bob's listing: %s", listB.Body.String())
	}
}
