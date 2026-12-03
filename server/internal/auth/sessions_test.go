package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"readestsync/internal/store"
)

// newSessionsHandler wires a handler with an in-memory store.
func newSessionsHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	h := newTestHandlerAllowRegister(t)
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	h.AttachSessionStore(ms)
	claims := registerAndClaims(t, h)
	tok, err := h.svc.IssueToken(claims.Subject, "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return h, tok
}

func sessionsRequest(h *Handler, tok, method, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/auth/sessions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0) Chrome/158 Readest")
	claims, _ := h.svc.VerifyToken(tok)
	req = req.WithContext(WithClaims(req.Context(), claims))
	rec := httptest.NewRecorder()
	h.Sessions(rec, req)
	return rec
}

// TestSessionsListsThisDevice: the profile page must be able to name the device
// making the request, which is what `current` is for.
func TestSessionsListsThisDevice(t *testing.T) {
	h, tok := newSessionsHandler(t)
	rec := sessionsRequest(h, tok, "GET", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET sessions = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"current":true`) {
		t.Fatalf("this device is not marked current: %s", body)
	}
	if !strings.Contains(body, "Readest") {
		t.Fatalf("the client label was not derived: %s", body)
	}
	if !strings.Contains(body, `"limit":0`) {
		t.Fatalf("limit must be 0 (unlimited) on a self-hosted server: %s", body)
	}
}

// TestSessionsRefusesToSignOutItself: the current device signs out through Sign
// Out, so an accidental click must not kill the session making the request.
func TestSessionsRefusesToSignOutItself(t *testing.T) {
	h, tok := newSessionsHandler(t)
	current := sessionsRequest(h, tok, "GET", "")
	// Extract the current device id from the response.
	id := currentDeviceID(t, current.Body.String())
	rec := sessionsRequest(h, tok, "DELETE", `{"id":"`+id+`"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("signing out the current device got %d, want 404", rec.Code)
	}
}

// TestSessionsDeleteRequiresDeviceID
func TestSessionsDeleteRequiresDeviceID(t *testing.T) {
	h, tok := newSessionsHandler(t)
	rec := sessionsRequest(h, tok, "DELETE", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
	rec = sessionsRequest(h, tok, "DELETE", `not json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body got %d, want 400", rec.Code)
	}
}

// TestSessionIsolation: one account must never be able to sign out another's
// device, so a session id from another user is simply not found.
func TestSessionIsolation(t *testing.T) {
	h, _ := newSessionsHandler(t)
	// A session belonging to somebody else.
	if err := h.sessions.CreateSession(reqCtx(), store.SessionRow{
		ID: "s_other", UserID: "someone-else", UserAgent: "Readest",
		CreatedAt: nowRFC3339(), LastActiveAt: nowRFC3339(),
	}); err != nil {
		t.Fatal(err)
	}
	claims := registerAndClaims2(t, h, "b@example.com")
	tok, _ := h.svc.IssueToken(claims.Subject, "b@example.com")

	rec := sessionsRequest(h, tok, "DELETE", `{"id":"other|Readest"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("deleting another account's device got %d, want 404", rec.Code)
	}
	// And it is still there.
	rows, err := h.sessions.ListSessions(reqCtx(), "someone-else")
	if err != nil || len(rows) != 1 {
		t.Fatalf("the other account's session was touched: %v %d", err, len(rows))
	}
}

// TestDescribeAgent covers the label derivation the UI depends on.
func TestDescribeAgent(t *testing.T) {
	cases := []struct{ ua, client, os string }{
		{"Mozilla/5.0 (Windows NT 10.0) Chrome/158 Safari/537", "Chrome", "Windows"},
		{"Readest/0.9 (iPhone; iOS 17)", "Readest", "iPhone"},
		{"KOReader/2024 (Android 14)", "KOReader", "Android"},
		{"", "", ""},
	}
	for _, c := range cases {
		gotClient, gotOS := describeAgent(c.ua)
		if gotClient != c.client || gotOS != c.os {
			t.Fatalf("describeAgent(%q) = (%q,%q), want (%q,%q)",
				c.ua, gotClient, gotOS, c.client, c.os)
		}
	}
}

// currentDeviceID returns the id of the device marked current.
func currentDeviceID(t *testing.T, body string) string {
	t.Helper()
	var resp devicesResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("sessions body is not JSON: %v (%s)", err, body)
	}
	for _, d := range resp.Devices {
		if d.Current {
			return d.ID
		}
	}
	t.Fatalf("no device marked current in %s", body)
	return ""
}

// registerAndClaims2 registers a second account on an existing handler.
func registerAndClaims2(t *testing.T, h *Handler, email string) *Claims {
	t.Helper()
	rec := post(h.Register, "/api/auth/register",
		`{"email":"`+email+`","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register %s = %d: %s", email, rec.Code, rec.Body.String())
	}
	var reg loginResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &reg); err != nil {
		t.Fatal(err)
	}
	claims, err := h.svc.VerifyToken(reg.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	return claims
}
