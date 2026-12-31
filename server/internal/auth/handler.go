package auth

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"readestsync/internal/ratelimit"
	"readestsync/internal/store"
	"readestsync/internal/user"
)

// Handler owns the credential endpoints.
//
// Three ways in, one way out: every path ends with the same HS256 JWT, so no
// downstream handler knows or cares how the caller authenticated.
//
//	POST /api/auth                     {email,password}  log in
//	POST /api/auth/register            {email,password}  create an account
//	POST /api/auth/claim               {email,password}  claim an unclaimed server
//	GET  /api/auth/config              what this deployment allows
//	GET  /api/auth/me                  the current account
//	POST /api/auth/password            {currentPassword,newPassword}
//	DELETE /api/auth/account           {password}        erase the account
type Handler struct {
	svc     *Service
	users   store.UserStore
	limiter *ratelimit.LoginLimiter
	// allowRegistration lets anyone create an account. When false, only an
	// operator-created account (or the first claim) can exist.
	allowRegistration bool
	// blog is the optional Typecho credential source (AUTH_SOURCE=typecho).
	blog *TypechoSource
	// blogAvatarBase is the Gravatar-compatible host the blog uses.
	blogAvatarBase string
	// avatarBase is the Gravatar-compatible host /api/auth/avatar relays from.
	// Empty keeps the public Gravatar host. Set it when Gravatar is slow or
	// unreachable from the deployment's network — the mirrors take the same
	// /avatar/<md5>?s=<size>&d=404 shape, so only the host changes.
	avatarBase string
	// sessions records signed-in devices. Nil disables the device list.
	sessions store.SessionStore
	// usage reports an account's stored bytes, so the token can carry it. Nil
	// means "unknown", which the client renders as 0 rather than an error.
	usage UsageReporter
	// devices persists pending device-authorization codes (RFC 8628). Nil
	// disables device sign-in.
	devices store.DeviceCodeStore
	// publicBaseURL is the origin put into the verification link.
	publicBaseURL string
	// oauthProviders names the OAuth providers configured on this deployment,
	// so the sign-in channel list can report them.
	oauthProviders []string
}

// AttachDeviceCodeStore enables device sign-in (RFC 8628).
func (h *Handler) AttachDeviceCodeStore(s store.DeviceCodeStore) { h.devices = s }

// UsageReporter reports how many bytes an account currently stores.
type UsageReporter func(ctx context.Context, userID string) (int64, error)

// AttachUsageReporter installs the storage-usage source.
//
// It exists because the client reads quota numbers from the TOKEN, not from an
// endpoint (utils/access.ts:getStoragePlanData). Without a figure here every
// account shows "0 / 20 GB" however much it stores.
func (h *Handler) AttachUsageReporter(u UsageReporter) { h.usage = u }

// AttachSessionStore enables the device list (/api/auth/sessions).
func (h *Handler) AttachSessionStore(s store.SessionStore) { h.sessions = s }

// NewHandler builds the credential handler.
func NewHandler(svc *Service, users store.UserStore, limiter *ratelimit.LoginLimiter, allowRegistration bool) *Handler {
	return &Handler{svc: svc, users: users, limiter: limiter, allowRegistration: allowRegistration}
}

// Error codes returned to the client.
const (
	codeAuth       = "AUTH"
	codeValidation = "VALIDATION"
	codeConflict   = "CONFLICT"
	codeLocked     = "LOCKED"
	codeServer     = "SERVER"
	codeNotFound   = "NOT_FOUND"
)

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

// tooManyFailures writes the documented lock response.
func tooManyFailures(w http.ResponseWriter, wait time.Duration) {
	secs := int(wait.Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", fmt.Sprintf("%d", secs))
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": "too many failed attempts, try again later",
		"code":  codeLocked,
	})
}

// claimsKey is the context key the middleware stores the validated claims
// under.
//
// It lives here, in the package that DEFINES Claims, so neither the middleware
// nor the handlers need a shared third package just to exchange a value they
// both already import.
type claimsCtxKey struct{}

var claimsKey claimsCtxKey

// WithClaims returns a context carrying validated claims.
func WithClaims(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, claimsKey, c)
}

// ClaimsFrom returns the validated claims of an authenticated request, or nil.
func ClaimsFrom(r *http.Request) *Claims {
	if v, ok := r.Context().Value(claimsKey).(*Claims); ok {
		return v
	}
	return nil
}

