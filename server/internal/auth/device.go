package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"readestsync/internal/store"
)

// Device authorization grant (RFC 8628).
//
// A reader with no keyboard — KOReader's "Sign in with a code", Readest's QR
// sign-in, a CrossPoint card — shows a short code, the owner approves it in a
// signed-in browser, and the device polls for its token. The client speaks this
// flow at /api/auth/device/{code,token,approve}.
//
// The user-code alphabet is consonants only, as RFC 8628 recommends: a code never
// spells a word and survives being misread off a screen.

const (
	// deviceCodeTTL is how long a code may be approved before it expires.
	deviceCodeTTL = 10 * time.Minute
	// devicePollInterval is what the client is told to wait between polls.
	devicePollInterval = 5
	// userCodeAlphabet is consonants only.
	userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
)

// newUserCode returns "ABCD-EFGH".
func newUserCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	letters := make([]byte, 8)
	for i := range b {
		letters[i] = userCodeAlphabet[int(b[i])%len(userCodeAlphabet)]
	}
	return string(letters[:4]) + "-" + string(letters[4:]), nil
}

// normalizeUserCode accepts what a person types: any case, spaces or dashes.
func normalizeUserCode(v string) string {
	letters := strings.ToUpper(strings.TrimSpace(v))
	letters = strings.NewReplacer("-", "", " ", "", "_", "").Replace(letters)
	if len(letters) != 8 {
		return ""
	}
	for _, r := range letters {
		if !strings.ContainsRune(userCodeAlphabet, r) {
			return ""
		}
	}
	return letters[:4] + "-" + letters[4:]
}

// hashDeviceCode stores only the digest, so a database read cannot mint a token.
func hashDeviceCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// newDeviceCode returns an opaque secret for the device to poll with.
func newDeviceCode() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// DeviceCode serves POST /api/auth/device/code.
func (h *Handler) DeviceCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if h.devices == nil {
		writeError(w, http.StatusServiceUnavailable, codeServer,
			"device sign-in is not available on this server")
		return
	}
	deviceCode, err := newDeviceCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeServer, "could not create a code")
		return
	}
	userCode, err := newUserCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeServer, "could not create a code")
		return
	}
	now := time.Now().UTC()
	if err := h.devices.CreateDeviceCode(r.Context(), store.DeviceCodeRow{
		DeviceCodeHash: hashDeviceCode(deviceCode),
		UserCode:       userCode,
		ExpiresAt:      now.Add(deviceCodeTTL).Format(time.RFC3339),
		CreatedAt:      now.Format(time.RFC3339),
	}); err != nil {
		slog.Error("create device code", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "could not create a code")
		return
	}
	// Expired codes are cleared here, so a deployment without traffic does not
	// accumulate them forever.
	if n, err := h.devices.DeleteExpiredDeviceCodes(r.Context(), now.Format(time.RFC3339)); err == nil && n > 0 {
		slog.Debug("cleared expired device codes", "count", n)
	}

	link := h.publicBaseURL + "/link"
	if h.publicBaseURL == "" {
		link = "/link"
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"device_code":               deviceCode,
		"user_code":                 userCode,
		"verification_uri":          link,
		"verification_uri_complete": link + "?code=" + userCode,
		"expires_in":                int(deviceCodeTTL.Seconds()),
		"interval":                  devicePollInterval,
	})
}

// DeviceApprove serves POST /api/auth/device/approve {user_code}.
func (h *Handler) DeviceApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	claims := ClaimsFrom(r)
	if claims == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "not authenticated")
		return
	}
	if h.devices == nil {
		writeError(w, http.StatusServiceUnavailable, codeServer,
			"device sign-in is not available on this server")
		return
	}
	var body struct {
		UserCode string `json:"user_code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid JSON body")
		return
	}
	code := normalizeUserCode(body.UserCode)
	if code == "" {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid code")
		return
	}
	ok, err := h.devices.ApproveDeviceCode(r.Context(), code, claims.Subject, claims.Email,
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		slog.Error("approve device code", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "could not approve the code")
		return
	}
	if !ok {
		// Same answer for "no such code" and "expired": distinguishing them would
		// let someone probe for live codes.
		writeError(w, http.StatusNotFound, codeValidation, "code not found or expired")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// DeviceToken serves POST /api/auth/device/token {device_code}.
//
// RFC 8628 polling: 400 authorization_pending until the owner approves, the token
// exactly once after that. The row is deleted when claimed, so a second poll
// cannot mint a second token.
func (h *Handler) DeviceToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if h.devices == nil {
		writeError(w, http.StatusServiceUnavailable, codeServer,
			"device sign-in is not available on this server")
		return
	}
	var body struct {
		DeviceCode string `json:"device_code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid JSON body")
		return
	}
	if body.DeviceCode == "" {
		writeError(w, http.StatusBadRequest, codeValidation, "device_code is required")
		return
	}

	row, err := h.devices.ClaimDeviceCode(r.Context(), hashDeviceCode(body.DeviceCode),
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		slog.Error("claim device code", "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	if row == nil {
		// Either pending or expired; the client treats both as "keep polling or
		// start over", so the message names both.
		writeError(w, http.StatusBadRequest, codeValidation,
			"authorization_pending: the code has not been approved yet, or has expired")
		return
	}

	u, err := h.users.GetUserByID(r.Context(), row.UserID)
	if err != nil || u == nil {
		writeError(w, http.StatusUnauthorized, codeAuth, "account no longer exists")
		return
	}
	agent := "device-code"
	if a := r.Header.Get("User-Agent"); a != "" {
		agent = a
	}
	tok, err := h.svc.IssueTokenWithQuota(u.ID, u.Email, u.Plan, 0, 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeServer, "could not issue a token")
		return
	}
	if claims, err := h.svc.VerifyToken(tok); err == nil {
		h.recordSession(context.WithoutCancel(r.Context()), u.ID, claims.SessionID, agent)
	}
	// Shaped like a password sign-in so the device stores it the same way.
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"access_token":  tok,
		"token_type":    "bearer",
		"expires_in":    int(tokenTTL.Seconds()),
		"refresh_token": "",
		"user": map[string]string{
			"id":    u.ID,
			"email": u.Email,
		},
	})
}

// SetPublicBaseURL records the origin used in the verification link.
func (h *Handler) SetPublicBaseURL(base string) { h.publicBaseURL = strings.TrimRight(base, "/") }
