package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// gotrueSession is the shape supabase-js parses out of /auth/v1/token.
type gotrueSession struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	ExpiresAt    int64  `json:"expires_at"`
	RefreshToken string `json:"refresh_token"`
	User         struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Role  string `json:"role"`
		Aud   string `json:"aud"`
	} `json:"user"`
}

func gotruePost(h http.HandlerFunc, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// TestGoTruePasswordGrant is the login the stock client actually performs:
// supabase-js posts to /auth/v1/token?grant_type=password.
func TestGoTruePasswordGrant(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	if rec := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`); rec.Code != http.StatusOK {
		t.Fatalf("register %d", rec.Code)
	}

	rec := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=password",
		`{"email":"a@example.com","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("token grant got %d: %s", rec.Code, rec.Body.String())
	}
	var sess gotrueSession
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil {
		t.Fatalf("response is not a session: %s", rec.Body.String())
	}
	if sess.AccessToken == "" || sess.RefreshToken == "" {
		t.Fatalf("session missing tokens: %s", rec.Body.String())
	}
	if sess.TokenType != "bearer" {
		t.Fatalf("token_type = %q", sess.TokenType)
	}
	if sess.ExpiresIn <= 0 || sess.ExpiresAt <= 0 {
		t.Fatalf("session missing expiry: %+v", sess)
	}
	if sess.User.ID == "" || sess.User.Email != "a@example.com" {
		t.Fatalf("session missing user: %+v", sess.User)
	}
	// supabase-js requires these two claims on the user object.
	if sess.User.Role != "authenticated" || sess.User.Aud != "authenticated" {
		t.Fatalf("user role/aud wrong: %+v", sess.User)
	}
	// The access token must be one this server accepts.
	if _, err := h.svc.VerifyToken(sess.AccessToken); err != nil {
		t.Fatalf("issued access token does not verify: %v", err)
	}
}

// TestGoTruePasswordGrantRejectsBadCredentials: GoTrue's own error code, and no
// hint about whether the account exists.
func TestGoTruePasswordGrantRejectsBadCredentials(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)

	wrongPass := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=password",
		`{"email":"a@example.com","password":"nopenopenope"}`)
	noAccount := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=password",
		`{"email":"ghost@example.com","password":"nopenopenope"}`)

	if wrongPass.Code != http.StatusBadRequest || noAccount.Code != http.StatusBadRequest {
		t.Fatalf("codes %d / %d, want 400 both", wrongPass.Code, noAccount.Code)
	}
	if wrongPass.Body.String() != noAccount.Body.String() {
		t.Fatalf("responses leak account existence:\n%s\n%s",
			wrongPass.Body.String(), noAccount.Body.String())
	}
	if !strings.Contains(wrongPass.Body.String(), "invalid_grant") {
		t.Fatalf("expected invalid_grant: %s", wrongPass.Body.String())
	}
}

