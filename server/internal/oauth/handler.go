package oauth

import (
	"context"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"readestsync/internal/auth"
	"readestsync/internal/store"
	"readestsync/internal/user"
)

// Handler serves the OAuth2 client flow.
//
//	GET /api/auth/oauth/providers        which providers are enabled
//	GET /api/auth/oauth/{provider}/start begin a flow (browser navigation)
//	GET /api/auth/oauth/{provider}/callback  provider redirect target
//
// The callback mints the same HS256 JWT the login-code flow issues, so every
// downstream endpoint is unchanged.
type Handler struct {
	// configs maps provider name 鈫?operator configuration.
	configs map[string]Config
	states  *StateStore
	tokens  *auth.Service
	users   store.UserStore
	// publicBaseURL is used to build absolute links back to the client.
	publicBaseURL string
}

// NewHandler builds a handler. Only providers with an enabled config are
// advertised and reachable.
func NewHandler(configs map[string]Config, tokens *auth.Service, users store.UserStore, publicBaseURL string) *Handler {
	enabled := make(map[string]Config, len(configs))
	for name, cfg := range configs {
		if cfg.enabled() {
			enabled[strings.ToLower(name)] = cfg
		}
	}
	return &Handler{
		configs:       enabled,
		states:        NewStateStore(),
		tokens:        tokens,
		users:         users,
		publicBaseURL: strings.TrimRight(publicBaseURL, "/"),
	}
}

// Enabled reports whether at least one provider is configured, so main.go can
// skip registering the routes entirely.
func (h *Handler) Enabled() bool { return len(h.configs) > 0 }

// Providers lists the enabled provider names.
func (h *Handler) Providers(w http.ResponseWriter, r *http.Request) {
	out := make([]map[string]string, 0, len(h.configs))
	for _, p := range KnownProviders {
		if _, ok := h.configs[p.Name]; ok {
			out = append(out, map[string]string{"name": p.Name, "displayName": p.DisplayName})
		}
	}
	writeJSON(w, map[string]interface{}{"providers": out})
}

// SupabaseAuthorize answers GET /auth/v1/authorize.
//
// The Readest client never calls this server's own /api/auth/oauth/{provider}/start.
// It calls supabase.auth.signInWithOAuth({provider}), and supabase-js turns that
// into a navigation to <supabaseUrl>/auth/v1/authorize?provider=X&redirect_to=Y.
//
// The client also renders four fixed buttons (Google, Apple, GitHub, Discord) that
// a deployment cannot change. On a self-hosted instance those providers are
// normally not configured, so a straight pass-through answers 404 for all four and
// the user has no way in at all.
//
// The fallback is therefore deliberate: any provider this deployment has NOT
// configured is served by the generic `oidc` provider when one is configured. The
// user presses "Sign in with Google", lands on the operator's own identity
// provider, and comes back with a token minted by this server. A provider that IS
// configured keeps its own flow, so an installation with real Google credentials
// still gets real Google.
//
// A deployment with neither the requested provider nor `oidc` gets a clear error
// rather than a redirect that cannot complete.
func (h *Handler) SupabaseAuthorize(w http.ResponseWriter, r *http.Request) {
	requested := strings.TrimSpace(r.URL.Query().Get("provider"))
	if requested == "" {
		h.fail(w, http.StatusBadRequest, "A provider is required.")
		return
	}

	target := requested
	if _, configured := h.configs[target]; !configured {
		if _, hasOIDC := h.configs["oidc"]; !hasOIDC {
			h.fail(w, http.StatusServiceUnavailable,
				"This sign-in method is not enabled, and no single sign-on provider is configured.")
			return
		}
		// Worth a log line: the user pressed "Google" and is about to see a
		// different provider's consent screen, which is surprising unless you know
		// why.
		slog.Info("oauth: unconfigured provider falls back to oidc", "requested", requested)
		target = "oidc"
	}

	dest := "/api/auth/oauth/" + url.PathEscape(target) + "/start"
	q := r.URL.Query()
	q.Del("provider")
	// supabase-js calls it `redirect_to`; Start reads `redirect`. Renaming here
	// keeps Start's open-redirect check unchanged and in one place.
	if redirectTo := q.Get("redirect_to"); redirectTo != "" {
		q.Del("redirect_to")
		q.Set("redirect", redirectTo)
	}
	if encoded := q.Encode(); encoded != "" {
		dest += "?" + encoded
	}
	http.Redirect(w, r, dest, http.StatusFound)
}

