package auth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"readestsync/internal/store"
	"readestsync/internal/user"
)

// newTestHandler builds a handler over an in-memory store.
func newTestHandler(t *testing.T) *Handler {
	t.Helper()
	// A 600k-round PBKDF2 per test case would dominate the suite; the encoding
	// records its own iteration count, so lowering it here does not change the
	// code under test.
	user.SetIterationsForTest(1_000)
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	return NewHandler(NewService("test-secret"), ms, nil, false)
}

// newTestHandlerAllowRegister is newTestHandler with open registration.
func newTestHandlerAllowRegister(t *testing.T) *Handler {
	t.Helper()
	user.SetIterationsForTest(1_000)
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	return NewHandler(NewService("test-secret"), ms, nil, true)
}

func post(h func(http.ResponseWriter, *http.Request), path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

type loginResponse struct {
	AccessToken string `json:"access_token"`
	User        struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	} `json:"user"`
}

func TestTokenRoundTrip(t *testing.T) {
	svc := NewService("topsecret")
	tok, err := svc.IssueToken("u_abc", "a@b.com")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := svc.VerifyToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "u_abc" {
		t.Fatalf("subject = %q", claims.Subject)
	}
	if claims.Plan != PlanPro {
		t.Fatalf("plan = %q, want %q", claims.Plan, PlanPro)
	}
	if claims.Email != "a@b.com" {
		t.Fatalf("email = %q", claims.Email)
	}
}

// TestTokenRejectsWrongSecret: a token from another server must not verify.
func TestTokenRejectsWrongSecret(t *testing.T) {
	tok, _ := NewService("secret-a").IssueToken("u_abc", "")
	if _, err := NewService("secret-b").VerifyToken(tok); err == nil {
		t.Fatal("a token signed with a different secret must be rejected")
	}
}

// TestTokenRejectsAlgSwap: an HS512 token must not be accepted by an HS256
// verifier.
func TestTokenRejectsAlgSwap(t *testing.T) {
	svc := NewService("topsecret")
	// Forge a token with a different HMAC algorithm.
	forged := forgeHS512(t, "topsecret", "u_evil")
	if _, err := svc.VerifyToken(forged); err == nil {
		t.Fatal("a non-HS256 token must be rejected")
	}
}

func TestRegisterAndLogin(t *testing.T) {
	h := newTestHandlerAllowRegister(t)

	rec := post(h.Register, "/api/auth/register", `{"email":"A@Example.com ","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register got %d: %s", rec.Code, rec.Body.String())
	}
	var reg loginResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &reg); err != nil {
		t.Fatal(err)
	}
	if reg.AccessToken == "" || reg.User.ID == "" {
		t.Fatalf("register response incomplete: %s", rec.Body.String())
	}
	// The address is normalised on the way in.
	if reg.User.Email != "a@example.com" {
		t.Fatalf("email not normalised: %q", reg.User.Email)
	}

	// The same credentials log in, and land on the SAME account.
	rec2 := post(h.Login, "/api/auth", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("login got %d: %s", rec2.Code, rec2.Body.String())
	}
	var login loginResponse
	json.Unmarshal(rec2.Body.Bytes(), &login)
	if login.User.ID != reg.User.ID {
		t.Fatalf("login resolved a different account: %q vs %q", login.User.ID, reg.User.ID)
	}
}

func TestRegisterRejectsDuplicates(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	body := `{"email":"a@example.com","password":"hunter2hunter2"}`
	if rec := post(h.Register, "/api/auth/register", body); rec.Code != http.StatusOK {
		t.Fatalf("first register got %d", rec.Code)
	}
	if rec := post(h.Register, "/api/auth/register", body); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate register got %d, want 409", rec.Code)
	}
	// Case-insensitive duplicate.
	if rec := post(h.Register, "/api/auth/register", `{"email":"A@EXAMPLE.COM","password":"hunter2hunter2"}`); rec.Code != http.StatusConflict {
		t.Fatalf("case-variant register got %d, want 409", rec.Code)
	}
}

func TestRegisterValidation(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	cases := map[string]string{
		"no email":   `{"password":"hunter2hunter2"}`,
		"bad email":  `{"email":"nope","password":"hunter2hunter2"}`,
		"short pass": `{"email":"a@example.com","password":"short"}`,
		"empty body": `{}`,
	}
	for name, body := range cases {
		if rec := post(h.Register, "/api/auth/register", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d, want 400 (%s)", name, rec.Code, rec.Body.String())
		}
	}
}

// TestRegisterDisabledByDefault: a self-hosted server is not a public sign-up
// site, so registration is closed unless the operator opens it.
func TestRegisterDisabledByDefault(t *testing.T) {
	h := newTestHandler(t)
	rec := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("register on a closed server got %d, want 403", rec.Code)
	}
	// Claiming still works, so a fresh install can be set up.
	rec2 := post(h.Claim, "/api/auth/claim", `{"email":"owner@example.com","password":"hunter2hunter2"}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("claim got %d: %s", rec2.Code, rec2.Body.String())
	}
}

