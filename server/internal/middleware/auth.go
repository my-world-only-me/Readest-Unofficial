package middleware

import (
	"context"
	"net/http"
	"strings"

	"readestsync/internal/auth"
)

type ctxKey struct{}

var userKey ctxKey = struct{}{}

// RequireAuth validates the bearer token and puts the account id into the
// request context.
//
// Every downstream handler reads the account from `UserID(r)`; nothing else may
// parse the Authorization header, so there is exactly one place where identity
// is decided.
func RequireAuth(svc *auth.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.Header.Get("Authorization")
		if !strings.HasPrefix(raw, "Bearer ") {
			writeAuthError(w, "missing token")
			return
		}
		claims, err := svc.VerifyToken(strings.TrimPrefix(raw, "Bearer "))
		if err != nil {
			writeAuthError(w, "invalid token")
			return
		}
		ctx := auth.WithClaims(r.Context(), claims)
		ctx = WithUserID(ctx, claims.Subject)
		// Record activity so the device list shows when a device was last used.
		// Without this it would forever show the login time, which is worse than
		// showing nothing: the number looks authoritative and is wrong.
		if touch != nil && claims.SessionID != "" {
			touch(ctx, claims.SessionID)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ActivitySink records that a session was used.
type ActivitySink func(ctx context.Context, sessionID string)

// touch is installed once at startup. It is a package variable rather than a
// parameter so RequireAuth keeps its existing signature — every call site,
// including the tests, would otherwise have to change.
var touch ActivitySink

// SetActivitySink installs the recorder.
func SetActivitySink(s ActivitySink) { touch = s }

// UserID returns the authenticated account id, or "" when unauthenticated.
func UserID(r *http.Request) string {
	if v, ok := r.Context().Value(userKey).(string); ok {
		return v
	}
	return ""
}

// WithUserID stamps the account id into a context the way RequireAuth does.
//
// Exported so tests can present a request as an authenticated account without
// minting a real token; production paths must still go through RequireAuth, which
// is the only place identity is decided.
func WithUserID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, userKey, id)
}

func writeAuthError(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"` + message + `","code":"AUTH"}`))
}
