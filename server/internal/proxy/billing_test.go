package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestBillingStubsAnswerNotFail: the client's account page calls these on every
// load. A 404 there shows "failed to load the subscription plan", which reads
// like a server fault instead of "this server sells nothing".
func TestBillingStubsAnswerNotFail(t *testing.T) {
	// Gift endpoints list nothing for sale; the plan list carries the four
	// tiers the comparison table is built from.
	for _, c := range []struct {
		name  string
		h     http.HandlerFunc
		empty bool
	}{
		{"gift/prices", GiftPrices, true},
		{"gift/cards", GiftCards, true},
	} {
		rec := httptest.NewRecorder()
		c.h(rec, httptest.NewRequest("GET", "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s got %d, want 200", c.name, rec.Code)
		}
		var list []interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatalf("%s did not return a JSON array: %s", c.name, rec.Body.String())
		}
		if c.empty && len(list) != 0 {
			t.Fatalf("%s should be empty, got %d entries", c.name, len(list))
		}
	}
}

// TestStripePlansListsFourTiers: the comparison table renders one card per
// tier, so a missing tier is a blank card.
func TestStripePlansListsFourTiers(t *testing.T) {
	rec := httptest.NewRecorder()
	StripePlans(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	var plans []planTier
	if err := json.Unmarshal(rec.Body.Bytes(), &plans); err != nil {
		t.Fatalf("not a plan list: %s", rec.Body.String())
	}
	if len(plans) != 4 {
		t.Fatalf("want 4 tiers, got %d", len(plans))
	}
	seen := map[string]bool{}
	for _, p := range plans {
		seen[p.Plan] = true
		if p.ProductID == "" || p.ProductName == "" || p.Currency == "" {
			t.Fatalf("tier is missing required fields: %+v", p)
		}
		// Nothing is for sale on a self-hosted server: every tier is free.
		if p.Price != 0 {
			t.Fatalf("tier %q has a price; this server has no storefront", p.Plan)
		}
	}
	for _, want := range []string{"free", "plus", "pro", "purchase"} {
		if !seen[want] {
			t.Fatalf("tier %q missing from the list", want)
		}
	}
}

// TestStripePortalSaysUnavailable: there is no billing portal to open, and the
// client must get a clear answer rather than a redirect to nowhere.
func TestStripePortalSaysUnavailable(t *testing.T) {
	rec := httptest.NewRecorder()
	StripePortal(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("got %d, want 501", rec.Code)
	}
}

// TestGiftClaimIsQuiet: the account page calls this on load, so it answers
// "claimed 0" rather than an error. A 404 there reads as a fault in the console
// even though nothing is wrong — this deployment simply sells nothing.
func TestGiftClaimIsQuiet(t *testing.T) {
	rec := httptest.NewRecorder()
	GiftClaim(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	var body struct {
		Claimed *int `json:"claimed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %s", rec.Body.String())
	}
	if body.Claimed == nil || *body.Claimed != 0 {
		t.Fatalf("claimed = %v, want 0", body.Claimed)
	}
}

// TestSendInboxClaimIsQuiet: the client polls this; answering "nothing" keeps
// the drainer from logging a 404 on every poll.
func TestSendInboxClaimIsQuiet(t *testing.T) {
	rec := httptest.NewRecorder()
	SendInboxClaim(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %s", rec.Body.String())
	}
	if body["item"] != nil {
		t.Fatalf("expected no item, got %v", body["item"])
	}
}

// TestUserLibraryPointsAtAccountDeletion is gone: /api/user/library is now
// handled by the auth package (it erases books, not the account), so its test
// lives in internal/auth/account_test.go.