// credentials is the body of login, register and claim.
type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func decodeCredentials(w http.ResponseWriter, r *http.Request) (credentials, bool) {
	var c credentials
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&c); err != nil {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid JSON body")
		return credentials{}, false
	}
	c.Email = user.NormalizeEmail(c.Email)
	return c, true
}

// issue responds with a token for the account.
//
// r is needed only for its User-Agent: the device list shows a label per device,
// and this is the one moment the agent is available.
func (h *Handler) issue(w http.ResponseWriter, r *http.Request, u *store.UserRow) {
	// The client reads the quota bar from the token, so the real figure has to be
	// claimed here. A failure to measure is not a reason to refuse a login: the
	// bar then reads 0, which is what it read before this existed.
	var used int64
	if h.usage != nil {
		if n, err := h.usage(r.Context(), u.ID); err == nil {
			used = n
		} else {
			slog.Warn("measure usage for token", "user_id", u.ID, "error", err)
		}
	}
	tok, err := h.svc.IssueTokenWithQuota(u.ID, u.Email, u.Plan, used, 0)
	if err != nil {
		slog.Error("issue token", "user_id", u.ID, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "could not issue a token")
		return
	}
	// Record the device now, so the profile's device list is correct even if this
	// login is never followed by another authenticated request. The context is
	// detached: the write must not be cancelled by the client disconnecting.
	if claims, err := h.svc.VerifyToken(tok); err == nil {
		agent := ""
		if r != nil {
			agent = r.Header.Get("User-Agent")
		}
		h.recordSession(context.WithoutCancel(r.Context()), u.ID, claims.SessionID, agent)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"access_token": tok,
		"token_type":   "bearer",
		"user": map[string]string{
			"id":    u.ID,
			"email": u.Email,
		},
	})
}

// Login validates an email/password pair.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	if h.limiter != nil {
		if ok, wait := h.limiter.Allow(r); !ok {
			tooManyFailures(w, wait)
			return
		}
	}
	creds, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	if creds.Email == "" || creds.Password == "" {
		writeError(w, http.StatusBadRequest, codeValidation, "email and password are required")
		return
	}

	u, err := h.loginWithBlogSources(r.Context(), creds.Email, creds.Password)
	if err != nil {
		slog.Error("login", "error", err)
		writeError(w, http.StatusServiceUnavailable, codeServer, "the credential store is unavailable")
		return
	}
	// The same response for "no such account" and "wrong password": telling them
	// apart would let an attacker enumerate accounts.
	if u == nil {
		if h.limiter != nil {
			h.limiter.RecordFailure(r)
		}
		writeError(w, http.StatusUnauthorized, codeAuth, "invalid email or password")
		return
	}
	if h.limiter != nil {
		h.limiter.RecordSuccess(r)
	}
	h.issue(w, r, u)
}

