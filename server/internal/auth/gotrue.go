package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"readestsync/internal/store"
	"readestsync/internal/user"
)

// Supabase GoTrue compatibility.
//
// The stock Readest client (and every build derived from it, including the
// "unlocked" builds) does not POST to this server's own endpoints. It runs
// supabase-js, which talks to the GoTrue wire protocol:
//
//	POST /auth/v1/token?grant_type=password   {email,password} → session
//	POST /auth/v1/token?grant_type=refresh_token
//	GET  /auth/v1/user                       Bearer <access_token>
//	POST /auth/v1/logout
//
// When the client's runtime config points at a self-hosted server, all of those
// URLs resolve against that origin. Without them the app's login screen fails
// with a network error before the user can reach any of the endpoints this
// server does implement — the sync protocol itself is never the problem.
//
// supabase-js reads `access_token`, `refresh_token`, `expires_at`/`expires_in`
// and `user.{id,email,...}`, so the responses below reproduce that shape and
// nothing more.

// sessionTTL mirrors tokenTTL: the access token is the same HS256 JWT the rest
// of the server verifies.
const sessionTTL = tokenTTL

// supabaseUser is the user object supabase-js expects.
type supabaseUser struct {
	ID           string                 `json:"id"`
	Aud          string                 `json:"aud"`
	Role         string                 `json:"role"`
	Email        string                 `json:"email"`
	EmailConfirm bool                   `json:"email_confirmed_at,omitted"`
	CreatedAt    string                 `json:"created_at,omitempty"`
	UpdatedAt    string                 `json:"updated_at,omitempty"`
	AppMetadata  map[string]interface{} `json:"app_metadata"`
	UserMetadata map[string]interface{} `json:"user_metadata"`
	Identities   []interface{}          `json:"identities"`
}

// supabaseSession is the token response supabase-js parses.
type supabaseSession struct {
	AccessToken  string       `json:"access_token"`
	TokenType    string       `json:"token_type"`
	ExpiresIn    int64        `json:"expires_in"`
	ExpiresAt    int64        `json:"expires_at"`
	RefreshToken string       `json:"refresh_token"`
	User         supabaseUser `json:"user"`
}

func (h *Handler) supabaseUserFor(u *store.UserRow) supabaseUser {
	// The profile header reads `user_metadata.full_name` for the nickname and
	// `picture`/`avatar_url` for the image. Returning the email as the name is
	// what keeps a fresh account from displaying a bare "-".
	name := u.DisplayName
	if name == "" {
		name = u.Email
	}
	meta := map[string]interface{}{
		"email":     u.Email,
		"full_name": name,
	}
	// Both keys are emitted: the header tries `picture` first, then
	// `avatar_url`, and other Supabase-shaped consumers read only one of them.
	//
	// Always the same-origin proxy path, never the stored value. Accounts created
	// by the blog login carry a Gravatar URL in avatar_url (cn.cravatar.com, from
	// before that path was changed), and handing it back makes the browser fetch
	// a cross-origin image the service worker then drops — the avatar stays blank
	// with a CORS error in the console. /api/auth/avatar relays the bytes from
	// this origin, so the stored value is irrelevant here.
	meta["avatar_url"] = avatarURLFor(u.Email)
	meta["picture"] = avatarURLFor(u.Email)
	return supabaseUser{
		ID:           u.ID,
		Aud:          "authenticated",
		Role:         "authenticated",
		Email:        u.Email,
		EmailConfirm: true,
		CreatedAt:    u.CreatedAt,
		UpdatedAt:    u.UpdatedAt,
		AppMetadata: map[string]interface{}{
			"provider":  "email",
			"providers": []string{"email"},
		},
		UserMetadata: meta,
		Identities:   []interface{}{},
	}
}

// session builds the token pair for an account.
//
// `refresh_token` is the account id signed into a JWT of its own so the refresh
// grant can be verified without a server-side session table. It carries a
// distinct audience claim, so an access token can never be replayed as a
// refresh token or the other way round.
func (h *Handler) session(u *store.UserRow) (*supabaseSession, error) {
	// The quota bar is read from the token, so the figure has to travel with it
	// here too — this is the path the desktop and mobile apps actually use.
	var used int64
	if h.usage != nil {
		// A measurement failure must not block sign-in; the bar then reads 0,
		// exactly as it did before this was wired up.
		used, _ = h.usage(context.WithoutCancel(context.Background()), u.ID)
	}
	access, err := h.svc.IssueTokenWithQuota(u.ID, u.Email, u.Plan, used, 0)
	if err != nil {
		return nil, err
	}
	refresh, err := h.svc.IssueRefreshToken(u.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &supabaseSession{
		AccessToken:  access,
		TokenType:    "bearer",
		ExpiresIn:    int64(sessionTTL.Seconds()),
		ExpiresAt:    now.Add(sessionTTL).Unix(),
		RefreshToken: refresh,
		User:         h.supabaseUserFor(u),
	}, nil
}

// supabaseError writes the error envelope supabase-js understands:
// GoTrue returns {"error","error_description"} (and sometimes {"msg"}).
func supabaseError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"error_description": message,
		"msg":               message,
	})
}

