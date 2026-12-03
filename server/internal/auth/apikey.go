package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// Supabase-style API keys.
//
// supabase-js sends `apikey: <anon key>` on every request, including the auth
// calls. The stock client lets the operator fill that field in when pointing at a
// self-hosted server, and its placeholder promises the key only matters when the
// deployment runs its own account backend.
//
// This server does run its own account backend, so there are two coherent
// positions, and both are supported here:
//
//   - No key configured (the default): the header is accepted and ignored. The
//     bearer token is the only credential, which is what makes "leave it blank"
//     work.
//   - A key configured (SUPABASE_ANON_KEY): the header must match it. That turns
//     the key into a cheap gate in front of the auth endpoints — the same role
//     the anon key plays upstream, where it only identifies the project and is
//     public by design.
//
// The key is NOT an authorization decision. It is public in every Supabase
// deployment, so treating it as a secret would be theatre; it gates volume, not
// identity. Row ownership is still decided by the verified JWT subject alone.

// APIKeyGate validates the `apikey` header when one is configured.
type APIKeyGate struct {
	// expected is the configured key; empty disables the check.
	expected string
	// digest lets the comparison run in constant time without keeping the raw
	// key in a second place.
	digest [32]byte
}

// NewAPIKeyGate builds a gate. An empty key means "do not check".
func NewAPIKeyGate(key string) *APIKeyGate {
	g := &APIKeyGate{expected: strings.TrimSpace(key)}
	if g.expected != "" {
		g.digest = sha256.Sum256([]byte(g.expected))
	}
	return g
}

// Enabled reports whether a key is enforced.
func (g *APIKeyGate) Enabled() bool { return g != nil && g.expected != "" }

// Check reports whether the request may proceed.
//
// A missing or wrong key is refused with the error shape supabase-js expects, so
// the client shows its own message instead of a generic network failure.
func (g *APIKeyGate) Check(r *http.Request) (ok bool, message string) {
	if !g.Enabled() {
		return true, ""
	}
	provided := strings.TrimSpace(r.Header.Get("apikey"))
	if provided == "" {
		// supabase-js also sends the key as a bearer on unauthenticated calls to
		// /auth/v1/*, so accept it there rather than failing a client that only
		// filled the URL.
		auth := r.Header.Get("Authorization")
		if strings.HasPrefix(auth, "Bearer ") {
			provided = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if provided == "" {
		return false, "No API key found in request"
	}
	got := sha256.Sum256([]byte(provided))
	if subtle.ConstantTimeCompare(got[:], g.digest[:]) != 1 {
		return false, "Invalid API key"
	}
	return true, ""
}

// Middleware wraps a handler with the gate.
func (g *APIKeyGate) Middleware(next http.Handler) http.Handler {
	if !g.Enabled() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A CORS preflight never carries the header by design; letting it through
		// is what allows the real request to be attempted at all.
		if r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if ok, msg := g.Check(r); !ok {
			supabaseError(w, http.StatusUnauthorized, "invalid_api_key", msg)
			return
		}
		next.ServeHTTP(w, r)
	})
}
