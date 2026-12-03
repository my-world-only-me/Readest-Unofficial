package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"readestsync/internal/auth"
)

// TestRequireAuthRecordsActivity: without this the device list would forever show
// the login time, which looks authoritative and is wrong.
func TestRequireAuthRecordsActivity(t *testing.T) {
	svc := auth.NewService("s")
	tok, err := svc.IssueToken("u_1", "a@example.com")
	if err != nil {
		t.Fatal(err)
	}

	var gotSession string
	SetActivitySink(func(ctx context.Context, sessionID string) { gotSession = sessionID })
	t.Cleanup(func() { SetActivitySink(nil) })

	req := httptest.NewRequest("GET", "/api/sync", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	RequireAuth(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	if gotSession == "" {
		t.Fatal("no activity was recorded for the request")
	}
	// The id must be the one in the token, or the write would land on the wrong
	// device row.
	claims, _ := svc.VerifyToken(tok)
	if gotSession != claims.SessionID {
		t.Fatalf("recorded %q, want the token's session %q", gotSession, claims.SessionID)
	}
}

// TestRequireAuthRejectsBadToken: no activity must be recorded for a request that
// was refused, or a forged token could touch a real session.
func TestRequireAuthRejectsBadToken(t *testing.T) {
	svc := auth.NewService("s")
	called := false
	SetActivitySink(func(ctx context.Context, sessionID string) { called = true })
	t.Cleanup(func() { SetActivitySink(nil) })

	req := httptest.NewRequest("GET", "/api/sync", nil)
	req.Header.Set("Authorization", "Bearer not-a-token")
	rec := httptest.NewRecorder()
	RequireAuth(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
	if called {
		t.Fatal("activity was recorded for a rejected request")
	}
}