// Start redirects the browser to the provider's consent screen.
// `redirect` is where the client wants to land afterwards. It is deliberately
// NOT honoured as an open redirect: only a same-origin path or a readest://
// deep link is accepted, so a crafted login link cannot bounce a user to an
// attacker's site with a fresh token in the fragment.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	name := providerFromPath(r.URL.Path)
	cfg, ok := h.configs[name]
	if !ok {
		h.fail(w, http.StatusNotFound, "This sign-in method is not enabled.")
		return
	}
	provider, err := FindProvider(name)
	if err != nil {
		h.fail(w, http.StatusNotFound, "This sign-in method is not enabled.")
		return
	}
	if provider.SupportsIssuerDiscovery && cfg.IssuerURL == "" {
		h.fail(w, http.StatusServiceUnavailable, "The OIDC issuer URL is not configured.")
		return
	}

	redirectTo := safeRedirect(r.URL.Query().Get("redirect"), h.publicBaseURL, requestOrigins(r)...)
	state, challenge, err := h.states.Create(name, redirectTo, r.Header.Get("X-Device-Id"))
	if err != nil {
		h.fail(w, http.StatusInternalServerError, "Could not start sign-in.")
		return
	}
	target, err := authorizeURL(provider, cfg, state, challenge)
	if err != nil {
		slog.Error("oauth: build authorize url", "provider", name, "error", err)
		h.fail(w, http.StatusBadGateway, "The sign-in provider is unreachable.")
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// Callback handles the provider's redirect.
func (h *Handler) Callback(w http.ResponseWriter, r *http.Request) {
	name := providerFromPath(r.URL.Path)
	cfg, ok := h.configs[name]
	if !ok {
		h.fail(w, http.StatusNotFound, "This sign-in method is not enabled.")
		return
	}
	provider, err := FindProvider(name)
	if err != nil {
		h.fail(w, http.StatusNotFound, "This sign-in method is not enabled.")
		return
	}

	q := r.URL.Query()
	if errCode := q.Get("error"); errCode != "" {
		// The user declined, or the provider refused. Not a server error.
		h.fail(w, http.StatusForbidden, "Sign-in was cancelled or refused by the provider.")
		return
	}
	code := q.Get("code")
	state := q.Get("state")
	if code == "" || state == "" {
		h.fail(w, http.StatusBadRequest, "The provider returned an incomplete response.")
		return
	}
	flow, err := h.states.Consume(state)
	if err != nil {
		// Not necessarily a stale link: an Android browser that cannot load the
		// readest:// redirect re-requests this exact URL, and the first request
		// already spent the state. If it finished moments ago, answer with the
		// same token pair rather than showing the user an expiry page for a
		// sign-in that actually succeeded.
		if prev, ok := h.states.Recall(state); ok {
			slog.Info("oauth: replaying a completed callback", "provider", name, "client_ip", r.RemoteAddr)
			h.redirectWithToken(w, r, prev.RedirectTo, prev.Token, prev.Refresh, prev.Email)
			return
		}
		h.fail(w, http.StatusBadRequest, "This sign-in link has expired. Please try again.")
		return
	}
	if flow.Provider != name {
		// A state minted for one provider must not authorise another.
		h.fail(w, http.StatusBadRequest, "This sign-in link is not valid for this provider.")
		return
	}

	accessToken, err := exchange(r.Context(), provider, cfg, code, flow.CodeVerifier)
	if err != nil {
		slog.Error("oauth: token exchange", "provider", name, "error", err)
		h.fail(w, http.StatusBadGateway, "The sign-in provider rejected the request.")
		return
	}
	identity, err := fetchIdentity(r.Context(), provider, cfg, accessToken)
	if err != nil {
		slog.Error("oauth: fetch identity", "provider", name, "error", err)
		h.fail(w, http.StatusBadGateway, "Could not read your profile from the provider.")
		return
	}
	if !h.allowed(cfg, identity) {
		slog.Warn("oauth: identity not allowed", "provider", name, "subject", identity.Subject)
		h.fail(w, http.StatusForbidden, "This account is not allowed to sign in to this server.")
		return
	}

	// Resolve the provider identity to a local account: an already-linked
	// identity keeps its account (so its library is unchanged), and a new one is
	// linked to the account with the same verified email or given a fresh
	// account.
	account, err := h.resolveAccount(r.Context(), name, identity)
	if err != nil {
		slog.Error("oauth: resolve account", "provider", name, "subject", identity.Subject, "error", err)
		h.fail(w, http.StatusInternalServerError, "Could not complete sign-in.")
		return
	}
	// Both tokens are required by the client, not just the access token.
	//
	// handleAuthCallback (src/helpers/auth.ts) refuses to establish a session
	// unless the callback carries an access_token AND a refresh_token: without the
	// pair it falls through to supabase.auth.getSession(), which has nothing to
	// return, and the sign-in lands on /auth/error. Minting only the access token
	// here is what made the browser complete the whole provider flow and then
	// leave the app signed out.
	token, err := h.tokens.IssueToken(account.ID, account.Email)
	if err != nil {
		h.fail(w, http.StatusInternalServerError, "Could not complete sign-in.")
		return
	}
	refreshToken, err := h.tokens.IssueRefreshToken(account.ID)
	if err != nil {
		slog.Error("oauth: refresh token", "provider", name, "error", err)
		h.fail(w, http.StatusInternalServerError, "Could not complete sign-in.")
		return
	}

	// Record the answer before redirecting: the browser may re-request this same
	// URL a moment later, and by then the state is spent.
	h.states.Remember(state, token, refreshToken, account.Email, flow.RedirectTo)

	// Deliver the token to the client. Two shapes are supported:
	//
	//   - redirect (default): send the browser to the client with the token in
	//     the URL FRAGMENT, which browsers do not send to servers and do not
	//     put in Referer headers.
	//   - JSON (?format=json): for a client that drives the flow itself.
	if strings.EqualFold(q.Get("format"), "json") {
		writeJSON(w, map[string]interface{}{
			"access_token":  token,
			"refresh_token": refreshToken,
			"token_type":    "bearer",
			"email":         account.Email,
		})
		return
	}
	h.redirectWithToken(w, r, flow.RedirectTo, token, refreshToken, account.Email)
}

// resolveAccount maps a provider identity to a local account, creating either
// the link or the account as needed.
//
// Linking by VERIFIED email is what lets a person who registered with a password
// also sign in with GitHub and still see the same library. Without it every
// provider would be a separate, empty account 鈥?a surprise that looks like data
// loss to the user.
func (h *Handler) resolveAccount(ctx context.Context, provider string, identity Identity) (*store.UserRow, error) {
	// 1. Already linked.
	link, err := h.users.GetIdentity(ctx, provider, identity.Subject)
	if err != nil {
		return nil, err
	}
	if link != nil {
		u, err := h.users.GetUserByID(ctx, link.UserID)
		if err != nil {
			return nil, err
		}
		if u != nil {
			return u, nil
		}
		// The account was deleted but the link survived (a partial delete). Drop
		// the stale link and fall through to re-create.
		if err := h.users.DeleteIdentity(ctx, provider, identity.Subject); err != nil {
			return nil, err
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)

	// 2. Link to the account with the same verified address.
	if identity.Email != "" && identity.EmailVerified {
		u, err := h.users.GetUserByEmail(ctx, user.NormalizeEmail(identity.Email))
		if err != nil {
			return nil, err
		}
		if u != nil {
			if err := h.users.CreateIdentity(ctx, store.IdentityRow{
				Provider:  provider,
				Subject:   identity.Subject,
				UserID:    u.ID,
				Email:     identity.Email,
				CreatedAt: now,
			}); err != nil && !errors.Is(err, store.ErrIdentityExists) {
				return nil, err
			}
			return u, nil
		}
	}

	// 3. A brand-new account. Its email must be unique; if the address belongs
	// to someone else (an unverified claim, say), fall back to a derived,
	// collision-free one rather than hijacking the existing account.
	email := deriveEmail(identity, provider)
	id, err := user.NewID()
	if err != nil {
		return nil, err
	}
	row := &store.UserRow{
		ID:           id,
		Email:        email,
		PasswordHash: "", // an OAuth-only account has no password to present
		Plan:         auth.PlanPro,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := h.users.CreateUser(ctx, *row); err != nil {
		if !errors.Is(err, store.ErrUserExists) {
			return nil, err
		}
		row.Email = id + "@" + provider + ".oauth"
		if err := h.users.CreateUser(ctx, *row); err != nil {
			return nil, err
		}
	}
	if err := h.users.CreateIdentity(ctx, store.IdentityRow{
		Provider:  provider,
		Subject:   identity.Subject,
		UserID:    row.ID,
		Email:     identity.Email,
		CreatedAt: now,
	}); err != nil && !errors.Is(err, store.ErrIdentityExists) {
		return nil, err
	}
	slog.Info("account created via oauth", "provider", provider, "user_id", row.ID)
	return row, nil
}

// deriveEmail builds a usable, unique-local-part address for a new OAuth
// account whose provider released no address.
func deriveEmail(identity Identity, provider string) string {
	if identity.Email != "" {
		return user.NormalizeEmail(identity.Email)
	}
	return user.NormalizeEmail(provider + "-" + identity.Subject + "@" + provider + ".oauth")
}

// allowed applies the optional allow-list.
func (h *Handler) allowed(cfg Config, identity Identity) bool {
	if len(cfg.AllowedUsers) == 0 {
		return true
	}
	for _, candidate := range cfg.AllowedUsers {
		c := strings.TrimSpace(candidate)
		if c == "" {
			continue
		}
		if strings.EqualFold(c, identity.Email) || c == identity.Subject {
			return true
		}
	}
	return false
}

// redirectWithToken sends the browser back to the client with the token pair in
// the fragment.
//
// The refresh token travels too: the client's callback handler requires both
// halves before it will establish a session (see the minting site above), so
// sending only the access token completes the provider flow and still leaves the
// app signed out.
func (h *Handler) redirectWithToken(w http.ResponseWriter, r *http.Request, redirectTo, token, refreshToken, email string) {
	target := redirectTo
	if target == "" {
		// No explicit target: land on the client's own auth callback, which is
		// where a desktop app registers its deep-link handler.
		target = "readest://auth/callback"
	}
	sep := "#"
	if strings.Contains(target, "#") {
		sep = "&"
	}
	// url.QueryEscape is not used: the fragment is not form data, and escaping
	// it would mangle a JWT's dots only by accident. A JWT is URL-safe base64
	// plus dots, so it needs no escaping at all.
	final := target + sep + "access_token=" + token
	if refreshToken != "" {
		final += "&refresh_token=" + refreshToken
	}
	if email != "" {
		final += "&email=" + urlEscape(email)
	}
	http.Redirect(w, r, final, http.StatusFound)
}

// fail renders a minimal, self-contained error page. It never echoes
// attacker-controlled query strings back into the HTML.
func (h *Handler) fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<title>Sign-in failed</title></head>` +
		`<body style="font-family:system-ui,sans-serif;max-width:32rem;margin:15vh auto;padding:0 1.5rem;line-height:1.6">` +
		`<h1 style="font-size:1.25rem">Sign-in failed</h1><p>` + html.EscapeString(message) + `</p>` +
		`<p style="color:#666">You can close this window and try again in the app.</p>` +
		`</body></html>`))
}

// safeRedirect accepts a same-origin path, a same-origin absolute URL, or a
// readest:// deep link. Anything else is dropped (open-redirect guard).
//
// The absolute form matters for the web client: supabase-js hands over the full
// callback URL (`https://host/auth/callback`), not a path. Dropping it left
// redirectTo empty, and the empty case falls back to `readest://auth/callback`
// — the desktop deep link — so a browser sign-in tried to launch the app
// instead of returning to its own callback page.
//
// "Same origin" is decided against the origin the request arrived on and the
// configured public base, never against the caller's own claim, so a foreign
// host cannot be laundered through this branch.
func safeRedirect(raw, publicBase string, origins ...string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// A protocol-relative URL ("//evil.example") is also an open redirect.
	if strings.HasPrefix(raw, "//") {
		return ""
	}
	if strings.HasPrefix(raw, "/") {
		return raw
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "readest://") {
		return raw
	}
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return ""
	}

	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	for _, candidate := range append([]string{publicBase}, origins...) {
		if sameOrigin(u, candidate) {
			return raw
		}
	}
	return ""
}

// sameOrigin reports whether u is an absolute URL on the same scheme and host as
// base. Ports are compared as part of Host, which is what makes this strict
// enough to keep an open redirect closed.
func sameOrigin(u *url.URL, base string) bool {
	base = strings.TrimSpace(base)
	if base == "" {
		return false
	}
	b, err := url.Parse(base)
	if err != nil || b.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, b.Scheme) && strings.EqualFold(u.Host, b.Host)
}

// requestOrigins lists the addresses this request could legitimately be
// reached on. It trusts X-Forwarded-* only because the deployment terminates
// TLS in front of this process (see the nginx vhost), and compares against the
// Host actually served.
func requestOrigins(r *http.Request) []string {
	var out []string
	if r == nil {
		return out
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	}
	if host := r.Host; host != "" {
		out = append(out, scheme+"://"+host)
	}
	if host := r.Header.Get("X-Forwarded-Host"); host != "" {
		out = append(out, scheme+"://"+host)
	}
	return out
}

// providerFromPath extracts the provider segment from
// /api/auth/oauth/{provider}/{start|callback}.
func providerFromPath(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	// .../oauth/{provider}/{action}
	for i, p := range parts {
		if p == "oauth" && i+1 < len(parts) {
			return strings.ToLower(parts[i+1])
		}
	}
	return ""
}

// urlEscape percent-encodes a value for a URL fragment.
func urlEscape(s string) string {
	var sb strings.Builder
	for _, b := range []byte(s) {
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9',
			b == '-', b == '_', b == '.', b == '~', b == '@':
			sb.WriteByte(b)
		default:
			sb.WriteString("%")
			const hex = "0123456789ABCDEF"
			sb.WriteByte(hex[b>>4])
			sb.WriteByte(hex[b&0xf])
		}
	}
	return sb.String()
}

// ErrNotConfigured reports a provider that has no client id/secret/redirect.
var ErrNotConfigured = errors.New("oauth provider is not configured")

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(mustMarshal(v))
}
