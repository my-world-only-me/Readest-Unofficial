package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"encoding/json"

	"readestsync/internal/store"
)

// newDeviceHandler wires a handler with an in-memory store.
func newDeviceHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	h := newTestHandlerAllowRegister(t)
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	h.AttachDeviceCodeStore(ms)
	h.SetPublicBaseURL("https://sync.example.com")
	claims := registerAndClaims(t, h)
	tok, err := h.svc.IssueToken(claims.Subject, "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return h, tok
}

// TestDeviceGrantRoundTrip is the whole RFC 8628 flow: the device asks for a code,
// the owner approves it, the device polls and gets a token.
func TestDeviceGrantRoundTrip(t *testing.T) {
	h, tok := newDeviceHandler(t)

	// 1. Device asks for a code.
	rec := httptest.NewRecorder()
	h.DeviceCode(rec, httptest.NewRequest("POST", "/api/auth/device/code", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("device/code got %d: %s", rec.Code, rec.Body.String())
	}
	var issued struct {
		DeviceCode   string `json:"device_code"`
		UserCode     string `json:"user_code"`
		Verification string `json:"verification_uri"`
		ExpiresIn    int    `json:"expires_in"`
		Interval     int    `json:"interval"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.DeviceCode == "" || issued.UserCode == "" {
		t.Fatalf("incomplete response: %s", rec.Body.String())
	}
	// The code is grouped XXXX-XXXX and uses consonants only.
	if len(issued.UserCode) != 9 || issued.UserCode[4] != '-' {
		t.Fatalf("user_code = %q, want XXXX-XXXX", issued.UserCode)
	}
	for _, r := range strings.ReplaceAll(issued.UserCode, "-", "") {
		if strings.ContainsRune("AEIOU", r) {
			t.Fatalf("user_code contains a vowel: %q", issued.UserCode)
		}
	}
	if !strings.HasPrefix(issued.Verification, "https://sync.example.com") {
		t.Fatalf("verification_uri = %q", issued.Verification)
	}

	// 2. Polling before approval is authorization_pending.
	poll := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"device_code": issued.DeviceCode})
		req := httptest.NewRequest("POST", "/api/auth/device/token", strings.NewReader(string(body)))
		out := httptest.NewRecorder()
		h.DeviceToken(out, req)
		return out
	}
	if r := poll(); r.Code != http.StatusBadRequest {
		t.Fatalf("poll before approval got %d, want 400", r.Code)
	}

	// 3. The owner approves, in any case and with a space instead of the dash.
	claims, _ := h.svc.VerifyToken(tok)
	typed := strings.ToLower(strings.Replace(issued.UserCode, "-", " ", 1))
	body, _ := json.Marshal(map[string]string{"user_code": typed})
	req := httptest.NewRequest("POST", "/api/auth/device/approve", strings.NewReader(string(body)))
	req = req.WithContext(WithClaims(req.Context(), claims))
	arec := httptest.NewRecorder()
	h.DeviceApprove(arec, req)
	if arec.Code != http.StatusOK {
		t.Fatalf("approve sent %q got %d: %s", typed, arec.Code, arec.Body.String())
	}

	// 4. The device polls and receives a token.
	r := poll()
	if r.Code != http.StatusOK {
		t.Fatalf("poll after approval got %d: %s", r.Code, r.Body.String())
	}
	var granted struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &granted); err != nil {
		t.Fatal(err)
	}
	if granted.AccessToken == "" {
		t.Fatalf("no token issued: %s", r.Body.String())
	}
	if _, err := h.svc.VerifyToken(granted.AccessToken); err != nil {
		t.Fatalf("issued token does not verify: %v", err)
	}

	// 5. The grant is single-use: the code is consumed.
	if r2 := poll(); r2.Code == http.StatusOK {
		t.Fatal("the same device code minted a second token")
	}
}

// TestDeviceApproveRejectsUnknownCode
func TestDeviceApproveRejectsUnknownCode(t *testing.T) {
	h, tok := newDeviceHandler(t)
	claims, _ := h.svc.VerifyToken(tok)

	for _, code := range []string{"ZZZZ-ZZZZ", "nonsense", ""} {
		body, _ := json.Marshal(map[string]string{"user_code": code})
		req := httptest.NewRequest("POST", "/api/auth/device/approve", strings.NewReader(string(body)))
		req = req.WithContext(WithClaims(req.Context(), claims))
		rec := httptest.NewRecorder()
		h.DeviceApprove(rec, req)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Fatalf("code %q got %d, want 400 or 404", code, rec.Code)
		}
	}
}

// TestDeviceApproveRequiresAuth: approving without a session would let anyone
// claim a code they merely saw on a screen.
func TestDeviceApproveRequiresAuth(t *testing.T) {
	h, _ := newDeviceHandler(t)
	req := httptest.NewRequest("POST", "/api/auth/device/approve",
		strings.NewReader(`{"user_code":"BCDF-GHJK"}`))
	rec := httptest.NewRecorder()
	h.DeviceApprove(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
}

// TestDeviceDisabledWithoutStore: with no store the routes say so rather than
// handing out a code that can never be claimed.
func TestDeviceDisabledWithoutStore(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := httptest.NewRecorder()
	h.DeviceCode(rec, httptest.NewRequest("POST", "/api/auth/device/code", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
}

// TestNormalizeUserCode
func TestNormalizeUserCode(t *testing.T) {
	cases := map[string]string{
		"BCDF-GHJK":   "BCDF-GHJK",
		"bcdfghjk":    "BCDF-GHJK",
		"BCDF GHJK":   "BCDF-GHJK",
		" bcdf-ghjk ": "BCDF-GHJK",
		"BCDF-GHJ":    "", // too short
		"ABCD-EFGH":   "", // vowels are not in the alphabet
		"":            "",
	}
	for in, want := range cases {
		if got := normalizeUserCode(in); got != want {
			t.Fatalf("normalizeUserCode(%q) = %q, want %q", in, got, want)
		}
	}
}
