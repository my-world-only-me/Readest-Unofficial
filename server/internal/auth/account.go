package auth

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// Profile editing and the account-scoped destructive actions.
//
// These take the account id as an argument rather than reading it from the
// request context: the context key lives in the middleware package, which
// imports this one, so importing middleware here would be a cycle. main wires
// the id through instead, keeping the single "who is this" decision in
// middleware.RequireAuth.

// DeleteAccountFor erases an account and everything it owns.
//
// This backs the profile page's "delete account" button, whose request carries
// no body and therefore no password. The bearer token and the client's own
// confirmation are the gates here; DeleteAccount (POST /api/auth/account) is the
// stricter variant that also proves knowledge of the password.
func (h *Handler) DeleteAccountFor(w http.ResponseWriter, r *http.Request, userID string) {
	u, err := h.users.GetUserByID(r.Context(), userID)
	if err != nil {
		slog.Error("user delete lookup", "user_id", userID, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	if u == nil {
		// Already gone: a retry after a lost response is a no-op, not an error
		// the user cannot act on.
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if err := h.users.DeleteUser(r.Context(), userID); err != nil {
		slog.Error("user delete", "user_id", userID, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	slog.Info("account deleted", "user_id", userID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// DeleteLibraryFor erases an account's synced library but keeps the account.
//
// Uploaded files are not rows, so they are not touched here: the client purges
// each book through /api/storage/purge as part of the same action.
func (h *Handler) DeleteLibraryFor(w http.ResponseWriter, r *http.Request, userID string) {
	if err := h.users.DeleteUserLibrary(r.Context(), userID); err != nil {
		slog.Error("delete library", "user_id", userID, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	slog.Info("library deleted", "user_id", userID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// UpdateProfile serves POST /api/auth/profile.
//
// The profile header renders `user_metadata.full_name` and the avatar; without
// this endpoint a nickname could never be set, and the header would show the
// email (or a bare placeholder) forever.
func (h *Handler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	claims := ClaimsFrom(r)
	if claims == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "not authenticated")
		return
	}
	var body struct {
		FullName  *string `json:"fullName"`
		AvatarURL *string `json:"avatarUrl"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid JSON body")
		return
	}
	u, err := h.users.GetUserByID(r.Context(), claims.Subject)
	if err != nil || u == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "account no longer exists")
		return
	}
	if body.FullName != nil {
		name := normalizeDisplayName(*body.FullName)
		if msg := validateDisplayName(name); msg != "" {
			writeError(w, http.StatusBadRequest, codeValidation, msg)
			return
		}
		if err := h.users.UpdateDisplayName(r.Context(), u.ID, name); err != nil {
			slog.Error("update display name", "user_id", u.ID, "error", err)
			writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
			return
		}
		u.DisplayName = name
	}
	if body.AvatarURL != nil {
		avatar := trimSpace(*body.AvatarURL)
		if msg := validateAvatarURL(avatar); msg != "" {
			writeError(w, http.StatusBadRequest, codeValidation, msg)
			return
		}
		if err := h.users.UpdateAvatarURL(r.Context(), u.ID, avatar); err != nil {
			slog.Error("update avatar", "user_id", u.ID, "error", err)
			writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
			return
		}
		u.AvatarURL = avatar
	}
	name := u.DisplayName
	if name == "" {
		name = u.Email
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"user": map[string]string{
			"id":          u.ID,
			"email":       u.Email,
			"displayName": name,
			"avatarUrl":   u.AvatarURL,
			"plan":        u.Plan,
		},
	})
}
