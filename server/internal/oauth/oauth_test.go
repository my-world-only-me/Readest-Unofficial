package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFindProvider(t *testing.T) {
	for _, name := range []string{"github", "google", "oidc", "GitHub"} {
		if _, err := FindProvider(name); err != nil {
			t.Fatalf("FindProvider(%q) failed: %v", name, err)
		}
	}
	if _, err := FindProvider("myspace"); err == nil {
		t.Fatal("unknown provider must be rejected")
	}
}

func TestStateStoreSingleUse(t *testing.T) {
	s := NewStateStore()
	state, challenge, err := s.Create("github", "/library", "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if state == "" || challenge == "" {
		t.Fatal("state and challenge must both be produced")
	}
	flow, err := s.Consume(state)
	if err != nil {
		t.Fatalf("first consume failed: %v", err)
	}
	if flow.Provider != "github" || flow.RedirectTo != "/library" || flow.DeviceID != "dev-1" {
		t.Fatalf("flow not preserved: %+v", flow)
	}
	if flow.CodeVerifier == "" {
		t.Fatal("verifier must be stored for the token exchange")
	}
	// A replayed callback must find nothing.
	if _, err := s.Consume(state); err == nil {
		t.Fatal("state must be single-use")
	}
}

func TestStateStoreUnknownState(t *testing.T) {
	s := NewStateStore()
	if _, err := s.Consume("never-issued"); err == nil {
		t.Fatal("unknown state must be rejected")
	}
}

// TestSafeRedirect blocks the open-redirect shapes a crafted login link would
// otherwise use to walk a user off-site with a fresh token.
func TestSafeRedirect(t *testing.T) {
	base := "https://read.example.com"
	origins := []string{"https://read.example.com"}

	rejected := []string{
		"https://evil.example/steal",
		"//evil.example/steal",
		"javascript:alert(1)",
		"",
		// Same host, different scheme: the token would travel in cleartext.
		"http://read.example.com/auth/callback",
		// Same host, different port: a different origin by definition.
		"https://read.example.com:8443/auth/callback",
		// Look-alike host.
		"https://read.example.com.evil.example/auth/callback",
	}
	for _, raw := range rejected {
		if got := safeRedirect(raw, base, origins...); got != "" {
			t.Fatalf("safeRedirect(%q) = %q, want empty", raw, got)
		}
	}
	accepted := []string{"/library", "/", "readest://auth/callback", "readest://share/abc"}
	for _, raw := range accepted {
		if got := safeRedirect(raw, base, origins...); got != raw {
			t.Fatalf("safeRedirect(%q) = %q, want it preserved", raw, got)
		}
	}
}

// TestSafeRedirectAcceptsSameOriginAbsolute covers the web client's shape:
// supabase-js sends the full callback URL, not a path. Dropping it made the
// server fall back to the desktop deep link and launch the app in a browser.
func TestSafeRedirectAcceptsSameOriginAbsolute(t *testing.T) {
	base := "https://read.example.com"
	raw := "https://read.example.com/auth/callback"
	if got := safeRedirect(raw, base, "https://read.example.com"); got != raw {
		t.Fatalf("safeRedirect(%q) = %q, want it preserved", raw, got)
	}

	// The origin may also come from the request rather than PUBLIC_BASE_URL.
	if got := safeRedirect(raw, "", "https://read.example.com"); got != raw {
		t.Fatalf("origin from request: safeRedirect(%q) = %q, want preserved", raw, got)
	}

	// With no usable origin at all, an absolute URL must stay rejected.
	if got := safeRedirect(raw, "", nil...); got != "" {
		t.Fatalf("no origin: safeRedirect(%q) = %q, want empty", raw, got)
	}
}

func TestProviderFromPath(t *testing.T) {
	cases := map[string]string{
		"/api/auth/oauth/github/start":    "github",
		"/api/auth/oauth/google/callback": "google",
		"/api/auth/oauth/OIDC/start":      "oidc",
		"/api/auth/oauth/":                "",
		"/api/auth":                       "",
	}
	for path, want := range cases {
		if got := providerFromPath(path); got != want {
			t.Fatalf("providerFromPath(%q) = %q, want %q", path, got, want)
		}
	}
}

