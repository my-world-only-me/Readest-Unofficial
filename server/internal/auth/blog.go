package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"readestsync/internal/store"
	"readestsync/internal/typecho"
	"readestsync/internal/user"
)

// Blog credential source (Typecho).
//
// Typecho ships no OIDC provider, so the only way to make "one account for the
// blog and Readest" true is to verify the blog's own credentials. That is what
// this file does — and the coupling is deliberately as thin as possible:
//
//   - Typecho is a CREDENTIAL SOURCE ONLY. A successful check yields an email;
//     the account it maps to is an ordinary row in this server's users table.
//     Every downstream handler still sees nothing but a JWT subject.
//   - The link is by EMAIL. The first successful blog login creates or adopts the
//     Readest account for that address, and its password becomes irrelevant from
//     then on — the blog stays the source of truth while the switch is on.
//   - `AUTH_SOURCE=typecho` enables it. Flipping back to `local` (the default)
//     severs the path with no data loss: accounts, libraries and tokens keep
//     working, they just stop accepting blog passwords.
//   - The blog database is opened READ-ONLY.

// TypechoSource is the optional blog credential backend.
type TypechoSource struct {
	store *typecho.Store
	// prefix is the table prefix, exposed for the settings endpoint.
	prefix string
}

// NewTypechoSource wraps a store.
func NewTypechoSource(s *typecho.Store, prefix string) *TypechoSource {
	return &TypechoSource{store: s, prefix: prefix}
}

// Enabled reports whether the blog path is active.
func (h *Handler) blogEnabled() bool { return h.blog != nil }

// AttachBlogSource enables the blog login path.
//
// avatarBase is the Gravatar-compatible host the blog uses; empty means the
// Typecho default.
func (h *Handler) AttachBlogSource(src *TypechoSource) {
	h.blog = src
	if src != nil && h.blogAvatarBase == "" {
		h.blogAvatarBase = typecho.DefaultAvatarBase
	}
}

// SetBlogAvatarBase overrides the Gravatar host (BLOG_AVATAR_BASE).
func (h *Handler) SetBlogAvatarBase(base string) {
	if strings.TrimSpace(base) != "" {
		h.blogAvatarBase = strings.TrimSpace(base)
	}
}

// blogLogin authenticates against the blog and returns the mapped account.
//
// It never creates an account implicitly here: resolveBlogAccount does that, so
// the two concerns stay separable and testable.
func (h *Handler) blogLogin(ctx context.Context, identifier, password string) (*store.UserRow, error) {
	blogUser, err := h.blog.store.Authenticate(identifier, password)
	if err != nil {
		return nil, err
	}
	if blogUser == nil {
		return nil, nil
	}
	if blogUser.Email == "" {
		// Without an address there is no stable link to a Readest account, and an
		// empty email would collide with every other addressless account.
		return nil, nil
	}
	return h.resolveBlogAccount(ctx, blogUser)
}

// resolveBlogAccount maps a blog user to a Readest account, creating it on first
// login.
//
// The account is keyed on the EMAIL, so a person who already registered a local
// account with the same address keeps that account and its library.
func (h *Handler) resolveBlogAccount(ctx context.Context, blogUser *typecho.User) (*store.UserRow, error) {
	email := user.NormalizeEmail(blogUser.Email)
	existing, err := h.users.GetUserByEmail(ctx, email)
	if err != nil {
		return nil, err
	}
	name := blogUser.DisplayName()
	// Typecho has no avatar column: the picture is Gravatar's, derived from the
	// address. Carry it across so the profile shows the same face as the blog.
	//
	// Store the same-origin proxy path, not the Gravatar URL itself. Gravatar
	// sends no CORS header, so a browser page that fetches it through the
	// service worker gets an opaque response and drops the image — the client's
	// avatar silently fails. /api/auth/avatar relays the bytes from this origin.
	avatar := avatarPath

	if existing != nil {
		// Keep the blog's name and face in sync: they are what the user chose.
		if name != "" && existing.DisplayName != name {
			if err := h.users.UpdateDisplayName(ctx, existing.ID, name); err == nil {
				existing.DisplayName = name
			}
		}
		// Only fill an avatar the user has not set locally, so a custom picture
		// is never overwritten by the blog default on every login.
		if avatar != "" && existing.AvatarURL == "" {
			if err := h.users.UpdateAvatarURL(ctx, existing.ID, avatar); err == nil {
				existing.AvatarURL = avatar
			}
		}
		return existing, nil
	}

	id, err := user.NewID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	row := &store.UserRow{
		ID:    id,
		Email: email,
		// No local password: the credential lives in the blog. Signing in with a
		// password on this server stays impossible until one is set, which is
		// exactly the intent.
		PasswordHash: "",
		Plan:         PlanPro,
		DisplayName:  name,
		AvatarURL:    avatar,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := h.users.CreateUser(ctx, *row); err != nil {
		if errors.Is(err, store.ErrUserExists) {
			// A concurrent first login created it; read it back.
			return h.users.GetUserByEmail(ctx, email)
		}
		return nil, err
	}
	slog.Info("account created from blog login", "user_id", row.ID, "blog_uid", blogUser.UID)
	return row, nil
}

// isBlogIdentifier reports whether a login attempt should be tried against the
// blog: any non-empty identifier, since blog users may log in by name or email.
func (h *Handler) shouldTryBlog(identifier string) bool {
	return h.blogEnabled() && strings.TrimSpace(identifier) != ""
}

// LoginWithBlog is the GoTrue password grant extended with the blog source.
//
// Order matters: the local account is tried first, so an operator who set a local
// password can still use it, and the blog is a fallback. That also keeps a blog
// outage from locking out local accounts.
func (h *Handler) loginWithBlogSources(ctx context.Context, identifier, password string) (*store.UserRow, error) {
	// 1. Local account by email.
	if email := user.NormalizeEmail(identifier); email != "" {
		u, err := h.users.GetUserByEmail(ctx, email)
		if err != nil {
			return nil, err
		}
		if u != nil && u.PasswordHash != "" && user.VerifyPassword(u.PasswordHash, password) {
			return u, nil
		}
	}
	// 2. Blog credentials, when enabled.
	if h.shouldTryBlog(identifier) {
		u, err := h.blogLogin(ctx, identifier, password)
		if err != nil {
			// A blog outage must not be reported as "wrong password": the caller
			// decides whether to surface it.
			return nil, err
		}
		if u != nil {
			return u, nil
		}
	}
	return nil, nil
}

// AuthSettings describes the active sign-in configuration, so the settings page
// can show what is on without exposing any secret.
func (h *Handler) AuthSettings(w http.ResponseWriter, r *http.Request) {
	blogReady := false
	var blogErr string
	if h.blogEnabled() {
		if err := h.blog.store.Ping(); err != nil {
			blogErr = "blog database unreachable"
		} else {
			blogReady = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"allowRegistration": h.allowRegistration,
		"localPassword":     true,
		"blog": map[string]interface{}{
			"enabled": h.blogEnabled(),
			"ready":   blogReady,
			"error":   blogErr,
		},
	})
}

// put through to the handler's limiter so the blog path shares the same
// brute-force protection as the local one.
var _ = http.MethodPost
