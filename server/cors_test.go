package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPreflightAllowsSupabaseHeaders is the regression test for a real
// production failure: a Tauri build's login was refused by the WebView with
// "Failed to fetch" because supabase-js sends apikey / x-client-info /
// x-supabase-api-version, and the preflight response did not list them. The
// server answered every curl perfectly while the app could not sign in at all.
func TestPreflightAllowsSupabaseHeaders(t *testing.T) {
	handler := corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("a preflight must not reach the handler")
	}))

	req := httptest.NewRequest("OPTIONS", "/auth/v1/token?grant_type=password", nil)
	req.Header.Set("Origin", "http://tauri.localhost")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight got %d, want 204", rec.Code)
	}
	allowed := strings.ToLower(rec.Header().Get("Access-Control-Allow-Headers"))
	// Every header supabase-js actually sends.
	for _, want := range []string{
		"authorization",
		"content-type",
		"apikey",
		"x-client-info",
		"x-supabase-api-version",
	} {
		if !strings.Contains(allowed, want) {
			t.Fatalf("preflight does not allow %q; the browser will block the request\nallow-headers: %s",
				want, allowed)
		}
	}
	// The origin must be echoed verbatim, not "*", so a WebView accepts it.
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://tauri.localhost" {
		t.Fatalf("allow-origin = %q, want the caller's origin", got)
	}
	if rec.Header().Get("Access-Control-Max-Age") == "" {
		t.Fatal("preflight result is not cacheable; every request will pay an extra round trip")
	}
}

// TestPreflightAllowsOurOwnHeaders covers the server's own API surface.
func TestPreflightAllowsOurOwnHeaders(t *testing.T) {
	handler := corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest("OPTIONS", "/api/sync", nil)
	req.Header.Set("Origin", "https://read.example.com")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	allowed := strings.ToLower(rec.Header().Get("Access-Control-Allow-Headers"))
	for _, want := range []string{"authorization", "x-device-id", "content-type"} {
		if !strings.Contains(allowed, want) {
			t.Fatalf("preflight does not allow %q", want)
		}
	}
}

// TestActualRequestPassesThrough: a non-preflight request must reach the
// handler and still carry the CORS headers.
func TestActualRequestPassesThrough(t *testing.T) {
	reached := false
	handler := corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("POST", "/auth/v1/token", nil)
	req.Header.Set("Origin", "http://tauri.localhost")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !reached {
		t.Fatal("the request did not reach the handler")
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "http://tauri.localhost" {
		t.Fatalf("missing allow-origin on a real response")
	}
}

// TestNoOriginStillAnswers: a non-browser client gets a usable response.
func TestNoOriginStillAnswers(t *testing.T) {
	handler := corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/auth/v1/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("no-origin request should be allowed as *")
	}
}
