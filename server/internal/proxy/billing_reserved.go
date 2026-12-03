package proxy

import (
	"net/http"
	"os"
	"strings"
)

// Billing endpoints that are implemented but stay disabled.
//
// Upstream these exist for a paid storefront: `stripe/check` confirms a checkout
// session and grants the entitlement, `gift/reconcile` is a cron sweep that claims
// gift cards for newly confirmed emails. A self-hosted deployment has no
// storefront, so both are wired up but gated off with the same shape the upstream
// routes use — 503 when unconfigured, 401 on a bad token — so enabling them later
// is a configuration change, not a code change.

// StripeCheckTokenEnv names the token that would enable /api/stripe/check.
const StripeCheckTokenEnv = "STRIPE_CHECK_TOKEN"

// StripeCheck serves POST /api/stripe/check.
//
// With no token configured it answers 503 disabled, exactly like the upstream
// route does when its storefront is absent. The handler never pretends to grant an
// entitlement: a lie here would silently mark an account as paid.
func StripeCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if strings.TrimSpace(os.Getenv(StripeCheckTokenEnv)) == "" {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]interface{}{
			"disabled": true,
			"error":    "checkout is not configured on this server",
		})
		return
	}
	// A real deployment would verify the session with the payment provider here.
	writeAPIError(w, http.StatusNotImplemented, "VALIDATION",
		"checkout verification is not implemented; this server has no storefront")
}

// GiftReconcileTokenEnv names the token that would enable /api/gift/reconcile.
const GiftReconcileTokenEnv = "GIFT_RECONCILE_TOKEN"

// GiftReconcile serves POST /api/gift/reconcile.
//
// Same gate as upstream: 503 when no token is configured, 401 when the header does
// not match it. Kept as a placeholder so a cron entry pointing here reports
// "disabled" instead of 404.
func GiftReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	expected := strings.TrimSpace(os.Getenv(GiftReconcileTokenEnv))
	if expected == "" {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]interface{}{
			"disabled": true,
		})
		return
	}
	if strings.TrimSpace(r.Header.Get("x-gift-token")) != expected {
		writeAPIError(w, http.StatusUnauthorized, "AUTH", "unauthorized")
		return
	}
	// Nothing to reconcile: this server sells and grants nothing.
	writeJSON(w, map[string]interface{}{
		"claimed":  0,
		"resynced": 0,
		"cleared":  0,
	})
}