// TestGoTrueRefreshGrant: the client spends its refresh token to renew.
func TestGoTrueRefreshGrant(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	rec := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=password",
		`{"email":"a@example.com","password":"hunter2hunter2"}`)
	var sess gotrueSession
	json.Unmarshal(rec.Body.Bytes(), &sess)

	rec2 := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=refresh_token",
		`{"refresh_token":"`+sess.RefreshToken+`"}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("refresh got %d: %s", rec2.Code, rec2.Body.String())
	}
	var renewed gotrueSession
	json.Unmarshal(rec2.Body.Bytes(), &renewed)
	if renewed.AccessToken == "" {
		t.Fatalf("refresh returned no access token: %s", rec2.Body.String())
	}
	if _, err := h.svc.VerifyToken(renewed.AccessToken); err != nil {
		t.Fatalf("renewed access token does not verify: %v", err)
	}
}

// TestRefreshTokenIsNotAnAccessToken: the two credentials must not be
// interchangeable, or a stored refresh token would also open the API.
func TestRefreshTokenIsNotAnAccessToken(t *testing.T) {
	svc := NewService("secret")
	refresh, err := svc.IssueRefreshToken("u_abc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyToken(refresh); err == nil {
		t.Fatal("a refresh token was accepted as an access token")
	}

	access, err := svc.IssueToken("u_abc", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyRefreshToken(access); err == nil {
		t.Fatal("an access token was accepted as a refresh token")
	}
}

// TestGoTrueRefreshRejectsDeletedAccount: deleting an account must end its
// session, even for a still-valid refresh token.
func TestGoTrueRefreshRejectsDeletedAccount(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	var reg loginResponse
	json.Unmarshal(rec.Body.Bytes(), &reg)

	tok := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=password",
		`{"email":"a@example.com","password":"hunter2hunter2"}`)
	var sess gotrueSession
	json.Unmarshal(tok.Body.Bytes(), &sess)

	// Delete the account through the regular endpoint.
	claims, _ := h.svc.VerifyToken(reg.AccessToken)
	del := httptest.NewRequest("DELETE", "/api/auth/account",
		strings.NewReader(`{"password":"hunter2hunter2"}`))
	del = del.WithContext(WithClaims(del.Context(), claims))
	delRec := httptest.NewRecorder()
	h.DeleteAccount(delRec, del)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete got %d: %s", delRec.Code, delRec.Body.String())
	}

	rec2 := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=refresh_token",
		`{"refresh_token":"`+sess.RefreshToken+`"}`)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("refresh after deletion got %d, want 400", rec2.Code)
	}
}

// TestGoTrueUnsupportedGrant: an unknown grant is reported, not crashed on.
func TestGoTrueUnsupportedGrant(t *testing.T) {
	h := newTestHandler(t)
	rec := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=implicit", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "unsupported_grant_type") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

// TestGoTrueGrantInBody: supabase-js has shipped both shapes; the grant may
// arrive in the body instead of the query.
func TestGoTrueGrantInBody(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	rec := gotruePost(h.GoTrueToken, "/auth/v1/token",
		`{"grant_type":"password","email":"a@example.com","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("body grant got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestGoTrueUserEndpoint: supabase-js reads /auth/v1/user to resolve the session.
func TestGoTrueUserEndpoint(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	var reg loginResponse
	json.Unmarshal(rec.Body.Bytes(), &reg)

	claims, _ := h.svc.VerifyToken(reg.AccessToken)
	req := httptest.NewRequest("GET", "/auth/v1/user", nil)
	req.Header.Set("Authorization", "Bearer "+reg.AccessToken)
	req = req.WithContext(WithClaims(req.Context(), claims))
	out := httptest.NewRecorder()
	h.GoTrueUser(out, req)
	if out.Code != http.StatusOK {
		t.Fatalf("user got %d: %s", out.Code, out.Body.String())
	}
	var u struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	json.Unmarshal(out.Body.Bytes(), &u)
	if u.ID != reg.User.ID || u.Email != "a@example.com" || u.Role != "authenticated" {
		t.Fatalf("user object wrong: %s", out.Body.String())
	}
}

// TestGoTrueUserRequiresToken
func TestGoTrueUserRequiresToken(t *testing.T) {
	h := newTestHandler(t)
	rec := httptest.NewRecorder()
	h.GoTrueUser(rec, httptest.NewRequest("GET", "/auth/v1/user", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
	// The error must be in GoTrue's shape, not this server's own envelope.
	if !strings.Contains(rec.Body.String(), "invalid_jwt") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

// TestGoTrueSignupDisabledByDefault mirrors the /api/auth/register policy.
func TestGoTrueSignupDisabledByDefault(t *testing.T) {
	h := newTestHandler(t)
	rec := gotruePost(h.GoTrueSignup, "/auth/v1/signup",
		`{"email":"a@example.com","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "signup_disabled") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

// TestGoTrueSignupWhenOpen: with registration on, the client's sign-up returns
// a usable session immediately (email confirmation is off).
func TestGoTrueSignupWhenOpen(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := gotruePost(h.GoTrueSignup, "/auth/v1/signup",
		`{"email":"new@example.com","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	var sess gotrueSession
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil || sess.AccessToken == "" {
		t.Fatalf("signup returned no session: %s", rec.Body.String())
	}
	if _, err := h.svc.VerifyToken(sess.AccessToken); err != nil {
		t.Fatalf("signup token does not verify: %v", err)
	}
}

// TestGoTrueSettings: the client reads settings to decide what to show.
func TestGoTrueSettings(t *testing.T) {
	h := newTestHandler(t)
	rec := httptest.NewRecorder()
	h.GoTrueSettings(rec, httptest.NewRequest("GET", "/auth/v1/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	var s struct {
		DisableSignup bool `json:"disable_signup"`
	}
	json.Unmarshal(rec.Body.Bytes(), &s)
	if !s.DisableSignup {
		t.Fatalf("settings claim signup is open: %s", rec.Body.String())
	}
}

// TestGoTrueUpdateUserPassword: supabase-js's updateUser writes here.
func TestGoTrueUpdateUserPassword(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	var reg loginResponse
	json.Unmarshal(rec.Body.Bytes(), &reg)
	claims, _ := h.svc.VerifyToken(reg.AccessToken)

	req := httptest.NewRequest("PUT", "/auth/v1/user",
		strings.NewReader(`{"password":"newpassword1"}`))
	req = req.WithContext(WithClaims(req.Context(), claims))
	out := httptest.NewRecorder()
	h.GoTrueUser(out, req)
	if out.Code != http.StatusOK {
		t.Fatalf("update got %d: %s", out.Code, out.Body.String())
	}
	// The new password works through the GoTrue grant.
	login := gotruePost(h.GoTrueToken, "/auth/v1/token?grant_type=password",
		`{"email":"a@example.com","password":"newpassword1"}`)
	if login.Code != http.StatusOK {
		t.Fatalf("new password rejected: %d %s", login.Code, login.Body.String())
	}
}
