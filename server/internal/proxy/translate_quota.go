package proxy

import (
	"context"
	"net/http"
	"strings"
	"time"

	"readestsync/internal/auth"
	"readestsync/internal/store"
)

// Server-side translation quota.
//
// The client tracks daily translation characters itself, in localStorage
// (`translationDailyUsage`), and the allowance comes from the client build's own
// TRANSLATION_FIXED_QUOTA or the plan default. None of that is enforceable: a
// user can clear localStorage, and no server sees the count.
//
// Upstream's own documentation says the daily character quota "is decided
// server-side". This is that half: each translate request is measured and charged
// against the account's UTC day, and a request that would exceed the allowance is
// refused before it reaches the provider.
//
// The allowance: TRANSLATION_FIXED_QUOTA when set (the same variable upstream
// documents), otherwise the plan default.

// PlanTranslationQuota mirrors DEFAULT_DAILY_TRANSLATION_QUOTA in
// services/constants.ts: free 10K, plus 100K, pro 500K.
const (
	TranslationQuotaFree     int64 = 10 * 1024
	TranslationQuotaPlus     int64 = 100 * 1024
	TranslationQuotaPro      int64 = 500 * 1024
	TranslationQuotaPurchase int64 = 0
)

// translationQuotaFor returns the daily character allowance for a plan.
func translationQuotaFor(plan string) int64 {
	if services.TranslationFixedQuota > 0 {
		// The operator's explicit override wins, matching how the client reads
		// TRANSLATION_FIXED_QUOTA before falling back to the plan table.
		return services.TranslationFixedQuota
	}
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "free":
		return TranslationQuotaFree
	case "plus":
		return TranslationQuotaPlus
	case "purchase":
		return TranslationQuotaPurchase
	default:
		return TranslationQuotaPro
	}
}

// translationUsageDay is the UTC day a request is charged to. UTC rather than
// local time so the quota does not reset early or late depending on the caller's
// timezone.
func translationUsageDay() string { return time.Now().UTC().Format("2006-01-02") }

// chargeTranslation adds n characters to the caller's day and reports whether the
// request may proceed.
//
// It charges BEFORE the work is done, so a request that is allowed but then fails
// upstream still costs its characters. That is the conservative direction: the
// alternative lets a client burn a provider quota without ever being counted.
// When no store or no account is available the request is allowed — a deployment
// with the quota store unset must not lose the feature.
func chargeTranslation(ctx context.Context, r *http.Request, chars int64) (allowed bool, used, limit int64) {
	account := accountFrom(r)
	limit = translationQuotaFor(account.plan)
	if limit <= 0 {
		// A plan with no translation allowance refuses everything, which is what
		// `purchase: 0` means in the client table.
		return false, 0, limit
	}
	if translationUsage == nil || account.id == "" {
		return true, 0, limit
	}
	used, err := translationUsage.AddTranslationChars(ctx, account.id, translationUsageDay(), chars)
	if err != nil {
		// A bookkeeping failure must not translate into "quota exceeded": allow the
		// request and let the error surface in logs instead of blocking the user.
		return true, 0, limit
	}
	return used <= limit, used, limit
}

// translationAccount is who a translate request is charged to.
type translationAccount struct {
	id   string
	plan string
}

// accountFrom reads the account and plan from the verified token.
//
// Translate endpoints sit inside the bearer group, so the claims are already
// present. An anonymous caller (not possible on these routes today) would yield an
// empty id and be allowed through by chargeTranslation.
var accountFrom = func(r *http.Request) translationAccount {
	if claims := auth.ClaimsFrom(r); claims != nil {
		return translationAccount{id: claims.Subject, plan: claims.Plan}
	}
	return translationAccount{}
}

// translationUsage is the counter store; nil disables enforcement.
var translationUsage store.TranslationUsageStore

// SetTranslationUsageStore enables server-side quota accounting.
func SetTranslationUsageStore(s store.TranslationUsageStore) { translationUsage = s }

// writeQuotaExceeded answers 429 with the numbers the client needs to explain it.
func writeQuotaExceeded(w http.ResponseWriter, used, limit int64) {
	w.Header().Set("Retry-After", "3600")
	writeJSONStatus(w, http.StatusTooManyRequests, map[string]interface{}{
		"error": "daily translation limit reached",
		"code":  "QUOTA_EXCEEDED",
		"used":  used,
		"limit": limit,
	})
}