// TestClaimOnlyOnce: claiming closes behind the first account.
func TestClaimOnlyOnce(t *testing.T) {
	h := newTestHandler(t)
	if rec := post(h.Claim, "/api/auth/claim", `{"email":"owner@example.com","password":"hunter2hunter2"}`); rec.Code != http.StatusOK {
		t.Fatalf("first claim got %d", rec.Code)
	}
	if rec := post(h.Claim, "/api/auth/claim", `{"email":"other@example.com","password":"hunter2hunter2"}`); rec.Code != http.StatusConflict {
		t.Fatalf("second claim got %d, want 409", rec.Code)
	}
}

// TestLoginWrongPassword: the response must not reveal whether the account
// exists.
func TestLoginWrongPassword(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)

	rec := post(h.Login, "/api/auth", `{"email":"a@example.com","password":"wrongpassword"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password got %d", rec.Code)
	}
	rec2 := post(h.Login, "/api/auth", `{"email":"nobody@example.com","password":"hunter2hunter2"}`)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("unknown account got %d", rec2.Code)
	}
	// Identical bodies: enumerating accounts must not be possible.
	if rec.Body.String() != rec2.Body.String() {
		t.Fatalf("responses differ and leak account existence: %q vs %q",
			rec.Body.String(), rec2.Body.String())
	}
}

// TestConfigReportsSetupState drives the login screen: a fresh deployment must
// say it needs setting up.
func TestConfigReportsSetupState(t *testing.T) {
	h := newTestHandler(t)
	rec := httptest.NewRecorder()
	h.Config(rec, httptest.NewRequest("GET", "/api/auth/config", nil))
	if !strings.Contains(rec.Body.String(), `"needsSetup":true`) {
		t.Fatalf("fresh deployment should need setup: %s", rec.Body.String())
	}
	post(h.Claim, "/api/auth/claim", `{"email":"owner@example.com","password":"hunter2hunter2"}`)

	rec2 := httptest.NewRecorder()
	h.Config(rec2, httptest.NewRequest("GET", "/api/auth/config", nil))
	if !strings.Contains(rec2.Body.String(), `"needsSetup":false`) {
		t.Fatalf("claimed deployment should not need setup: %s", rec2.Body.String())
	}
	if !strings.Contains(rec2.Body.String(), `"allowRegistration":false`) {
		t.Fatalf("registration should report as closed: %s", rec2.Body.String())
	}
}

func TestChangePassword(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	var reg loginResponse
	json.Unmarshal(rec.Body.Bytes(), &reg)

	claims, err := h.svc.VerifyToken(reg.AccessToken)
	if err != nil {
		t.Fatal(err)
	}

	change := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/auth/password", strings.NewReader(body))
		req = req.WithContext(WithClaims(req.Context(), claims))
		r := httptest.NewRecorder()
		h.ChangePassword(r, req)
		return r
	}

	// A wrong current password must not change anything.
	if r := change(`{"currentPassword":"nope","newPassword":"newpassword1"}`); r.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password got %d", r.Code)
	}
	if r := change(`{"currentPassword":"hunter2hunter2","newPassword":"newpassword1"}`); r.Code != http.StatusOK {
		t.Fatalf("change got %d: %s", r.Code, r.Body.String())
	}
	// The old password stops working, the new one starts.
	if r := post(h.Login, "/api/auth", `{"email":"a@example.com","password":"hunter2hunter2"}`); r.Code != http.StatusUnauthorized {
		t.Fatalf("old password still works: %d", r.Code)
	}
	if r := post(h.Login, "/api/auth", `{"email":"a@example.com","password":"newpassword1"}`); r.Code != http.StatusOK {
		t.Fatalf("new password rejected: %d", r.Code)
	}
}

func TestDeleteAccount(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	var reg loginResponse
	json.Unmarshal(rec.Body.Bytes(), &reg)
	claims, _ := h.svc.VerifyToken(reg.AccessToken)

	del := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("DELETE", "/api/auth/account", strings.NewReader(body))
		req = req.WithContext(WithClaims(req.Context(), claims))
		r := httptest.NewRecorder()
		h.DeleteAccount(r, req)
		return r
	}
	// A token alone must not destroy an account.
	if r := del(`{"password":"wrong"}`); r.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password got %d", r.Code)
	}
	if r := del(`{"password":"hunter2hunter2"}`); r.Code != http.StatusOK {
		t.Fatalf("delete got %d: %s", r.Code, r.Body.String())
	}
	// The account is gone, so login fails and the old token resolves to nothing.
	if r := post(h.Login, "/api/auth", `{"email":"a@example.com","password":"hunter2hunter2"}`); r.Code != http.StatusUnauthorized {
		t.Fatalf("deleted account can still log in: %d", r.Code)
	}
	meReq := httptest.NewRequest("GET", "/api/auth/me", nil)
	meReq = meReq.WithContext(WithClaims(meReq.Context(), claims))
	meRec := httptest.NewRecorder()
	h.Me(meRec, meReq)
	if meRec.Code != http.StatusUnauthorized {
		t.Fatalf("a token for a deleted account must be rejected, got %d", meRec.Code)
	}
}

// TestMeReportsMissingAccount is the revocation path: a still-valid token whose
// account was deleted must stop working.
func TestMeReportsMissingAccount(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	tok, _ := h.svc.IssueToken("u_does_not_exist", "ghost@example.com")
	claims, _ := h.svc.VerifyToken(tok)
	req := httptest.NewRequest("GET", "/api/auth/me", nil)
	req = req.WithContext(WithClaims(req.Context(), claims))
	rec := httptest.NewRecorder()
	h.Me(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
}

// TestTwoAccountsAreDistinct pins the point of the whole change: two accounts
// must get different data namespaces.
func TestTwoAccountsAreDistinct(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	recA := post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	recB := post(h.Register, "/api/auth/register", `{"email":"b@example.com","password":"hunter2hunter2"}`)
	var a, b loginResponse
	json.Unmarshal(recA.Body.Bytes(), &a)
	json.Unmarshal(recB.Body.Bytes(), &b)
	if a.User.ID == b.User.ID {
		t.Fatal("two accounts share an id")
	}
	claimsA, _ := h.svc.VerifyToken(a.AccessToken)
	claimsB, _ := h.svc.VerifyToken(b.AccessToken)
	if claimsA.Subject == claimsB.Subject {
		t.Fatalf("two accounts share a token subject: %q", claimsA.Subject)
	}
}

func TestHelpers(t *testing.T) {
	if got := fmt.Sprint(user.MinPasswordLen); got == "" {
		t.Fatal("unreachable")
	}
}
