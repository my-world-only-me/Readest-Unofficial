package proxy

import (
	"net/http"
)

// Account-page surface.
//
// The client's account page is built for the hosted product: it lists four
// subscription tiers, links to a billing portal, and offers gift cards. A
// self-hosted server sells none of that, but the page still calls these
// endpoints, and a 404 turns an ordinary page into a wall of errors.
//
// The rule followed here: answer with a well-formed empty or explicit response
// so the page renders, and say plainly when an action is unavailable instead of
// pretending it succeeded.

// planTier is one entry of the plan list the client renders.
//
// The shape mirrors AvailablePlan in types/quota.ts: a plan id, a price (in
// cents), an interval and a display name. The client treats this list as "what
// you can buy", so an empty list is the honest answer when nothing is for sale.
type planTier struct {
	Plan        string `json:"plan"`
	ProductID   string `json:"productId"`
	Price       int64  `json:"price"`
	Currency    string `json:"currency"`
	Interval    string `json:"interval"`
	ProductName string `json:"productName"`
}

// StripePlans serves GET /api/stripe/plans.
//
// Four tiers are reported — free / plus / pro / purchase — because the client's
// comparison table is built from this list and a missing tier renders as a blank
// card. They all cost nothing: this server has no store, and every account is
// already on `pro`.
func StripePlans(w http.ResponseWriter, r *http.Request) {
	plans := []planTier{
		{Plan: "free", ProductID: "selfhosted-free", Price: 0, Currency: "usd",
			Interval: "month", ProductName: "Free"},
		{Plan: "plus", ProductID: "selfhosted-plus", Price: 0, Currency: "usd",
			Interval: "month", ProductName: "Plus"},
		{Plan: "pro", ProductID: "selfhosted-pro", Price: 0, Currency: "usd",
			Interval: "month", ProductName: "Pro"},
		{Plan: "purchase", ProductID: "selfhosted-lifetime", Price: 0, Currency: "usd",
			Interval: "lifetime", ProductName: "Lifetime"},
	}
	writeJSON(w, plans)
}

// StripePortal serves POST /api/stripe/portal.
//
// There is no billing portal to open. Answering with an explicit error lets the
// client show its own message instead of hanging on a redirect to nowhere.
func StripePortal(w http.ResponseWriter, r *http.Request) {
	writeAPIError(w, http.StatusNotImplemented, "VALIDATION",
		"subscriptions are not managed by this self-hosted server")
}

// GiftPrices serves GET /api/gift/prices — nothing is sold, so nothing to list.
func GiftPrices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, []interface{}{})
}

// GiftCards serves GET /api/gift/cards — this account owns none.
func GiftCards(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, []interface{}{})
}

// GiftClaim serves POST /api/gift/claim.
//
// There is no store, so no code can be worth anything. Answering "claimed: 0"
// rather than an error keeps the account page quiet: the client calls this on
// load, and a 404 there surfaces as "failed to claim gift cards" — a fault
// rather than "this server sells nothing".
func GiftClaim(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]interface{}{"claimed": 0})
}

// SendInboxClaim serves POST /api/send/inbox/claim.
//
// "Send to Readest" needs an inbound mail pipeline this deployment does not
// run. Answering "nothing claimed" keeps the inbox drainer quiet instead of
// logging a 404 on every poll.
func SendInboxClaim(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]interface{}{"item": nil, "itemCount": 0})
}

// SharesUnavailable serves the /api/share/* routes.
//
// Sharing needs a public object store with signed URLs and a share table. This
// deployment has neither, so the honest answer is "not available" rather than
// "not found" — and the list endpoint returns an empty list so the management
// panel renders instead of erroring.
func SharesUnavailable(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, map[string]interface{}{"shares": []interface{}{}})
		return
	}
	writeAPIError(w, http.StatusNotImplemented, "VALIDATION",
		"sharing is not available on this self-hosted server")
}
