package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"readestsync/internal/auth"
)

func TestRequireAuth(t *testing.T) {
	svc := auth.NewService("secret")
	valid, _ := svc.IssueToken("u_abc", "a@example.com")
	handler := RequireAuth(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid := UserID(r)
		w.Write([]byte(uid))
	}))

	// No token -> 401.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token should 401, got %d", rec.Code)
	}

	// Valid token -> 200 and the account id.
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Authorization", "Bearer "+valid)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK || rec2.Body.String() != "u_abc" {
		t.Fatalf("got %d %q", rec2.Code, rec2.Body.String())
	}

	// A token signed by another server -> 401.
	foreign, _ := auth.NewService("other-secret").IssueToken("u_evil", "")
	req3 := httptest.NewRequest("GET", "/x", nil)
	req3.Header.Set("Authorization", "Bearer "+foreign)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("foreign token should 401, got %d", rec3.Code)
	}

	// A non-Bearer scheme -> 401.
	req4 := httptest.NewRequest("GET", "/x", nil)
	req4.Header.Set("Authorization", "Basic abc")
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusUnauthorized {
		t.Fatalf("basic auth should 401, got %d", rec4.Code)
	}
}

// TestUserIDIsEmptyWhenAnonymous: handlers downstream must never see a
// fabricated identity.
func TestUserIDIsEmptyWhenAnonymous(t *testing.T) {
	if got := UserID(httptest.NewRequest("GET", "/x", nil)); got != "" {
		t.Fatalf("anonymous UserID = %q, want empty", got)
	}
}
