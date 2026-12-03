package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"readestsync/internal/typecho"
)

// TestPasswordChangeOnBlogAccountExplainsItself: an account created from the blog
// carries no local password. Saying "current password is incorrect" would make
// the user believe the password they know is wrong, when the real answer is that
// the blog owns it.
func TestPasswordChangeOnBlogAccountExplainsItself(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	// An account with no local password, as resolveBlogAccount creates one.
	blogUser := &typecho.User{UID: 1, Name: "blogger", Email: "blog@example.com"}
	acct, err := h.resolveBlogAccount(reqCtx(), blogUser)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := h.svc.VerifyToken(mustIssue(t, h, acct.ID, acct.Email))
	if err != nil {
		t.Fatal(err)
	}

	rec := changePassword(h, claims, `{"currentPassword":"anything","newPassword":"newpassword123"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "blog") {
		t.Fatalf("the reason does not mention the blog: %s", rec.Body.String())
	}
}

// TestPasswordChangeStillRequiresCurrentPassword for a normal account.
func TestPasswordChangeStillRequiresCurrentPassword(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)

	rec := changePassword(h, claims, `{"currentPassword":"wrong","newPassword":"newpassword123"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
	// And the right one succeeds.
	rec = changePassword(h, claims, `{"currentPassword":"hunter2hunter2","newPassword":"newpassword123"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
}

func mustIssue(t *testing.T, h *Handler, sub, email string) string {
	t.Helper()
	tok, err := h.svc.IssueToken(sub, email)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func changePassword(h *Handler, claims *Claims, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/auth/password", strings.NewReader(body))
	req = req.WithContext(WithClaims(req.Context(), claims))
	rec := httptest.NewRecorder()
	h.ChangePassword(rec, req)
	return rec
}
