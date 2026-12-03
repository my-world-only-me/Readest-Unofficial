package auth

import (
	"testing"
)

// TestPlanQuotaMatchesTheClientTable pins the numbers against the client's own
// constants (services/constants.ts:DEFAULT_STORAGE_QUOTA). If these drift, the
// quota bar shows one figure while uploads are enforced against another.
func TestPlanQuotaMatchesTheClientTable(t *testing.T) {
	cases := map[string]int64{
		PlanFree:     500 * 1024 * 1024,
		PlanPlus:     5 * 1024 * 1024 * 1024,
		PlanPro:      20 * 1024 * 1024 * 1024,
		PlanPurchase: 0,
	}
	for plan, want := range cases {
		if got := PlanQuota(plan); got != want {
			t.Fatalf("PlanQuota(%q) = %d, want %d", plan, got, want)
		}
	}
}

// TestPlanQuotaDefaultsToPro: an unset or unknown plan must not silently cap an
// account at the free allowance — this deployment has no storefront, so "free"
// is never the intended default.
func TestPlanQuotaDefaultsToPro(t *testing.T) {
	for _, plan := range []string{"", "  ", "unknown-tier"} {
		if got := PlanQuota(plan); got != QuotaPro {
			t.Fatalf("PlanQuota(%q) = %d, want the pro allowance", plan, got)
		}
	}
}

// TestTokenCarriesQuotaClaims: the client reads the storage bar from the token
// (utils/access.ts:getStoragePlanData), so a token without these claims shows
// "0 / 20 GB" no matter what is stored.
func TestTokenCarriesQuotaClaims(t *testing.T) {
	svc := NewService("secret")
	tok, err := svc.IssueTokenWithQuota("u_1", "a@example.com", PlanPlus, 1234, 5678)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := svc.VerifyToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Plan != PlanPlus {
		t.Fatalf("plan = %q, want %q", claims.Plan, PlanPlus)
	}
	if claims.StorageUsageBytes != 1234 {
		t.Fatalf("usage = %d, want 1234", claims.StorageUsageBytes)
	}
	if claims.StoragePurchasedBytes != 5678 {
		t.Fatalf("purchased = %d, want 5678", claims.StoragePurchasedBytes)
	}
	if claims.SessionID == "" {
		t.Fatal("no session id; the device list cannot identify this login")
	}
}

// TestTokenDefaultsPlanToPro: a caller with no plan still gets a usable token.
func TestTokenDefaultsPlanToPro(t *testing.T) {
	svc := NewService("secret")
	tok, _ := svc.IssueTokenWithQuota("u_1", "", "", 0, 0)
	claims, err := svc.VerifyToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Plan != PlanPro {
		t.Fatalf("plan = %q, want pro", claims.Plan)
	}
}