// GoTrueToken serves POST /auth/v1/token?grant_type=...
func (h *Handler) GoTrueToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	// Read the body ONCE. supabase-js has shipped both shapes — the grant in
	// the query string and the grant inside the body — and the handlers below
	// need the body either way, so it is buffered here and replayed.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		supabaseError(w, http.StatusBadRequest, "invalid_request", "could not read the request body")
		return
	}

	grant := r.URL.Query().Get("grant_type")
	if grant == "" {
		var probe struct {
			GrantType string `json:"grant_type"`
		}
		_ = json.Unmarshal(raw, &probe)
		grant = probe.GrantType
	}

	// Replay the buffered body for the grant handler.
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))

	switch grant {
	case "password":
		h.gotruePasswordGrant(w, r)
	case "refresh_token":
		h.gotrueRefreshGrant(w, r)
	default:
		supabaseError(w, http.StatusBadRequest, "unsupported_grant_type",
			"grant_type is not supported by this server")
	}
}

// gotruePasswordGrant implements the email/password login supabase-js uses.
func (h *Handler) gotruePasswordGrant(w http.ResponseWriter, r *http.Request) {
	if h.limiter != nil {
		if ok, wait := h.limiter.Allow(r); !ok {
			w.Header().Set("Retry-After", formatSeconds(wait))
			supabaseError(w, http.StatusTooManyRequests, "over_request_rate_limit",
				"too many failed attempts, try again later")
			return
		}
	}
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		supabaseError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	email := user.NormalizeEmail(body.Email)
	if email == "" || body.Password == "" {
		supabaseError(w, http.StatusBadRequest, "invalid_request", "email and password are required")
		return
	}

	u, err := h.loginWithBlogSources(r.Context(), body.Email, body.Password)
	if err != nil {
		// A blog database that is down is a server fault, not a bad password:
		// reporting it as invalid_grant would send the user chasing a typo.
		slog.Error("gotrue login", "error", err)
		supabaseError(w, http.StatusServiceUnavailable, "unexpected_failure",
			"the credential store is unavailable, try again later")
		return
	}
	// Same response for "no such account" and "wrong password": telling them
	// apart would let an attacker enumerate accounts.
	if u == nil {
		if h.limiter != nil {
			h.limiter.RecordFailure(r)
		}
		supabaseError(w, http.StatusBadRequest, "invalid_grant", "Invalid login credentials")
		return
	}
	if h.limiter != nil {
		h.limiter.RecordSuccess(r)
	}

	sess, err := h.session(u)
	if err != nil {
		slog.Error("gotrue build session", "user_id", u.ID, "error", err)
		supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sess)
}

// gotrueRefreshGrant exchanges a refresh token for a new session.
func (h *Handler) gotrueRefreshGrant(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		supabaseError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	userID, err := h.svc.VerifyRefreshToken(body.RefreshToken)
	if err != nil {
		// An expired or forged refresh token means the client must sign in again.
		supabaseError(w, http.StatusBadRequest, "invalid_grant", "Invalid Refresh Token: Refresh Token Not Found")
		return
	}
	u, err := h.users.GetUserByID(r.Context(), userID)
	if err != nil || u == nil {
		// The account was deleted: the session must stop, not silently renew.
		supabaseError(w, http.StatusBadRequest, "invalid_grant", "Invalid Refresh Token: Refresh Token Not Found")
		return
	}
	sess, err := h.session(u)
	if err != nil {
		slog.Error("gotrue refresh session", "user_id", u.ID, "error", err)
		supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sess)
}