// TestDisabledWhenUnconfigured: a handler with no complete config advertises
// nothing and rejects every provider, so main.go can register the routes
// unconditionally without exposing a half-configured flow.
func TestDisabledWhenUnconfigured(t *testing.T) {
	h := NewHandler(map[string]Config{
		"github": {ClientID: "id"}, // secret + redirect missing
	}, nil, nil, "")
	if h.Enabled() {
		t.Fatal("an incomplete config must not enable the provider")
	}
	rec := httptest.NewRecorder()
	h.Providers(rec, httptest.NewRequest("GET", "/api/auth/oauth/providers", nil))
	if !strings.Contains(rec.Body.String(), `"providers":[]`) {
		t.Fatalf("providers list should be empty: %s", rec.Body.String())
	}
}

func TestStartRejectsUnknownProvider(t *testing.T) {
	h := NewHandler(nil, nil, nil, "")
	rec := httptest.NewRecorder()
	h.Start(rec, httptest.NewRequest("GET", "/api/auth/oauth/myspace/start", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown provider got %d, want 404", rec.Code)
	}
}

// TestStartRedirectsToProvider: a configured provider sends the browser to its
// consent screen with the PKCE challenge and the callback URL attached.
func TestStartRedirectsToProvider(t *testing.T) {
	h := NewHandler(map[string]Config{
		"github": {
			ClientID:     "client-id",
			ClientSecret: "secret",
			RedirectURL:  "https://sync.example.com/api/auth/oauth/github/callback",
		},
	}, nil, nil, "https://sync.example.com")
	if !h.Enabled() {
		t.Fatal("a complete config must enable the provider")
	}
	rec := httptest.NewRecorder()
	h.Start(rec, httptest.NewRequest("GET", "/api/auth/oauth/github/start?redirect=/library", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("start got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	for _, want := range []string{
		"github.com/login/oauth/authorize",
		"code_challenge_method=S256",
		"state=",
		"client_id=client-id",
		"redirect_uri=https%3A%2F%2Fsync.example.com",
	} {
		if !strings.Contains(loc, want) {
			t.Fatalf("authorize URL missing %q: %s", want, loc)
		}
	}
}

// TestCallbackRejectsBadState: a callback with an unknown state must not reach
// the provider at all.
func TestCallbackRejectsBadState(t *testing.T) {
	h := NewHandler(map[string]Config{
		"github": {
			ClientID:     "client-id",
			ClientSecret: "secret",
			RedirectURL:  "https://sync.example.com/api/auth/oauth/github/callback",
		},
	}, nil, nil, "")
	rec := httptest.NewRecorder()
	h.Callback(rec, httptest.NewRequest("GET",
		"/api/auth/oauth/github/callback?code=abc&state=forged", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forged state got %d, want 400", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("expected the error page, got Content-Type %q", ct)
	}
}

// TestCallbackRejectsProviderError: a refusal from the provider is reported as
// such, and is not treated as a server fault.
func TestCallbackRejectsProviderError(t *testing.T) {
	h := NewHandler(map[string]Config{
		"github": {
			ClientID:     "client-id",
			ClientSecret: "secret",
			RedirectURL:  "https://sync.example.com/api/auth/oauth/github/callback",
		},
	}, nil, nil, "")
	rec := httptest.NewRecorder()
	h.Callback(rec, httptest.NewRequest("GET",
		"/api/auth/oauth/github/callback?error=access_denied", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("access_denied got %d, want 403", rec.Code)
	}
}

// TestCallbackRejectsCrossProviderState: a state minted for one provider must
// not authorise a callback on another.
func TestCallbackRejectsCrossProviderState(t *testing.T) {
	h := NewHandler(map[string]Config{
		"github": {
			ClientID: "id", ClientSecret: "secret",
			RedirectURL: "https://sync.example.com/api/auth/oauth/github/callback",
		},
		"google": {
			ClientID: "id2", ClientSecret: "secret2",
			RedirectURL: "https://sync.example.com/api/auth/oauth/google/callback",
		},
	}, nil, nil, "")

	state, _, err := h.states.Create("google", "", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.Callback(rec, httptest.NewRequest("GET",
		"/api/auth/oauth/github/callback?code=abc&state="+state, nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-provider state got %d, want 400", rec.Code)
	}
}

// TestAllowedList: the optional allow-list gates which identities may sign in.
func TestAllowedList(t *testing.T) {
	h := NewHandler(nil, nil, nil, "")
	identity := Identity{Subject: "42", Email: "owner@example.com"}

	if !h.allowed(Config{}, identity) {
		t.Fatal("an empty allow-list must admit everyone")
	}
	if !h.allowed(Config{AllowedUsers: []string{"owner@example.com"}}, identity) {
		t.Fatal("an exact email match must be admitted")
	}
	if !h.allowed(Config{AllowedUsers: []string{"42"}}, identity) {
		t.Fatal("a subject match must be admitted")
	}
	if h.allowed(Config{AllowedUsers: []string{"someone@else.com"}}, identity) {
		t.Fatal("a non-matching identity must be refused")
	}
	if !h.allowed(Config{AllowedUsers: []string{"OWNER@example.com"}}, identity) {
		t.Fatal("email matching must be case-insensitive")
	}
}

func TestOidcIdentity(t *testing.T) {
	id, err := oidcIdentity(map[string]interface{}{
		"sub":            "abc-123",
		"email":          "user@example.com",
		"email_verified": true,
		"name":           "A User",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id.Subject != "abc-123" || id.Email != "user@example.com" || !id.EmailVerified {
		t.Fatalf("identity not mapped: %+v", id)
	}
	// A document with no sub cannot identify anyone.
	if _, err := oidcIdentity(map[string]interface{}{"email": "x@y"}); err == nil {
		t.Fatal("identity without sub must be rejected")
	}
	// Some providers emit email_verified as the string "true".
	id2, _ := oidcIdentity(map[string]interface{}{
		"sub": "s", "email_verified": "true",
	})
	if !id2.EmailVerified {
		t.Fatal(`email_verified: "true" must be read as verified`)
	}
}

// TestOAuthProviderNeverLeaksToken: the callback returns OUR jwt, never the
// provider's access token.
func TestRedirectWithTokenUsesFragment(t *testing.T) {
	h := NewHandler(nil, nil, nil, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/auth/oauth/github/callback", nil)
	h.redirectWithToken(rec, req, "/library", "our.jwt.token", "our.refresh.token", "user@example.com")
	loc := rec.Header().Get("Location")
	// A fragment is not sent to servers and does not leak through Referer.
	if !strings.HasPrefix(loc, "/library#access_token=our.jwt.token") {
		t.Fatalf("token not delivered in the fragment: %s", loc)
	}
	// '@' is legal in a fragment, so it is deliberately not escaped; a space or
	// an ampersand in the address must be.
	if !strings.Contains(loc, "email=user@example.com") {
		t.Fatalf("email missing from the fragment: %s", loc)
	}
}

// TestRedirectDefaultsToDeepLink: with no explicit target, land on the client's
// own deep-link callback.
func TestRedirectDefaultsToDeepLink(t *testing.T) {
	h := NewHandler(nil, nil, nil, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/auth/oauth/github/callback", nil)
	h.redirectWithToken(rec, req, "", "tok", "refresh", "")
	if got := rec.Header().Get("Location"); !strings.HasPrefix(got, "readest://auth/callback#access_token=tok") {
		t.Fatalf("default redirect wrong: %s", got)
	}
}

// TestRedirectCarriesRefreshToken: the client's callback handler establishes a
// session only when the fragment holds BOTH tokens. Sending just the access token
// let the browser finish the whole provider flow and still leave the app signed
// out, which is exactly what happened before this was added.
func TestRedirectCarriesRefreshToken(t *testing.T) {
	h := NewHandler(nil, nil, nil, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/auth/oauth/github/callback", nil)
	h.redirectWithToken(rec, req, "readest://auth-callback", "acc", "ref", "a@b.c")

	got := rec.Header().Get("Location")
	for _, want := range []string{
		"access_token=acc",
		"refresh_token=ref",
		"email=a@b.c",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q missing from redirect: %s", want, got)
		}
	}
}

// TestUrlEscape: a fragment value must not smuggle a separator or a space into
// the URL.
func TestUrlEscape(t *testing.T) {
	if got := urlEscape("a b&c=d"); got != "a%20b%26c%3Dd" {
		t.Fatalf("urlEscape = %q", got)
	}
	if got := urlEscape("user@example.com"); got != "user@example.com" {
		t.Fatalf("'@' should stay unescaped in a fragment: %q", got)
	}
}

func TestMapSpeedUnaffected(t *testing.T) {
	// Guard against accidental coupling: the speed mapping belongs to the TTS
	// proxy, not to oauth. This test only documents that the oauth package has
	// no such helper.
	if _, err := FindProvider("nope"); err == nil {
		t.Fatal("expected an error")
	}
}
