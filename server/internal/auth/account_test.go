package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// reqCtx is a background context for direct store lookups in tests.
func reqCtx() context.Context { return context.Background() }

// registerAndClaims creates an account and returns its token claims.
func registerAndClaims(t *testing.T, h *Handler) *Claims {
	t.Helper()
	rec := post(h.Register, "/api/auth/register",
		`{"email":"a@example.com","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register %d: %s", rec.Code, rec.Body.String())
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

func profileRequest(h *Handler, claims *Claims, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/auth/profile", strings.NewReader(body))
	req = req.WithContext(WithClaims(req.Context(), claims))
	out := httptest.NewRecorder()
	h.UpdateProfile(out, req)
	return out
}

// TestProfileNicknameReachesTheClient: the profile header renders
// user_metadata.full_name; before this endpoint existed there was no way to set
// it and the header showed a bare "-".
func TestProfileNicknameReachesTheClient(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)

	out := profileRequest(h, claims, `{"fullName":"  阿拉丁  "}`)
	if out.Code != http.StatusOK {
		t.Fatalf("profile update got %d: %s", out.Code, out.Body.String())
	}
	var updated struct {
		User struct {
			DisplayName string `json:"displayName"`
		} `json:"user"`
	}
	json.Unmarshal(out.Body.Bytes(), &updated)
	// Whitespace is collapsed, which is what the single-line header needs.
	if updated.User.DisplayName != "阿拉丁" {
		t.Fatalf("nickname not trimmed/stored: %q", updated.User.DisplayName)
	}

	u, err := h.users.GetUserByID(reqCtx(), claims.Subject)
	if err != nil || u == nil {
		t.Fatalf("load account: %v", err)
	}
	sess, err := h.session(u)
	if err != nil {
		t.Fatal(err)
	}
	// This is the exact key the account header reads.
	if sess.User.UserMetadata["full_name"] != "阿拉丁" {
		t.Fatalf("user_metadata.full_name missing: %+v", sess.User.UserMetadata)
	}
}

// TestProfileFallsBackToEmail: with no nickname the header must show the email,
// not an empty string.
func TestProfileFallsBackToEmail(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)

	u, err := h.users.GetUserByID(reqCtx(), claims.Subject)
	if err != nil || u == nil {
		t.Fatalf("load account: %v", err)
	}
	sess, err := h.session(u)
	if err != nil {
		t.Fatal(err)
	}
	if sess.User.UserMetadata["full_name"] != "a@example.com" {
		t.Fatalf("expected the email as the fallback name: %+v", sess.User.UserMetadata)
	}
}

// TestProfileRejectsUnsafeAvatar: the URL is rendered as an image source, so a
// script-bearing scheme must never be stored.
func TestProfileRejectsUnsafeAvatar(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)

	for _, bad := range []string{"javascript:alert(1)", "data:image/png;base64,AAAA", "not a url"} {
		body, _ := json.Marshal(map[string]string{"avatarUrl": bad})
		out := profileRequest(h, claims, string(body))
		if out.Code != http.StatusBadRequest {
			t.Fatalf("avatar %q got %d, want 400", bad, out.Code)
		}
	}
	out := profileRequest(h, claims, `{"avatarUrl":"https://example.com/a.png"}`)
	if out.Code != http.StatusOK {
		t.Fatalf("https avatar got %d: %s", out.Code, out.Body.String())
	}
}

// TestProfileNameValidation
func TestProfileNameValidation(t *testing.T) {
	if msg := validateDisplayName(""); msg != "" {
		t.Fatalf("an empty name means 'use the email' and must be allowed: %q", msg)
	}
	if msg := validateDisplayName(strings.Repeat("x", maxDisplayNameLen+1)); msg == "" {
		t.Fatal("over-long name accepted")
	}
	if msg := validateDisplayName("bad\x00name"); msg == "" {
		t.Fatal("control character accepted")
	}
	if msg := validateDisplayName("a\nb"); msg == "" {
		t.Fatal("newline accepted")
	}
}

// TestDeleteLibraryKeepsAccount: "delete all books" must not delete the account.
func TestDeleteLibraryKeepsAccount(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)

	req := httptest.NewRequest("DELETE", "/api/user/library", nil)
	req = req.WithContext(WithClaims(req.Context(), claims))
	out := httptest.NewRecorder()
	h.DeleteLibraryFor(out, req, claims.Subject)
	if out.Code != http.StatusOK {
		t.Fatalf("delete library got %d: %s", out.Code, out.Body.String())
	}
	if r := post(h.Login, "/api/auth",
		`{"email":"a@example.com","password":"hunter2hunter2"}`); r.Code != http.StatusOK {
		t.Fatalf("the account was destroyed by 'delete library': %d", r.Code)
	}
}

// TestDeleteAccountForIsIdempotent: the button carries no body, so a retry after
// a lost response must not surface an error.
func TestDeleteAccountForIsIdempotent(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)

	del := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("DELETE", "/api/user/delete", nil)
		req = req.WithContext(WithClaims(req.Context(), claims))
		out := httptest.NewRecorder()
		h.DeleteAccountFor(out, req, claims.Subject)
		return out
	}
	if r := del(); r.Code != http.StatusOK {
		t.Fatalf("first delete got %d: %s", r.Code, r.Body.String())
	}
	if r := del(); r.Code != http.StatusOK {
		t.Fatalf("second delete should be a no-op, got %d: %s", r.Code, r.Body.String())
	}
	// The account really is gone.
	if r := post(h.Login, "/api/auth",
		`{"email":"a@example.com","password":"hunter2hunter2"}`); r.Code != http.StatusUnauthorized {
		t.Fatalf("deleted account can still log in: %d", r.Code)
	}
}