// GoTrueUser serves GET /auth/v1/user and the signup/update verbs supabase-js
// may send to the same path.
func (h *Handler) GoTrueUser(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		claims := ClaimsFrom(r)
		if claims == nil {
			supabaseError(w, http.StatusUnauthorized, "invalid_jwt", "not authenticated")
			return
		}
		u, err := h.users.GetUserByID(r.Context(), claims.Subject)
		if err != nil {
			slog.Error("gotrue user lookup", "user_id", claims.Subject, "error", err)
			supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
			return
		}
		if u == nil {
			supabaseError(w, http.StatusUnauthorized, "invalid_jwt", "account no longer exists")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h.supabaseUserFor(u))
	case http.MethodPut:
		// supabase-js uses PUT for updateUser (email / password changes).
		h.gotrueUpdateUser(w, r)
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// gotrueUpdateUser backs supabase-js's updateUser(): the only fields worth
// honouring here are the password and the email.
func (h *Handler) gotrueUpdateUser(w http.ResponseWriter, r *http.Request) {
	claims := ClaimsFrom(r)
	if claims == nil {
		supabaseError(w, http.StatusUnauthorized, "invalid_jwt", "not authenticated")
		return
	}
	var body struct {
		Password string `json:"password"`
		Email    string `json:"email"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		supabaseError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	u, err := h.users.GetUserByID(r.Context(), claims.Subject)
	if err != nil || u == nil {
		supabaseError(w, http.StatusUnauthorized, "invalid_jwt", "account no longer exists")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if body.Email != "" {
		email := user.NormalizeEmail(body.Email)
		if msg := user.ValidateEmail(email); msg != "" {
			supabaseError(w, http.StatusUnprocessableEntity, "validation_failed", msg)
			return
		}
		if err := h.users.UpdateUserEmail(r.Context(), u.ID, email, now); err != nil {
			if errors.Is(err, store.ErrUserExists) {
				supabaseError(w, http.StatusUnprocessableEntity, "email_exists", "that email is already in use")
				return
			}
			supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
			return
		}
		u.Email = email
	}
	if body.Password != "" {
		if msg := user.ValidatePassword(body.Password); msg != "" {
			supabaseError(w, http.StatusUnprocessableEntity, "validation_failed", msg)
			return
		}
		hash, err := user.HashPassword(body.Password)
		if err != nil {
			supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
			return
		}
		if err := h.users.UpdateUserPassword(r.Context(), u.ID, hash, now); err != nil {
			supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h.supabaseUserFor(u))
}

// GoTrueSignup serves POST /auth/v1/signup.
//
// It exists so the client's "sign up" path reports the server's real answer
// instead of a network error. Registration policy is unchanged: unless the
// operator opened it, this refuses.
func (h *Handler) GoTrueSignup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		supabaseError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	email := user.NormalizeEmail(body.Email)

	// An existing account is reported the way GoTrue does when email
	// confirmation is off: a user with no session, never a hint that the
	// address is taken by someone else's password.
	if u, err := h.users.GetUserByEmail(r.Context(), email); err == nil && u != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h.supabaseUserFor(u))
		return
	}

	if !h.allowRegistration {
		supabaseError(w, http.StatusForbidden, "signup_disabled",
			"registration is disabled on this server; ask the operator for an account")
		return
	}
	if msg := user.ValidateEmail(email); msg != "" {
		supabaseError(w, http.StatusUnprocessableEntity, "validation_failed", msg)
		return
	}
	if msg := user.ValidatePassword(body.Password); msg != "" {
		supabaseError(w, http.StatusUnprocessableEntity, "validation_failed", msg)
		return
	}
	hash, err := user.HashPassword(body.Password)
	if err != nil {
		supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
		return
	}
	id, err := user.NewID()
	if err != nil {
		supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	row := &store.UserRow{
		ID: id, Email: email, PasswordHash: hash, Plan: PlanPro,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := h.users.CreateUser(r.Context(), *row); err != nil {
		if errors.Is(err, store.ErrUserExists) {
			supabaseError(w, http.StatusUnprocessableEntity, "user_already_exists",
				"an account with that email already exists")
			return
		}
		supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
		return
	}
	slog.Info("account created via gotrue signup", "user_id", id)
	// With email confirmation disabled, GoTrue returns the session immediately.
	sess, err := h.session(row)
	if err != nil {
		supabaseError(w, http.StatusInternalServerError, "unexpected_failure", "internal server error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sess)
}

// GoTrueLogout serves POST /auth/v1/logout. Tokens are stateless, so this only
// has to answer successfully: the client discards them.
func (h *Handler) GoTrueLogout(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

// GoTrueSettings serves GET /auth/v1/settings, which supabase-js fetches to
// decide which sign-in methods the instance offers.
func (h *Handler) GoTrueSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"external": map[string]bool{
			"github": false, "google": false, "apple": false,
		},
		"disable_signup":     !h.allowRegistration,
		"mailer_autoconfirm": true,
		"phone_autoconfirm":  false,
		"sms_provider":       "",
		"external_labels":    map[string]string{},
	})
}

// GoTrueHealth serves GET /auth/v1/health.
func (h *Handler) GoTrueHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"name": "readest-sync", "version": "compat"})
}

// formatSeconds renders a duration as whole seconds for Retry-After.
func formatSeconds(d time.Duration) string {
	s := int(d.Seconds())
	if s < 1 {
		s = 1
	}
	return strings.TrimSpace(itoa(s))
}

// itoa avoids importing strconv in four places.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
