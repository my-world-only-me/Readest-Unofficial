package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAPIKeyGateDisabledByDefault: with no key configured the header is ignored,
// which is what makes the client's optional "Supabase anon key" field blank.
func TestAPIKeyGateDisabledByDefault(t *testing.T) {
	g := NewAPIKeyGate("")
	if g.Enabled() {
		t.Fatal("an empty key must disable the gate")
	}
	reached := false
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/auth/config", nil))
	if !reached {
		t.Fatal("the request was blocked although no key is configured")
	}
}

// TestAPIKeyGateRequiresTheKey: once configured, a missing key is refused in the
// shape supabase-js understands.
func TestAPIKeyGateRequiresTheKey(t *testing.T) {
	g := NewAPIKeyGate("anon-key-123")
	if !g.Enabled() {
		t.Fatal("a configured key must enable the gate")
	}
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/sync", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing key got %d, want 401", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Fatal("expected an explanatory body")
	}
}

// TestAPIKeyGateAcceptsCorrectKey
func TestAPIKeyGateAcceptsCorrectKey(t *testing.T) {
	g := NewAPIKeyGate("anon-key-123")
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/api/sync", nil)
	req.Header.Set("apikey", "anon-key-123")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("correct key got %d, want 200", rec.Code)
	}
}

// TestAPIKeyGateRejectsWrongKey
func TestAPIKeyGateRejectsWrongKey(t *testing.T) {
	g := NewAPIKeyGate("anon-key-123")
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest("GET", "/api/sync", nil)
	req.Header.Set("apikey", "wrong-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key got %d, want 401", rec.Code)
	}
}

// TestAPIKeyGateLetsPreflightThrough: a CORS preflight never carries the header
// by design; blocking it would make every real request fail before it is even
// attempted.
func TestAPIKeyGateLetsPreflightThrough(t *testing.T) {
	g := NewAPIKeyGate("anon-key-123")
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("OPTIONS", "/auth/v1/token", nil))
	if rec.Code == http.StatusUnauthorized {
		t.Fatal("a preflight must not be refused for a missing key")
	}
}

// TestAPIKeyGateAcceptsBearerFallback: supabase-js sends the key as a bearer on
// unauthenticated /auth/v1 calls.
func TestAPIKeyGateAcceptsBearerFallback(t *testing.T) {
	g := NewAPIKeyGate("anon-key-123")
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("POST", "/auth/v1/token?grant_type=password", nil)
	req.Header.Set("Authorization", "Bearer anon-key-123")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer-carried key got %d, want 200", rec.Code)
	}
}
