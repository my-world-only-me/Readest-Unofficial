package auth

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"readestsync/internal/ratelimit"
	"readestsync/internal/store"
	"readestsync/internal/user"
)

// newLimitedHandler builds a handler with the brute-force limiter enabled.
func newLimitedHandler(t *testing.T, allowRegistration bool) *Handler {
	t.Helper()
	user.SetIterationsForTest(1_000)
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	limiter := ratelimit.NewLoginLimiter(3, 15*time.Minute, time.Hour)
	return NewHandler(NewService("test-secret"), ms, limiter, allowRegistration)
}

func TestLoginRejectsBadJSON(t *testing.T) {
	h := newLimitedHandler(t, false)
	rec := post(h.Login, "/api/auth", `{not json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

func TestLoginRequiresBothFields(t *testing.T) {
	h := newLimitedHandler(t, false)
	for _, body := range []string{`{}`, `{"email":"a@example.com"}`, `{"password":"hunter2hunter2"}`} {
		if rec := post(h.Login, "/api/auth", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s got %d, want 400", body, rec.Code)
		}
	}
}

// TestLoginLockout: three consecutive failures lock the identity, and the lock
// holds even once the right password arrives.
func TestLoginLockout(t *testing.T) {
	h := newLimitedHandler(t, true)
	post(h.Register, "/api/auth/register", `{"email":"a@example.com","password":"hunter2hunter2"}`)

	for i := 0; i < 3; i++ {
		rec := post(h.Login, "/api/auth", `{"email":"a@example.com","password":"wrongpassword"}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d got %d, want 401", i, rec.Code)
		}
	}
	// Locked now: even the correct password is refused, with Retry-After.
	rec := post(h.Login, "/api/auth", `{"email":"a@example.com","password":"hunter2hunter2"}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked login got %d, want 429: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("429 must carry Retry-After")
	}
	var body struct {
		Code string `json:"code"`
	}
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Code != "LOCKED" {
		t.Fatalf("code = %q, want LOCKED", body.Code)
	}
}

// TestLockoutDoesNotLeakPasswordState: a locked-out request must not tell the
// caller whether the account exists.
func TestLockoutDoesNotLeakPasswordState(t *testing.T) {
	h := newLimitedHandler(t, false)
	// No account at all; the limiter still locks the identity.
	for i := 0; i < 3; i++ {
		post(h.Login, "/api/auth", `{"email":"ghost@example.com","password":"wrongpassword"}`)
	}
	rec := post(h.Login, "/api/auth", `{"email":"ghost@example.com","password":"anypassword"}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d, want 429", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "invalid email or password") {
		t.Fatalf("lock response leaks credential state: %s", rec.Body.String())
	}
}
