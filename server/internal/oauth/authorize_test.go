package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// handlerWithProviders builds a handler with one fully-configured provider, so it
// counts as enabled (a partial config is treated as unconfigured).
func handlerWithProviders(t *testing.T, name string) *Handler {
	t.Helper()
	return NewHandler(map[string]Config{
		name: {
			ClientID:     "cid",
			ClientSecret: "secret",
			RedirectURL:  "https://sync.example.com/api/auth/oauth/" + name + "/callback",
			IssuerURL:    "https://idp.example.com",
		},
	}, nil, nil, "https://sync.example.com")
}

// TestSupabaseAuthorizeRedirectsToStart: supabase-js navigates to
// /auth/v1/authorize?provider=oidc&redirect_to=…, so standing in for Supabase
// means answering that URL. It rewrites into the flow Start already owns rather
// than duplicating it.
func TestSupabaseAuthorizeRedirectsToStart(t *testing.T) {
	h := handlerWithProviders(t, "oidc")

	req := httptest.NewRequest("GET",
		"/auth/v1/authorize?provider=oidc&redirect_to="+
			"readest%3A%2F%2Fauth%2Fcallback&code_challenge=abc", nil)
	rec := httptest.NewRecorder()
	h.SupabaseAuthorize(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("got %d, want 302: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/api/auth/oauth/oidc/start") {
		t.Fatalf("Location = %q, want the oidc start path", loc)
	}
	// The client's redirect_to must survive as `redirect`; Start only honours it
	// after its own same-origin/deep-link check.
	if !strings.Contains(loc, "redirect=") {
		t.Fatalf("redirect parameter lost: %q", loc)
	}
	// Extra supabase-js parameters are forwarded, not dropped.
	if !strings.Contains(loc, "code_challenge=abc") {
		t.Fatalf("code_challenge dropped: %q", loc)
	}
}

// TestSupabaseAuthorizeRequiresProvider
func TestSupabaseAuthorizeRequiresProvider(t *testing.T) {
	h := handlerWithProviders(t, "oidc")
	rec := httptest.NewRecorder()
	h.SupabaseAuthorize(rec, httptest.NewRequest("GET", "/auth/v1/authorize", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

// TestSupabaseAuthorizeFallsBackToOIDC is the behaviour the client depends on.
//
// Readest renders four fixed buttons (Google, Apple, GitHub, Discord) that a
// deployment cannot change. A self-hosted instance normally has none of them
// configured, so forwarding the requested name would 404 every button and leave
// the user with no way to sign in. Any unconfigured provider is served by the
// generic `oidc` one instead.
func TestSupabaseAuthorizeFallsBackToOIDC(t *testing.T) {
	h := handlerWithProviders(t, "oidc")

	for _, requested := range []string{"google", "apple", "github", "discord"} {
		rec := httptest.NewRecorder()
		h.SupabaseAuthorize(rec,
			httptest.NewRequest("GET", "/auth/v1/authorize?provider="+requested, nil))
		if rec.Code != http.StatusFound {
			t.Fatalf("%s: got %d, want 302", requested, rec.Code)
		}
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "/oauth/oidc/start") {
			t.Fatalf("%s should fall back to oidc, got %q", requested, loc)
		}
	}
}

// TestSupabaseAuthorizeKeepsConfiguredProvider: a provider that IS configured must
// not be hijacked by the fallback, or an installation with real Google credentials
// would silently send users to its own IdP instead.
func TestSupabaseAuthorizeKeepsConfiguredProvider(t *testing.T) {
	h := NewHandler(map[string]Config{
		"google": {
			ClientID:     "cid",
			ClientSecret: "secret",
			RedirectURL:  "https://sync.example.com/api/auth/oauth/google/callback",
		},
		"oidc": {
			ClientID:     "cid2",
			ClientSecret: "secret2",
			RedirectURL:  "https://sync.example.com/api/auth/oauth/oidc/callback",
			IssuerURL:    "https://idp.example.com",
		},
	}, nil, nil, "https://sync.example.com")

	rec := httptest.NewRecorder()
	h.SupabaseAuthorize(rec, httptest.NewRequest("GET", "/auth/v1/authorize?provider=google", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("got %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "/oauth/google/start") {
		t.Fatalf("a configured provider must keep its own flow, got %q", loc)
	}
}

// TestSupabaseAuthorizeWithoutOIDCIsExplicit: with nothing configured there is no
// flow to fall back to, and a redirect that cannot complete is worse than a clear
// error.
func TestSupabaseAuthorizeWithoutOIDCIsExplicit(t *testing.T) {
	h := NewHandler(nil, nil, nil, "")
	rec := httptest.NewRecorder()
	h.SupabaseAuthorize(rec, httptest.NewRequest("GET", "/auth/v1/authorize?provider=google", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
}