// Register creates an account.
func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	if !h.allowRegistration {
		writeError(w, http.StatusForbidden, codeAuth,
			"registration is disabled on this server; ask the operator for an account")
		return
	}
	creds, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	if msg := user.ValidateEmail(creds.Email); msg != "" {
		writeError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}
	if msg := user.ValidatePassword(creds.Password); msg != "" {
		writeError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	hash, err := user.HashPassword(creds.Password)
	if err != nil {
		slog.Error("hash password", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	id, err := user.NewID()
	if err != nil {
		slog.Error("new user id", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	row := store.UserRow{
		ID:           id,
		Email:        creds.Email,
		PasswordHash: hash,
		Plan:         PlanPro,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := h.users.CreateUser(r.Context(), row); err != nil {
		if errors.Is(err, store.ErrUserExists) {
			writeError(w, http.StatusConflict, codeConflict, "an account with that email already exists")
			return
		}
		slog.Error("create user", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	slog.Info("account created", "user_id", id)
	h.issue(w, r, &row)
}

// Claim creates the FIRST account on a deployment that has none.
//
// This is how a fresh self-hosted install gets its owner without shelling into
// the server, and it closes itself the moment an account exists 鈥?so leaving it
// reachable is not a standing registration door.
func (h *Handler) Claim(w http.ResponseWriter, r *http.Request) {
	creds, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	if msg := user.ValidateEmail(creds.Email); msg != "" {
		writeError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}
	if msg := user.ValidatePassword(creds.Password); msg != "" {
		writeError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	hash, err := user.HashPassword(creds.Password)
	if err != nil {
		slog.Error("hash password", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	id, err := user.NewID()
	if err != nil {
		slog.Error("new user id", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	row := store.UserRow{
		ID:           id,
		Email:        creds.Email,
		PasswordHash: hash,
		Plan:         PlanPro,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := h.users.CreateFirstUser(r.Context(), row); err != nil {
		if errors.Is(err, store.ErrUserExists) {
			writeError(w, http.StatusConflict, codeConflict,
				"this server already has an account; ask the operator instead")
			return
		}
		slog.Error("claim server", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	slog.Info("server claimed by first account", "user_id", id)
	h.issue(w, r, &row)
}

// Config tells the (unauthenticated) login screen what this deployment offers,
// so the client can show the right form instead of failing on submit.
//
// `channels` is the machine-readable version of the same answer: which sign-in
// methods are actually enabled here. A client that renders a fixed set of buttons
// (Readest's does) shows buttons whose provider is not configured, and the user
// only finds out after clicking. Reading this list lets a patched client show
// exactly what works.
func (h *Handler) Config(w http.ResponseWriter, r *http.Request) {
	n, err := h.users.CountUsers(r.Context())
	if err != nil {
		slog.Error("count users", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		// A deployment with no account can still be claimed, so the client
		// knows to offer registration rather than only a login form.
		"needsSetup":        n == 0,
		"allowRegistration": h.allowRegistration,
		"channels":          h.channels(),
	})
}

// SignInChannel describes one enabled way to sign in.
type SignInChannel struct {
	// ID is what the client keys on: "password", "device_code", or a provider
	// name such as "oidc".
	ID string `json:"id"`
	// Kind groups them: "password" | "device_code" | "oauth".
	Kind string `json:"kind"`
	// Label is a human-facing name; empty means the client should use its own
	// translation for the ID.
	Label string `json:"label,omitempty"`
	// StartURL is where the client navigates to begin this flow, when it is a
	// browser redirect rather than a form.
	StartURL string `json:"startUrl,omitempty"`
}

// channels reports the sign-in methods enabled on this deployment.
//
// Password sign-in is always offered: every account has one unless it was
// created through OAuth, and a deployment with neither OAuth nor device codes
// would otherwise report no way in at all.
func (h *Handler) channels() []SignInChannel {
	out := []SignInChannel{{ID: "password", Kind: "password"}}

	if h.devices != nil {
		out = append(out, SignInChannel{
			ID:       "device_code",
			Kind:     "device_code",
			Label:    "Sign in with a code",
			StartURL: h.publicBaseURL + "/link",
		})
	}
	for _, name := range h.oauthProviders {
		out = append(out, SignInChannel{
			ID:       name,
			Kind:     "oauth",
			Label:    name,
			StartURL: h.publicBaseURL + "/api/auth/oauth/" + name + "/start",
		})
	}
	return out
}

// AttachOAuthProviders records which OAuth providers are configured, so the
// channel list can report them. Called once from main.
func (h *Handler) AttachOAuthProviders(names []string) { h.oauthProviders = names }

// avatarPath is where the client should fetch this account's avatar. It is a
// same-origin path so the browser does not need CORS from Gravatar, and it stays
// relative so the client works whatever host the deployment answers on.
const avatarPath = "/api/auth/avatar"

// defaultAvatarBase is the public Gravatar host. A deployment can point
// AVATAR_BASE at a mirror without touching this file.
const defaultAvatarBase = "https://www.gravatar.com"

// SetAvatarBase overrides the Gravatar-compatible host the avatar proxy relays
// from. Passing an empty string keeps the default.
func (h *Handler) SetAvatarBase(base string) { h.avatarBase = strings.TrimSpace(base) }

// Me returns the account behind the presented token.
func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	claims := ClaimsFrom(r)
	if claims == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "not authenticated")
		return
	}
	u, err := h.users.GetUserByID(r.Context(), claims.Subject)
	if err != nil {
		slog.Error("load account", "user_id", claims.Subject, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	if u == nil {
		// The token is valid but its account is gone: deleting the account is a
		// revocation, and the client must stop treating the session as live.
		writeError(w, http.StatusUnauthorized, codeAuth, "account no longer exists")
		return
	}
	identities, err := h.users.ListIdentities(r.Context(), u.ID)
	if err != nil {
		slog.Error("list identities", "user_id", u.ID, "error", err)
	}
	linked := make([]map[string]string, 0, len(identities))
	for _, i := range identities {
		linked = append(linked, map[string]string{"provider": i.Provider, "email": i.Email})
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"user": map[string]interface{}{
			"id":    u.ID,
			"email": u.Email,
			"plan":  u.Plan,
			// The web client reads avatar_url / picture / full_name from here,
			// the same places Supabase's user object puts them. Without it the
			// profile page renders an empty avatar frame.
			//
			// The address points at this server, not at Gravatar: Gravatar sends
			// no CORS header and the client's service worker drops an opaque
			// image response. /api/auth/avatar relays the bytes from this origin.
			"user_metadata": map[string]string{
				"email":      u.Email,
				"full_name":  fullNameOf(u.Email),
				"avatar_url": avatarURLFor(u.Email),
				"picture":    avatarURLFor(u.Email),
			},
		},
		"identities": linked,
	})
}

// ChangePassword replaces the credential of the authenticated account.
func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	claims := ClaimsFrom(r)
	if claims == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "not authenticated")
		return
	}
	var body struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid JSON body")
		return
	}
	u, err := h.users.GetUserByID(r.Context(), claims.Subject)
	if err != nil || u == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "account no longer exists")
		return
	}
	// Re-authenticate: possessing a token must not be enough to lock the real
	// owner out of their own account.
	if u.PasswordHash == "" {
		// An account created from the blog has no local password, so there is
		// nothing to verify against. Saying so is the only honest answer: without
		// it the user sees "current password is incorrect" and concludes the
		// password they know is wrong.
		writeError(w, http.StatusConflict, codeValidation,
			"this account signs in with the blog password; change it on the blog instead")
		return
	}
	if !user.VerifyPassword(u.PasswordHash, body.CurrentPassword) {
		writeError(w, http.StatusUnauthorized, codeAuth, "current password is incorrect")
		return
	}
	if msg := user.ValidatePassword(body.NewPassword); msg != "" {
		writeError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}
	hash, err := user.HashPassword(body.NewPassword)
	if err != nil {
		slog.Error("hash password", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	if err := h.users.UpdateUserPassword(r.Context(), u.ID,
		hash, time.Now().UTC().Format(time.RFC3339)); err != nil {
		slog.Error("update password", "user_id", u.ID, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	slog.Info("password changed", "user_id", u.ID)
	// Changing a password is how someone reacts to a suspected leak, so every
	// other device is signed out and has to log in again with the new password.
	// The device making the request keeps working: locking the user out of the
	// screen they just used would be a surprise, not a security win.
	if h.sessions != nil {
		if err := h.sessions.DeleteOtherSessions(r.Context(), u.ID, claims.SessionID); err != nil {
			// The password did change; report success and log the rest, because
			// failing here would suggest the change did not apply.
			slog.Warn("revoke other sessions", "user_id", u.ID, "error", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// DeleteAccount erases the authenticated account and all of its data.
//
// The password is required even though the caller holds a token: an unattended
// session must not be enough to destroy someone's library.
func (h *Handler) DeleteAccount(w http.ResponseWriter, r *http.Request) {
	claims := ClaimsFrom(r)
	if claims == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "not authenticated")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid JSON body")
		return
	}
	u, err := h.users.GetUserByID(r.Context(), claims.Subject)
	if err != nil || u == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "account no longer exists")
		return
	}
	if !user.VerifyPassword(u.PasswordHash, body.Password) {
		writeError(w, http.StatusUnauthorized, codeAuth, "password is incorrect")
		return
	}
	if err := h.users.DeleteUser(r.Context(), u.ID); err != nil {
		slog.Error("delete account", "user_id", u.ID, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	slog.Info("account deleted", "user_id", u.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// fullNameOf turns an address into a display name: the local part, which is what
// the account was created from and the only thing this server knows about the
// person. An empty result is fine — the client falls back to the email.
func fullNameOf(email string) string {
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	return email
}

// gravatarURL builds an avatar address from the email hash.
//
// Gravatar is used instead of storing an upload: it needs no schema, no bucket
// and no upload endpoint, and every account already has an address. d=404 means
// "no avatar" rather than a generic silhouette, so the client's own placeholder
// shows through and the picture matches what this person sees elsewhere.
func gravatarURL(email string, size int) string {
	sum := md5.Sum([]byte(strings.ToLower(strings.TrimSpace(email))))
	return "https://www.gravatar.com/avatar/" + hex.EncodeToString(sum[:]) +
		"?s=" + strconv.Itoa(size) + "&d=404"
}

// Avatar serves the account's Gravatar image from this origin.
//
// The address is public — it is just an md5 of the email — but Gravatar sends no
// CORS header, so a browser page that fetches it through the service worker gets
// an opaque response and the image is dropped. Serving it here makes the URL
// same-origin: no CORS, no third-party request from the page, and the client's
// own image pipeline works unchanged.
//
// Cached for a day: a Gravatar changes rarely and this endpoint is hit on every
// profile render.
// isMD5Hex reports whether s is exactly 32 lowercase-or-uppercase hex digits.
//
// The avatar id is spliced into an upstream URL, so accepting anything else
// would let a caller redirect the relay wherever it liked.
func isMD5Hex(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// avatarURLFor builds the same-origin avatar URL for an address.
//
// The md5 is exactly what Gravatar is keyed by, so putting it in the query costs
// nothing in secrecy and lets the endpoint stay anonymous — which the client
// needs, because it fetches the avatar with a bare fetch() and no bearer token.
func avatarURLFor(email string) string {
	sum := md5.Sum([]byte(strings.ToLower(strings.TrimSpace(email))))
	return avatarPath + "?e=" + hex.EncodeToString(sum[:])
}

// placeholderAvatar is a neutral silhouette served when an anonymous request
// names no account (no ?e=): the picture frame renders instead of staying
// permanently blank.
var placeholderAvatar = []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="256" height="256" viewBox="0 0 256 256"><rect width="256" height="256" fill="#e2e8f0"/><circle cx="128" cy="96" r="48" fill="#94a3b8"/><path d="M128 160c-52 0-96 32-96 72 0 8 6 12 14 12h164c8 0 14-4 14-12 0-40-44-72-96-72z" fill="#94a3b8"/></svg>`)

func (h *Handler) servePlaceholderAvatar(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(placeholderAvatar)
}

func (h *Handler) Avatar(w http.ResponseWriter, r *http.Request) {
	// Two ways in.
	//
	// ?e=<md5 of the address> is anonymous on purpose. This endpoint exists only
	// to relay a Gravatar — and Gravatar is a public service whose entire lookup
	// key is that md5. The hash reveals nothing an attacker could not compute
	// from an address they already have, so requiring a token buys no secrecy
	// while costing the one thing that matters here: the client fetches this URL
	// with a bare `fetch(url)` and no Authorization header, so a protected
	// endpoint just answers 401 and the avatar stays blank.
	//
	// A bearer token is still accepted, keeping any older caller working.
	sumHex := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("e")))
	if sumHex == "" {
		claims := ClaimsFrom(r)
		if claims == nil {
			// An older client caches avatar_url as a bare path (no ?e=) and
			// fetches it without a bearer token. 401 would keep its avatar blank
			// until the user object refreshes; a placeholder renders in its place.
			h.servePlaceholderAvatar(w)
			return
		}
		u, err := h.users.GetUserByID(r.Context(), claims.Subject)
		if err != nil || u == nil {
			writeError(w, http.StatusNotFound, codeNotFound, "account not found")
			return
		}
		digest := md5.Sum([]byte(strings.ToLower(strings.TrimSpace(u.Email))))
		sumHex = hex.EncodeToString(digest[:])
	} else if !isMD5Hex(sumHex) {
		// The value is spliced into an upstream URL, so it must be exactly a
		// 32-character hex digest — nothing else gets through.
		writeError(w, http.StatusBadRequest, codeValidation, "invalid avatar id")
		return
	}

	size := 256
	if raw := r.URL.Query().Get("size"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 16 && n <= 512 {
			size = n
		}
	}

	base := h.avatarBase
	if base == "" {
		base = defaultAvatarBase
	}
	upstream := strings.TrimRight(base, "/") + "/avatar/" + sumHex +
		"?s=" + strconv.Itoa(size) + "&d=404"

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(upstream)
	if err != nil {
		writeError(w, http.StatusBadGateway, codeServer, "avatar service unreachable")
		return
	}
	defer resp.Body.Close()

	// d=404 means "this address has no avatar", which the client already handles
	// by drawing its own placeholder — passing the 404 through keeps that path.
	if resp.StatusCode != http.StatusOK {
		writeError(w, http.StatusNotFound, codeNotFound, "no avatar for this account")
		return
	}

	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = io.Copy(w, resp.Body)
}
